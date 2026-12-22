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

# The storage pool is the HOST's, not ours: it outlives any pool of nodes, and
# rendering it here left an orphan behind every failed apply, because the
# engine wipes its state before each run and a pool has no import block the
# way a node does. Whatever prepares the hypervisor creates it; we name it.
# Same reasoning template_elastic_metal.go gives for the VPC private network.
variable "pool_name" {
  description = "Name of a storage pool the host already has"
  type        = string
  default     = "{{ if .Pool }}{{ .Pool }}{{ else }}{{ .EnvName }}{{ end }}"
}

# And the pool's TARGET DIRECTORY, which is a different fact from its name and
# is here for a different reason: a libvirt volume is adopted by its KEY, and
# for a dir pool the key is the file's absolute path. A name alone cannot build
# one. platform.yaml's "region" carries it - the same overload "zone" already
# carries the connection URI, and that file's own header says so in one line:
# "region carries the storage pool directory on the host".
#
# Empty is allowed and means "no volume can be imported": the import blocks
# below are guarded on it rather than rendered with a key of "/x.qcow2".
variable "pool_path" {
  description = "Target directory of that pool on the host, where its volumes live"
  type        = string
  default     = "{{ libvirtPoolPath .Region }}"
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

# What a domain's NIC attaches to: a bridge, or a libvirt network. Empty is
# user-mode networking, which reaches only the host it runs on - it was passt
# with forwarded ports here, and passt is built for a rootless session, could
# not bind 443 under the system daemon, and gives a node whose only address is
# the HYPERVISOR's loopback. Neither a laptop elsewhere nor a CI runner can
# reach that, so it is no longer the default shape.
variable "node_interface" {
  description = "Bridge or libvirt network the domain attaches to"
  type        = string
  default     = "{{ (libvirtInterface .Interface).Name }}"
}

# Where a domain's console log goes, on the HYPERVISOR. /var/log/libvirt/qemu
# is where libvirtd already writes its own domain logs, so it exists and is
# writable without asking anything of the platform.
variable "serial_log_dir" {
  description = "Directory on the hypervisor for domain console logs"
  type        = string
  default     = "/var/log/libvirt/qemu"
}

# --- The Python a Plasma deploy cannot do without ---
#
# Flatcar ships NO Python, and having no package manager it cannot be handed one
# the usual way. Every Ansible module is Python, and the very first thing a
# deploy does is platform.builders.state, a custom module that runs ON the node
# and computes the build state of every component - so without an interpreter
# the first play dies at the first builder:
#
#   [WARNING]: No python interpreters found for host vm-node-001
#   The module failed to execute correctly, you probably need to set the
#   interpreter ... ran out of hosts!
#
# Measured 2026-12-21 against a freshly provisioned guest, after the connection
# itself had succeeded - ok=4, changed=2, unreachable=0, failed=1.
#
# It goes HERE, in the provisioning action, and deliberately not in a play. A
# node created from an image is configured by its Ignition, which runs once at
# first boot and before anything can be talked to; a play cannot act earlier
# than the thing it needs. The metal path answers the same question inside
# os_flatcar's Butane, which is rendered by Ansible because there a rescue
# system - an ordinary Linux, with a Python - is already up to run it.
#
# The two therefore carry the SAME pin, in two places, on purpose: the pypy
# release, its checksum and the two paths below are the values
# foundation/services/os_flatcar/defaults/main.yaml declares as
# os_flatcar_pypy_release, os_flatcar_pypy_checksum, os_flatcar_pypy_home and
# os_flatcar_python_binaries. Move one and move the other.
#
# /opt/bin is where it lands because that is where the platform looks:
# ansible_python_interpreter resolves to python_binaries ~ "/python", and
# python_binaries is /opt/bin.
locals {
  python_bootstrap = <<-EOT
    #!/bin/bash
    set -euo pipefail

    PYTHON_RELEASE=3.9
    PYTHON_BIN=/opt/bin
    PYPY_RELEASE=7.3.9
    PYPY_DOWNLOAD_CHECKSUM=46818cb3d74b96b34787548343d266e2562b531ddbaf330383ba930ff1930ed5
    PYPY_HOME=/opt/pypy

    PYPY_FILENAME="pypy$PYTHON_RELEASE-v$PYPY_RELEASE-linux64"
    PYPY_ARCHIVE_FILE="$PYPY_FILENAME.tar"
    PYPY_COMPRESSED_FILE="$PYPY_ARCHIVE_FILE.bz2"
    PYPY_DOWNLOAD="https://downloads.python.org/pypy/$PYPY_COMPRESSED_FILE"

    mkdir -p "$PYTHON_BIN"
    cd "$(dirname "$PYPY_HOME")"

    wget -q "$PYPY_DOWNLOAD"
    echo "$PYPY_DOWNLOAD_CHECKSUM  $PYPY_COMPRESSED_FILE" | sha256sum -c -

    bunzip2 "$PYPY_COMPRESSED_FILE"
    tar -xf "$PYPY_ARCHIVE_FILE"
    rm -f "$PYPY_ARCHIVE_FILE"
    rm -rf "$PYPY_HOME"
    mv "$PYPY_FILENAME" "$PYPY_HOME"

    "$PYPY_HOME/bin/python3" -m ensurepip
    "$PYPY_HOME/bin/python3" -m pip install --upgrade pip setuptools wheel "docker[tls]"

    ln -sf "$PYPY_HOME/bin/python" "$PYTHON_BIN/python"
    ln -sf "$PYPY_HOME/bin/pip" "$PYTHON_BIN/pip"
    ln -sf "$PYPY_HOME/bin/wheel" "$PYTHON_BIN/wheel"
  EOT

  # A oneshot at boot, and not something Ignition does itself: Ignition writes
  # files and declares units, it does not run commands, and this one needs the
  # network. ConditionPathExists makes a reboot a no-op rather than a second
  # download - the unit stays enabled, so a node that lost /opt/bin/python
  # rebuilds it, which is the behaviour that costs nothing when it is not
  # needed.
  python_unit = <<-EOT
    [Unit]
    Description=Install the Python a Plasma deploy needs
    After=network-online.target
    Wants=network-online.target
    ConditionPathExists=!/opt/bin/python

    [Service]
    Type=oneshot
    RemainAfterExit=yes
    ExecStart=/opt/bootstrap-python
    TimeoutStartSec=900

    [Install]
    WantedBy=multi-user.target
  EOT
}

# --- Import existing nodes: the domain's uuid is the adoption key ---
#
# Without this, a SECOND provision plans a CREATION for a domain that is
# already running. The engine deletes terraform.tfstate before every run
# (removeStateFiles, whose own comment says the state "is recomputed from
# provider APIs + import blocks on every run"), so an import block is the only
# thing left that can tell tofu the machine exists. aws, hetzner, ovh and
# elastic_metal each carry one; libvirt carried none, which made that deletion
# safe for every provider but this one.
#
# The id is provider_metadata.server_id out of the node file, which for libvirt
# holds the domain's UUID. That uuid is read-only in dmacvicar/libvirt, so
# unlike the MAC and the address it cannot be declared - it is the one
# genuinely generated fact about a node here, and that is exactly what makes it
# the adoption key.
#
# A first provision has no node file and therefore no ExistingNodes, so this
# renders nothing at all - the same shape as template_aws.go and
# template_hetzner.go, where the range over an empty list is the condition.
#
# The two VOLUMES are adopted as well, and their id is a different kind of
# thing - established from the provider's own v0.9.9 source, not inferred:
#
#   VolumeResource.ImportState passes the id to BOTH path.Root("id") and
#   path.Root("key"), and VolumeResource.Read then looks the volume up with
#   StorageVolLookupByKey(model.Key). So the import id is the volume's KEY.
#   The provider's own acceptance test agrees: ImportStateIdFunc reads the
#   state's "key" attribute and hands that back as the id.
#
# For a dir pool the key IS the file's absolute path - measured on this
# workstation's own qemu:///system, pool "default", type='dir': vol-key and
# vol-path both answer /var/lib/libvirt/images/local-node-001.qcow2 for the
# node's disk. Hence var.pool_path, and hence the guard: with no region
# declared there is no directory, no key can be built, and nothing is emitted
# rather than something wrong.
#
# NOT imported, and the reason is the provider's and not ours: libvirt_ignition
# HAS NO IMPORTABLE IDENTITY, exactly as libvirt_cloudinit_disk had none before
# it - neither resource asserts ResourceWithImportState, so tofu answers
# "Resource Import Not Implemented" for any import block aimed at one. What a
# second provision therefore still does: re-render the configuration locally
# (its name is a checksum of its content, so a byte-identical one gets the same
# path) and re-upload it into the volume. Harmless to the guest - Ignition runs
# once, on first boot, and never again on a provisioned disk - but it is the
# one rung of the chain that adoption cannot cover.
{{- range $_, $existing := .ExistingNodes }}
{{- $addr := printf "%s_%s_%d" ($.EnvName | replace "-" "_") ($existing.Pool | replace "-" "_") $existing.Index }}
{{- $base := libvirtVolumeBase $.EnvName $existing.Pool $existing.Hostname $existing.Index }}

import {
  to = libvirt_domain.{{ $addr }}
  id = "{{ $existing.ImportID }}"
}
{{- if $.Region }}

import {
  to = libvirt_volume.{{ $addr }}
  id = "${var.pool_path}/{{ $base }}.qcow2"
}

import {
  to = libvirt_volume.{{ $addr }}_seed
  id = "${var.pool_path}/{{ $base }}-ignition.json"
}
{{- end }}
{{- end }}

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
  pool          = var.pool_name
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

  # AN ADOPTED VOLUME IS DESCRIBED, NOT RECONCILED - and here that is not a
  # preference, it is the only non-destructive option. Read in v0.9.9's
  # volume_resource.go: Update() does nothing but
  #
  #   resp.Diagnostics.AddError("Update Not Supported",
  #     "Storage volumes cannot be updated. All changes require replacement.")
  #
  # so EVERY difference on a volume is a replacement, i.e. a destroy of the
  # running node's disk. And after an import the state is sparse - the
  # provider's own acceptance test has to put capacity_unit, type,
  # target.permissions and three more in ImportStateVerifyIgnore because they
  # do not round-trip - so a freshly adopted volume differs from this config on
  # fields nobody changed. Without ignore_changes the import would adopt the
  # disk and then plan to delete it. On a CREATE the block does nothing: there
  # is no prior state to compare against.
  lifecycle {
    ignore_changes = all
  }
}

