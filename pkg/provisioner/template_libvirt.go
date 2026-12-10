package provisioner

// libvirt — a local metal provider, for a platform that runs on the machine in
// front of you rather than on someone's metal.
//
// Shape taken from template_hetzner.go: one init(), one HCL text/template, the
// same `servers` output contract so plasmactl-node writes node files from it
// unchanged. Nothing outside this file changes, except that plasmactl-node must
// stop demanding credentials for a provider that has none (see the note at the
// bottom).
//
// STATUS: written against the published schemas, NOT yet compiled or planned.
// `go build` on a freshly cloned repository was refused in the session that
// wrote this, so what follows is verified at the level of attribute names and
// unverified at the level of `tofu plan`. Every attribute used here was read in
// dmacvicar/terraform-provider-libvirt v0.9.9's generated docs:
//
//   devices.interfaces.source.user        <interface type='user'>
//   devices.interfaces.backend.type       <backend type='passt'/>
//   devices.interfaces.port_forward[]     <portForward proto= address=><range start= to=/>
//   devices.mem_balloon.free_page_reporting
//   os.type_machine, cpu.mode, memory/memory_unit/vcpu
//   provider uri                          documented with qemu:///session
//
// `machine` in platform.yaml is provider-specific by contract (PoolSpec.Machine
// is "hardware identifier (provider-specific)"), and for libvirt there is no
// catalogue to name, so it carries the size itself: "4c-6144m-40g" — vcpus,
// MiB of memory, GiB of disk. Parsed by the libvirtMachine template helper,
// which calls parseLibvirtMachine so this file and validate_libvirt.go cannot
// drift apart on the format. It used to split the string here by hand, which
// panicked the renderer on any machine that was not <n>c-<n>m-<n>g.

func init() {
	RegisterTemplate("libvirt", libvirtTemplate)
}

