package provisioner

func init() {
	RegisterTemplate("elastic_metal", elasticMetalTemplate)
	RegisterTemplate("scaleway_elastic_metal", elasticMetalTemplate)
}

// elasticMetalTemplate renders Terraform HCL for Scaleway Elastic Metal.
//
// Why this exists next to the Dedibox engine: Scaleway sells two bare-metal
// products and only one of them has Terraform resources. Elastic Metal has
// scaleway_baremetal_server, with scaleway_baremetal_offer and
// scaleway_baremetal_os data sources — all verified present in
// scaleway/scaleway (164 resources, checked against the provider's own docs
// tree, see TestRegisteredTemplatesUseRealResourceTypes). Dedibox has nothing,
// and is served by the SDK engine in dedibox.go. A platform picks one with
// metal_provider: elastic_metal or metal_provider: scaleway.
//
// Argument names come from the provider documentation, not from inference:
//
//	offer       = data.scaleway_baremetal_offer.<x>.offer_id
//	os          = data.scaleway_baremetal_os.<x>.id
//	ssh_key_ids = [...]              (required)
//
// and the import ID format is "{zone}/{uuid}".
//
// Adoption-vs-creation contract — identical in shape to template_ovh.go:
//
//   - Each ExistingNode emits a paired `import {}` + resource under
//     <env>_<pool>_existing_<idx>, with lifecycle { ignore_changes = all } and
//     reinstall_on_config_changes = false. An adopted machine is described,
//     not reconciled: its offer and OS are whatever is already running, and
//     the one thing that must never happen to a live node is a reinstall.
//
//   - Each pool's fresh-create count is pool.Count - countExisting(pool), so
//     raising Count adds a machine instead of renumbering the running ones.
//
//   - Output `servers` merges both sets, keyed by ImportID for adopted and by
//     the generated hostname for fresh. plasmactl-node matches on server_id.
//
// Not rendered here, deliberately:
//   - the VPC private network itself. It is platform-scoped, outlives any
//     single pool, and adopting one is a different problem from adopting a
//     server. Attach to an existing one by setting PrivateNetworkID.
const elasticMetalTemplate = `
terraform {
  required_providers {
    scaleway = {
      source  = "scaleway/scaleway"
      version = ">= 2.50.0"
    }
  }
}

{{- if .ScalewayAccessKey }}
provider "scaleway" {
  access_key = var.scaleway_access_key
  secret_key = var.scaleway_secret_key
  project_id = var.scaleway_project_id
  zone       = "{{ .Zone }}"
}

variable "scaleway_access_key" {
  description = "Scaleway API access key"
  type        = string
  sensitive   = true
  default     = "{{ .ScalewayAccessKey }}"
}

variable "scaleway_secret_key" {
  description = "Scaleway API secret key"
  type        = string
  sensitive   = true
  default     = "{{ .ScalewaySecretKey }}"
}

variable "scaleway_project_id" {
  description = "Scaleway project ID"
  type        = string
  sensitive   = true
  default     = "{{ .ProjectID }}"
}
{{- else }}
provider "scaleway" {
  secret_key = var.api_token
  project_id = "{{ .ProjectID }}"
  zone       = "{{ .Zone }}"
}

variable "api_token" {
  description = "Scaleway API secret key"
  type        = string
  sensitive   = true
  default     = "{{ .APIToken }}"
}
{{- end }}

variable "ssh_key_ids" {
  description = "IAM SSH key IDs authorized on provisioned servers"
  type        = list(string)
  default     = [{{ range $i, $k := splitList "," .SSHKeyID }}{{ if $i }}, {{ end }}"{{ $k }}"{{ end }}]
}

# --- Offer lookups (one per pool) ---
{{- range $i, $pool := .Pools }}

data "scaleway_baremetal_offer" "offer_{{ $i }}" {
  zone                = "{{ $.Zone }}"
  name                = "{{ $pool.Machine }}"
  subscription_period = "monthly"
}
{{- end }}

# --- OS lookup ---
{{- if .Image }}

data "scaleway_baremetal_os" "os" {
  zone = "{{ $.Zone }}"
{{- if emImageIsID .Image }}
  os_id = "{{ .Image }}"
{{- else }}
  name    = "{{ emImageName .Image }}"
  version = "{{ emImageVersion .Image }}"
{{- end }}
}
{{- end }}

# --- Adopted servers (one per ExistingNode) ---
{{- range $i, $pool := .Pools }}
{{- range $_, $existing := $.ExistingNodes }}
{{- if eq $existing.Pool $pool.Name }}

import {
  to = scaleway_baremetal_server.{{ $.EnvName | replace "-" "_" }}_{{ $existing.Pool | replace "-" "_" }}_existing_{{ $existing.Index }}
  id = "{{ emImportID $.Zone $existing.ImportID }}"
}

resource "scaleway_baremetal_server" "{{ $.EnvName | replace "-" "_" }}_{{ $existing.Pool | replace "-" "_" }}_existing_{{ $existing.Index }}" {
  zone        = "{{ $.Zone }}"
  offer       = data.scaleway_baremetal_offer.offer_{{ $i }}.offer_id
{{- if $.Image }}
  os          = data.scaleway_baremetal_os.os.id
{{- else }}
  os          = ""
{{- end }}
  ssh_key_ids = var.ssh_key_ids

  # An adopted machine is already installed. Never let a config difference
  # turn into a reinstall of a running node.
  reinstall_on_config_changes = false

  lifecycle {
    ignore_changes = all
  }
}
{{- end }}
{{- end }}
{{- end }}

# --- Fresh servers (count = pool.Count - existingInPool) ---
{{- range $i, $pool := .Pools }}
{{- $freshCount := sub $pool.Count (countExisting $pool.Name $.ExistingNodes) }}
{{- if gt $freshCount 0 }}
{{- range $j := seq 0 $freshCount }}

resource "scaleway_baremetal_server" "{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}" {
  zone        = "{{ $.Zone }}"
  name        = "{{ $.EnvName }}-{{ $pool.Name }}-{{ printf "%03d" (add (add $j 1) (countExisting $pool.Name $.ExistingNodes)) }}"
  hostname    = "{{ $.EnvName }}-{{ $pool.Name }}-{{ printf "%03d" (add (add $j 1) (countExisting $pool.Name $.ExistingNodes)) }}"
  offer       = data.scaleway_baremetal_offer.offer_{{ $i }}.offer_id
{{- if $.Image }}
  os          = data.scaleway_baremetal_os.os.id
{{- end }}
  ssh_key_ids = var.ssh_key_ids
  tags        = ["plasma", "plasma:{{ $.EnvName }}", "pool:{{ $pool.Name }}"]

  reinstall_on_config_changes = false
{{- if $.PrivateNetworkID }}

  private_network {
    id = "{{ $.PrivateNetworkID }}"
  }
{{- end }}
}
{{- end }}
{{- end }}
{{- end }}

# --- Outputs (merge adopted + fresh) ---
output "servers" {
  description = "Provisioned servers"
  value = merge(
    {
{{- range $_, $existing := .ExistingNodes }}
      "{{ $existing.ImportID }}" = {
        hostname    = try(scaleway_baremetal_server.{{ $.EnvName | replace "-" "_" }}_{{ $existing.Pool | replace "-" "_" }}_existing_{{ $existing.Index }}.hostname, "{{ $existing.Hostname }}")
        public_ip   = try(scaleway_baremetal_server.{{ $.EnvName | replace "-" "_" }}_{{ $existing.Pool | replace "-" "_" }}_existing_{{ $existing.Index }}.ipv4[0].address, "")
        failover_ip = ""
        private_ip  = try(scaleway_baremetal_server.{{ $.EnvName | replace "-" "_" }}_{{ $existing.Pool | replace "-" "_" }}_existing_{{ $existing.Index }}.private_ips[0].address, "")
        private_mac = ""
        server_id   = scaleway_baremetal_server.{{ $.EnvName | replace "-" "_" }}_{{ $existing.Pool | replace "-" "_" }}_existing_{{ $existing.Index }}.id
        zone        = "{{ $.Zone }}"
        region      = "{{ $.Region }}"
        machine     = "{{ poolMachine $existing.Pool $.Pools }}"
        pool        = "{{ $existing.Pool }}"
        provider    = "elastic_metal"
      }
{{- end }}
    },
    {
{{- range $i, $pool := .Pools }}
{{- $freshCount := sub $pool.Count (countExisting $pool.Name $.ExistingNodes) }}
{{- if gt $freshCount 0 }}
{{- range $j := seq 0 $freshCount }}
      "{{ $.EnvName }}-{{ $pool.Name }}-{{ printf "%03d" (add (add $j 1) (countExisting $pool.Name $.ExistingNodes)) }}" = {
        hostname    = scaleway_baremetal_server.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.hostname
        public_ip   = try(scaleway_baremetal_server.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.ipv4[0].address, "")
        failover_ip = ""
        private_ip  = try(scaleway_baremetal_server.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.private_ips[0].address, "")
        private_mac = ""
        server_id   = scaleway_baremetal_server.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.id
        zone        = "{{ $.Zone }}"
        region      = "{{ $.Region }}"
        machine     = "{{ $pool.Machine }}"
        pool        = "{{ $pool.Name }}"
        provider    = "elastic_metal"
      }
{{- end }}
{{- end }}
{{- end }}
    },
  )
}
`