# The Ignition configuration, as a file. Inline in sysinfo was tried first and
# qemu rejected it: libvirt renders an inline value as
# "-fw_cfg name=...,string=<blob>", and qemu's option parser splits that blob
# on its COMMAS, of which JSON has many: qemu answered "Invalid parameter" and
# quoted back the fragment between the first two commas of the passwd section,
# which it had taken for an option of its own. So an inline value is only safe
# for a blob with no comma in it - and a file has no
# such problem, and libvirt still knows about it, which is the whole point.
#
# v0.9.9's ignition resource takes a name and content and exposes the file's
# location as a read-only path attribute - no pool, exactly as cloudinit_disk
# had none, and assigning one is what tofu validate rejected as "Unsupported
# argument".
resource "libvirt_ignition" "{{ $id }}" {
  name = "{{ $name }}-ignition.json"

  content = jsonencode({
    ignition = { version = "3.4.0" }
    passwd = {
      users = [{
        name              = "core"
        sshAuthorizedKeys = [var.ssh_authorized_key]
      }]
    }
    storage = {
      files = [
        {
          path      = "/etc/hostname"
          mode      = 420
          overwrite = true
          contents  = { source = "data:,{{ $name }}%0A" }
        },
        {
          path      = "/opt/bootstrap-python"
          mode      = 493
          overwrite = true
          contents  = { source = "data:text/plain;base64,${base64encode(local.python_bootstrap)}" }
        },
      ]
    }
    systemd = {
      units = [{
        name     = "plasma-python.service"
        enabled  = true
        contents = local.python_unit
      }]
    }
  })
}

