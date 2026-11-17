package provisioner

func init() {
	RegisterTemplate("scaleway", scalewayDediboxTemplate)
}

// Supports two credential shapes:
//   new shape (plasmactl-auth): ScalewayAccessKey/SecretKey + ProjectID →
//     3-var provider block matching scaleway/scaleway TF provider requirements.
//   legacy shape: APIToken → single-var form (historically only set
//     secret_key; lacks access_key + project_id, so it works only for
//     unauthenticated reads. Left intact so existing Scaleway platforms
//     keep running until they migrate.)
const scalewayDediboxTemplate = `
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
  zone       = "{{ .Zone }}"
}

variable "api_token" {
  description = "Scaleway API secret key (deprecated single-token form)"
  type        = string
  sensitive   = true
  default     = "{{ .APIToken }}"
}

{{- if .ProjectID }}

variable "project_id" {
  description = "Scaleway project ID"
  type        = string
  default     = "{{ .ProjectID }}"
}
{{- end }}
{{- end }}

# --- Adopted resources (one per ExistingNode) ---
#
# Adopted servers live in their own address space, _existing_<i>, so that
# raising a pool's Count adds a machine instead of renumbering the ones that
# are already running. Same shape as template_ovh.go.
#
# Only the server is adopted. The OS install, the failover IP and the RPN group
# of an already-built platform cannot be imported - nothing carries their ids -
# so they are not rendered here either. Rendering them without a matching
# import is what made a tofu apply reinstall five live machines.
#
# ignore_changes = all because the offer, the hostname and everything else are
# whatever the running machine already is. Adoption describes reality; it does
# not reconcile it.
{{- range $i, $pool := .Pools }}
{{- range $_, $existing := $.ExistingNodes }}
{{- if eq $existing.Pool $pool.Name }}

import {
  to = scaleway_dedibox_server.{{ $.EnvName | replace "-" "_" }}_{{ $existing.Pool | replace "-" "_" }}_existing_{{ $existing.Index }}
  id = "{{ $existing.ImportID }}"
}

resource "scaleway_dedibox_server" "{{ $.EnvName | replace "-" "_" }}_{{ $existing.Pool | replace "-" "_" }}_existing_{{ $existing.Index }}" {
  offer_id = data.scaleway_dedibox_offer.offer_{{ $i }}.offer_id
{{- if $.ProjectID }}
  project_id = {{ if $.ScalewayAccessKey }}var.scaleway_project_id{{ else }}var.project_id{{ end }}
{{- end }}

  lifecycle {
    ignore_changes = all
  }
}
{{- end }}
{{- end }}
{{- end }}

# --- Offer lookups ---
{{- range $i, $pool := .Pools }}

data "scaleway_dedibox_offer" "offer_{{ $i }}" {
  name = "{{ $pool.Machine }}"
}
{{- end }}

# --- Server ordering ---
{{- range $i, $pool := .Pools }}
{{- $freshCount := sub $pool.Count (countExisting $pool.Name $.ExistingNodes) }}
{{- if gt $freshCount 0 }}
{{- range $j := seq 0 $freshCount }}

resource "scaleway_dedibox_server" "{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}" {
  offer_id = data.scaleway_dedibox_offer.offer_{{ $i }}.offer_id
{{- if $.ProjectID }}
  project_id = {{ if $.ScalewayAccessKey }}var.scaleway_project_id{{ else }}var.project_id{{ end }}
{{- end }}
}
{{- end }}
{{- end }}
{{- end }}

# --- OS installation ---
{{- if .Image }}
{{- range $i, $pool := .Pools }}
{{- $freshCount := sub $pool.Count (countExisting $pool.Name $.ExistingNodes) }}
{{- if gt $freshCount 0 }}
{{- range $j := seq 0 $freshCount }}

resource "scaleway_dedibox_server_install" "{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}" {
  server_id = scaleway_dedibox_server.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.id
  os_id     = "{{ $.Image }}"
  hostname  = "{{ $.EnvName }}-{{ $pool.Name }}-{{ printf "%03d" (add $j 1) }}"
{{- if $.SSHKeyID }}
  ssh_key_ids = ["{{ $.SSHKeyID }}"]
{{- end }}
}
{{- end }}
{{- end }}
{{- end }}
{{- end }}

# --- Failover IPs ---
{{- range $i, $pool := .Pools }}
{{- $freshCount := sub $pool.Count (countExisting $pool.Name $.ExistingNodes) }}
{{- if gt $freshCount 0 }}
{{- range $j := seq 0 $freshCount }}

resource "scaleway_dedibox_failover_ip" "{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}" {
  offer_id  = 1
{{- if $.ProjectID }}
  project_id = {{ if $.ScalewayAccessKey }}var.scaleway_project_id{{ else }}var.project_id{{ end }}
{{- end }}
  server_id = scaleway_dedibox_server.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.id
}
{{- end }}
{{- end }}
{{- end }}

# --- RPN group (private network) ---
#
# Greenfield only. An already-built platform already has its RPN group, and
# nothing carries its id, so it cannot be imported - rendering it would plan to
# create a second one and move the servers into it. Managing the RPN group of an
# adopted platform needs its id recorded first; until then this stays out of the
# way rather than guessing.
{{- if not .ExistingNodes }}

resource "scaleway_dedibox_rpn_group" "{{ .EnvName | replace "-" "_" }}" {
  name = "{{ .EnvName }}"
{{- if .ProjectID }}
  project_id = {{ if .ScalewayAccessKey }}var.scaleway_project_id{{ else }}var.project_id{{ end }}
{{- end }}
  type = "standard"
  server_ids = [
{{- range $i, $pool := .Pools }}
{{- range $j := seq 0 $pool.Count }}
    scaleway_dedibox_server.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.id,
{{- end }}
{{- end }}
  ]
}
{{- end }}

output "servers" {
  description = "Provisioned servers"
  value = merge(
    {
{{- range $i, $pool := .Pools }}
{{- range $_, $existing := $.ExistingNodes }}
{{- if eq $existing.Pool $pool.Name }}
      "{{ if $existing.Hostname }}{{ $existing.Hostname }}{{ else }}{{ $.EnvName }}-{{ $existing.Pool }}-existing-{{ $existing.Index }}{{ end }}" = {
        hostname    = "{{ if $existing.Hostname }}{{ $existing.Hostname }}{{ else }}{{ $.EnvName }}-{{ $existing.Pool }}-existing-{{ $existing.Index }}{{ end }}"
        public_ip   = scaleway_dedibox_server.{{ $.EnvName | replace "-" "_" }}_{{ $existing.Pool | replace "-" "_" }}_existing_{{ $existing.Index }}.ip[0].address
        failover_ip = ""
        private_ip  = ""
        private_mac = ""
        server_id   = scaleway_dedibox_server.{{ $.EnvName | replace "-" "_" }}_{{ $existing.Pool | replace "-" "_" }}_existing_{{ $existing.Index }}.id
        zone        = "{{ $.Zone }}"
        region      = ""
        machine     = "{{ $pool.Machine }}"
        pool        = "{{ $existing.Pool }}"
        provider    = "scaleway"
      }
{{- end }}
{{- end }}
{{- end }}
    },
    {
{{- range $i, $pool := .Pools }}
{{- $freshCount := sub $pool.Count (countExisting $pool.Name $.ExistingNodes) }}
{{- if gt $freshCount 0 }}
{{- range $j := seq 0 $freshCount }}
    "{{ $.EnvName }}-{{ $pool.Name }}-{{ printf "%03d" (add $j 1) }}" = {
{{- if $.Image }}
      hostname    = scaleway_dedibox_server_install.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.hostname
{{- else }}
      hostname    = "{{ $.EnvName }}-{{ $pool.Name }}-{{ printf "%03d" (add $j 1) }}"
{{- end }}
      public_ip   = scaleway_dedibox_server.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.ip[0].address
      failover_ip = scaleway_dedibox_failover_ip.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.address
      private_ip  = ""
      private_mac = ""
      server_id   = scaleway_dedibox_server.{{ $.EnvName | replace "-" "_" }}_{{ $pool.Name | replace "-" "_" }}_{{ $j }}.id
      zone        = "{{ $.Zone }}"
      region      = ""
      machine     = "{{ $pool.Machine }}"
      pool        = "{{ $pool.Name }}"
      provider    = "scaleway"
    }
{{- end }}
{{- end }}
{{- end }}
    },
  )
}
`