const libvirtTemplate = `
terraform {
  required_providers {
    libvirt = {
      source  = "dmacvicar/libvirt"
      version = ">= 0.9.9"
    }
  }
}

# The connection. infrastructure.zone carries it when it starts with "qemu",
# and qemu:///session is the fallback - rootless, which is what makes a local
# machine removable without touching the host it runs on. A remote hypervisor
# is the same provider over qemu+ssh://user@host/session.
variable "libvirt_uri" {
  description = "libvirt connection URI"
  type        = string
  default     = "{{ libvirtURIFor .Zone }}"
}

provider "libvirt" {
  uri = var.libvirt_uri
}

variable "images_dir" {
  description = "Directory pool holding the base image and the overlays"
  type        = string
{{- if .Region }}
  default     = "{{ .Region }}"
{{- else }}
  default     = null
{{- end }}
}

locals {
  images_dir = var.images_dir != null ? var.images_dir : pathexpand("~/.local/share/libvirt/images")
}

variable "base_image" {
  description = "Backing qcow2 every node's disk is an overlay on"
  type        = string
  default     = "{{ .Image }}"
}

variable "ssh_authorized_key" {
  description = "Public key cloud-init installs for the platform user"
  type        = string
  default     = "{{ .SSHKeyID }}"
}

# Host ports forwarded into the first node by passt. ssh is the only one the
# deploy needs; http/https are what makes the platform reachable in a browser.
# 443 is separate because binding it needs net.ipv4.ip_unprivileged_port_start
# lowered, which is a host fact and may not hold - an empty value drops it.
variable "forward_ssh" {
  type    = number
  default = 2222
}

variable "forward_http" {
  type    = number
  default = 8080
}

variable "forward_https" {
  type    = number
  default = 8443
}

variable "forward_https_privileged" {
  type    = number
  default = 443
}

resource "libvirt_pool" "images" {
  name = "{{ .EnvName }}"
  type = "dir"
  target = {
    path = local.images_dir
  }
}

{{- range $i, $pool := .Pools }}
{{- $spec := libvirtMachine $pool.Machine }}
{{- $vcpu := $spec.VCPU }}
{{- $mem  := $spec.MemMiB }}
{{- $disk := $spec.DiskGiB }}
{{- range $j := seq 0 $pool.Count }}
{{- $id := printf "%s_%s_%d" ($.EnvName | replace "-" "_") ($pool.Name | replace "-" "_") $j }}
{{- $name := printf "%s-%s-%03d" $.EnvName $pool.Name (add $j 1) }}

# Overlay on the shared base: recreating a node costs a second and the base
# stays put. capacity is the overlay's virtual size, not what it occupies.
resource "libvirt_volume" "{{ $id }}" {
  name          = "{{ $name }}.qcow2"
  pool          = libvirt_pool.images.name
  capacity      = {{ $disk }}
  capacity_unit = "GiB"
  # The format is NOT optional, though tofu validate accepts the file without
  # it: libvirt then defaults the volume to raw, and the apply dies on
  # "backing storage not supported for raw volumes". Declared on both the
  # volume and its backing store.
  target = {
    format = {
      type = "qcow2"
    }
  }
  backing_store = {
    path = var.base_image
    format = {
      type = "qcow2"
    }
  }
}

# No pool here, unlike libvirt_volume: v0.9.9's cloudinit_disk takes only
# name, meta_data, user_data and network_config, and exposes the ISO's
# location as a read-only path attribute. Earlier versions did take a pool,
# and assigning one is what tofu validate rejected with "Unsupported
# argument" - the one error no amount of reading the rendered HCL would
# have shown.
resource "libvirt_cloudinit_disk" "{{ $id }}" {
  name = "{{ $name }}-seed.iso"

  # instance-id is pinned to the name rather than left to vary: cloud-init will
  # not re-render a guest's network profile while the instance id is unchanged,
  # which is what keeps a rebuilt domain from coming up with no address.
  meta_data = yamlencode({
    "instance-id"    = "{{ $name }}"
    "local-hostname" = "{{ $name }}"
  })

  user_data = "#cloud-config\n${yamlencode({
    hostname            = "{{ $name }}"
    ssh_authorized_keys = [var.ssh_authorized_key]
  })}"
}

resource "libvirt_domain" "{{ $id }}" {
  name        = "{{ $name }}"
  type        = "kvm"
  vcpu        = {{ $vcpu }}
  memory      = {{ $mem }}
  memory_unit = "MiB"
  # running is "started AFTER CREATION", so it only bites on create: added to
  # a domain that already exists it changes nothing, and the domain this
  # template made without it sat at "shut off" while the apply reported
  # success. autostart brings it back after the host reboots.
  running     = true
  autostart   = true

  os = {
    type         = "hvm"
    type_arch    = "x86_64"
    type_machine = "q35"
    # An Attributes List, not a list of strings: each element is an object
    # with a required dev. boot_devices = ["hd"] is what tofu validate
    # rejected as "Incorrect attribute value type".
    boot_devices = [{ dev = "hd" }]
  }

  cpu = {
    mode = "host-passthrough"
  }

  devices = {
    disks = [
      # path, never id. On both resources id is a different thing: a volume's
      # id happens to equal its path in a dir pool, but a cloudinit_disk's is
      # the CHECKSUM of its content, so the domain was handed
      # "14ac7ca895413d6d" as a file and libvirt answered
      # "Cannot access storage file: No such file or directory".
      {
        source = { file = { file = libvirt_volume.{{ $id }}.path } }
        target = { dev = "vda", bus = "virtio" }
      },
      # The seed is a virtio DISK, not a cdrom: the cloud kernel carries no
      # sr_mod, so a cdrom is invisible to it and the guest comes up unseeded.
      {
        source   = { file = { file = libvirt_cloudinit_disk.{{ $id }}.path } }
        target   = { dev = "vdb", bus = "virtio" }
        readonly = true
      },
    ]

    # User-mode networking with the passt backend, which is what lets an
    # unprivileged process run this at all. The forwards are the only way in:
    # there is no bridge and no address of our own on the host network.
    interfaces = [
      {
        model   = { type = "virtio" }
        source  = { user = {} }
        backend = { type = "passt" }
        port_forward = [
          { proto = "tcp", address = "127.0.0.1", ranges = [{ start = var.forward_ssh,   to = 22  }] },
          { proto = "tcp", address = "127.0.0.1", ranges = [{ start = var.forward_http,  to = 80  }] },
          { proto = "tcp", address = "127.0.0.1", ranges = [{ start = var.forward_https, to = 443 }] },
          { proto = "tcp", address = "127.0.0.1", ranges = [{ start = var.forward_https_privileged, to = 443 }] },
        ]
      },
    ]

    # Without free page reporting qemu's resident size is a high-water mark: a
    # guest that peaks during an image build keeps costing the host that peak
    # while idling. autodeflate matters because this guest has no swap.
    mem_balloon = {
      model               = "virtio"
      free_page_reporting = "on"
      auto_deflate        = "on"
      stats               = { period = 10 }
    }
  }
}
{{- end }}
{{- end }}

# The contract plasmactl-node reads back to write node files. public_ip is the
# loopback the forwards land on, which is the honest answer: the guest has no
# address of its own that anything outside this host could reach.
output "servers" {
  description = "Provisioned servers"
  value = {
{{- range $i, $pool := .Pools }}
{{- range $j := seq 0 $pool.Count }}
{{- $id := printf "%s_%s_%d" ($.EnvName | replace "-" "_") ($pool.Name | replace "-" "_") $j }}
{{- $name := printf "%s-%s-%03d" $.EnvName $pool.Name (add $j 1) }}
    "{{ $name }}" = {
      hostname    = libvirt_domain.{{ $id }}.name
      public_ip   = "127.0.0.1"
      failover_ip = ""
      private_ip  = ""
      private_mac = ""
      # uuid, not id: libvirt_domain.id is the RUNTIME domain id, the integer
      # virsh prints as "-" while a domain is shut off, so it rendered as
      # tonumber(null) and left provider_metadata.server_id empty - which is
      # the one field adoption reads on the next run.
      server_id   = libvirt_domain.{{ $id }}.uuid
      zone        = ""
      region      = ""
      machine     = "{{ $pool.Machine }}"
      pool        = "{{ $pool.Name }}"
      provider    = "libvirt"
    }
{{- end }}
{{- end }}
  }
}
`