# And it has to be UPLOADED, which is the whole reason this volume exists -
# measured 2026-12-10 against a hypervisor over qemu+ssh.
#
# Both libvirt_ignition and libvirt_cloudinit_disk write their file into the
# provider's own temp directory on the machine running tofu and hand back a
# LOCAL path, so a remote libvirt answered "Cannot access storage file
# /home/.../cloudinit-<sum>.iso: No such file or directory". Neither has a pool
# to write into, so neither can deliver a configuration to a host that is not
# this one.
#
# libvirt_volume can: create.content takes a URL, a file:// one is read locally
# and streamed into the REMOTE pool. Verified byte for byte - the 43008-byte
# ISO arrived at 43008 bytes on the host. No capacity here: it is computed from
# what is uploaded.
resource "libvirt_volume" "{{ $id }}_seed" {
  name = "{{ $name }}-ignition.json"
  pool = var.pool_name
  create = {
    content = {
      url = "file://${libvirt_ignition.{{ $id }}.path}"
    }
  }

  # The storage API creates a volume root:root 0600, and the qemu process does
  # not run as root. libvirt relabels the files it knows a domain uses - the
  # node's disk comes out owned by libvirt-qemu for exactly that reason - but
  # it is not worth depending on that for a file reached a different way.
  #
  # 0644 and not an owner: the owner would have to be this hypervisor's own
  # libvirt-qemu uid, which is not a fact this template can know. The content
  # is an ssh PUBLIC key and a hostname, so there is nothing here to protect -
  # if a secret ever goes into this file, this line has to be revisited.
  target = {
    permissions = {
      mode = "0644"
    }
  }

  # The same reasoning as the disk: "create" is write-only - readVolume never
  # populates it - and it carries objectplanmodifier.RequiresReplace(). So on
  # an adopted volume the config says create{...} while the state says null,
  # which is a difference, which on this resource is a replacement. Ignoring it
  # is what makes the import an adoption instead of a destroy-and-re-upload.
  lifecycle {
    ignore_changes = all
  }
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

  # SANS CECI L'INVITE NE DEMARRE PAS DU TOUT, et le symptome ne nomme ni
  # l'ACPI ni q35 - mesure le 2026-12-16 sur la plateforme local.
  #
  # Le fournisseur le dit dans son propre schema : « presence of this element
  # enables ACPI, while its omission leaves it at libvirt's default behavior »,
  # et ce defaut est SANS ACPI. Or type_machine ci-dessus vaut q35, ou TOUT
  # peripherique est derriere un pcie-root-port. Sans ACPI l'invite ne peut
  # sortir aucun de ces ports du D3cold :
  #
  #   ACPI BIOS Error (bug): A valid RSDP was not found
  #   virtio-pci 0000:01:00.0: Unable to change power state from D3cold to D0,
  #                            device inaccessible
  #   ALERT! PARTUUID=... does not exist. Dropping to a shell!
  #
  # Donc ni disque ni carte reseau : le domaine tourne, l'apply reussit, aucun
  # bail DHCP n'arrive jamais et le diagnostic part vers le reseau, qui n'y est
  # pour rien. Meme forme qu'un deploiement rapportant failed=0 sur un travail
  # qu'il n'a pas fait.
  #
  # Pose, le meme domaine enumere vda: vda1 vda14 vda15, monte sa racine et
  # prend son bail a l'adresse reservee.
  features = {
    acpi = true
    apic = {}
  }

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
      # The format has to be declared HERE TOO, and this is the eighth thing
      # about this provider that reads fine and is not - measured 2026-12-10.
      # Declaring qcow2 on the volume fixed its CREATION; the domain's disk
      # has its own driver, and without a type libvirt wrote
      #
      #   <driver name='qemu' type='raw'/>  <backingStore/>
      #
      # so qemu opened a qcow2 as a RAW device: the guest saw the qcow2
      # header where a filesystem should be, the backing image was never
      # consulted, SeaBIOS found nothing bootable, and the domain sat
      # "running" on 780ms of CPU with an empty console and an overlay that
      # was never written to. Nothing in the apply complains.
      {
        driver = { name = "qemu", type = "qcow2" }
        source = { file = { file = libvirt_volume.{{ $id }}.path } }
        target = { dev = "vda", bus = "virtio" }
      },
    ]

{{- $nic := libvirtInterface $.Interface }}
{{- if $nic.Name }}
    # A named interface: the domain gets a real address on a real subnet, so
    # anything that routes that subnet can reach it - which is what a deploy
    # from a laptop or from a CI runner needs, directly or through a jump.
    # The MAC is DECLARED because a failover IP is bound to it by the metal
    # provider before this domain exists.
    #
    # Both source kinds are objects whose own field repeats the kind: the
    # outer name says what sort of source it is, the inner one names the
    # device. A libvirt NETWORK is a bridge the host builds out of nothing,
    # enslaving no physical card - which is why attaching to one touches
    # neither the host's address nor its route.
    interfaces = [
      {
        model  = { type = "virtio" }
{{- if eq $nic.Kind "network" }}
        source = { network = { network = var.node_interface } }
{{- else }}
        source = { bridge = { bridge = var.node_interface } }
{{- end }}
{{- if $pool.MAC }}
        mac    = { address = "{{ $pool.MAC }}" }
{{- end }}
      },
    ]
{{- else }}
    # No interface named, so user-mode networking: the guest can reach out and
    # nothing can reach in except through this host. Kept only so a platform
    # with nothing declared still renders; it is not a shape to deploy onto.
    interfaces = [
      {
        model  = { type = "virtio" }
        source = { user = {} }
      },
    ]
{{- end }}

    # A domain with no console cannot be diagnosed: when the first one here
    # came up unreachable, qemu was alive with the right disks and there was
    # no way to see what the guest itself said. The log is on the HYPERVISOR,
    # under the pool, so it survives the domain.
    serials = [
      {
        source = { file = { path = "${var.serial_log_dir}/{{ $name }}-console.log" } }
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

  # IGNITION, and how it reaches the guest. A Plasma node runs Flatcar, and
  # Flatcar carries no cloud-init at all: it dropped coreos-cloudinit years ago
  # and reads only an Ignition configuration. A NoCloud seed handed to it is
  # not an error that shows - the guest simply boots with no key, no hostname
  # and nothing in the console to say why, which is the same shape as a deploy
  # reporting failed=0 on work it did not do. Measured 2026-12-21: the guest on
  # the Dedibox was Debian 12, because that is the only thing a cloud-init seed
  # could boot.
  #
  # Through libvirt's own sysinfo, and NOT through qemu_commandline, which is
  # where this went first and cost an apply to learn:
  #
  #   qemu-system-x86_64: -fw_cfg name=opt/org.flatcar-linux/config,file=...:
  #   can't load ...: Failed to open file: Permission denied
  #
  # The file was 0644 and the path traversable, this host runs neither SELinux
  # nor AppArmor, and the node's own disk at the same path opened fine. What
  # differs is that libvirt starts qemu in a private MOUNT NAMESPACE holding
  # only the paths libvirt knows a domain uses: a file named inside
  # qemu_commandline is not one of them, so it is not absent by permission but
  # absent outright. That is exactly what the provider's schema points at when
  # it links qemu-passthrough-security.
  #
  # sysinfo is the supported door: libvirt writes the blob itself, puts it in
  # that namespace and labels it. The value is INLINE, so there is no file to
  # upload into the pool, nothing to import, and no mode to get right - three
  # moving parts the fw_cfg route needed and this one does not.
  #
  # Version 3.4.0 is what Flatcar stable consumes. The user is core: it exists
  # on every Flatcar image, and Ignition's passwd.users entry augments it
  # rather than creating a second account for the same purpose.
  sys_info = [
    {
      fw_cfg = {
        entry = [
          {
            name = "opt/org.flatcar-linux/config"
            file = libvirt_volume.{{ $id }}_seed.path
            # Required by the provider's schema even with a file; libvirt reads
            # the file and an empty element carries nothing of its own.
            value = ""
          },
        ]
      }
    },
  ]
}
{{- end }}
{{- end }}

# The contract plasmactl-node reads back to write node files.
output "servers" {
  description = "Provisioned servers"
  value = {
{{- range $i, $pool := .Pools }}
{{- range $j := seq 0 $pool.Count }}
{{- $id := printf "%s_%s_%d" ($.EnvName | replace "-" "_") ($pool.Name | replace "-" "_") $j }}
{{- $name := printf "%s-%s-%03d" $.EnvName $pool.Name (add $j 1) }}
    "{{ $name }}" = {
      hostname    = libvirt_domain.{{ $id }}.name
      # DECLARED, not discovered. A domain whose address is set by its seed
      # has no DHCP lease, so nothing can report it - and the old answer here
      # was "127.0.0.1", the HYPERVISOR's loopback, which is reachable from
      # neither another workstation nor a CI container. Empty is honest when
      # nothing is declared; it is not an address anyone can use.
      public_ip   = "{{ $pool.IP }}"
      failover_ip = ""
      private_ip  = ""
      private_mac = "{{ $pool.MAC }}"
      # uuid, not id: libvirt_domain.id is the RUNTIME domain id, the integer
      # virsh prints as "-" while a domain is shut off, so it rendered as
      # tonumber(null) and left provider_metadata.server_id empty - which is
      # the one field adoption reads on the next run.
      server_id   = libvirt_domain.{{ $id }}.uuid
      zone        = "{{ libvirtURIForRecord $.Zone }}"
      region      = "{{ libvirtPoolPath $.Region }}"
      machine     = "{{ $pool.Machine }}"
      pool        = "{{ $pool.Name }}"
      provider    = "libvirt"
    }
{{- end }}
{{- end }}
  }
}
`
