# The interface common to every provider's edge module (ADR-0016): name_prefix, nodes,
# k3s_version, hub_leaf_url, leaf_ca_cert, gitops_repo, gitops_ref, as in modules/edge-node.

variable "name_prefix" {
  description = "Prefix of the instance names, e.g. orbit-dev."
  type        = string
  default     = "orbit"
}

variable "nodes" {
  description = "Edge nodes to create, keyed by node ID (a DNS-1123 label, e.g. sat-4). labels are the node's orbit.io/* labels (ORBIT_NODE_LABELS), which Fleets select on. Empty (the default): nothing is created, and no Scaleway credentials are needed."
  type = map(object({
    commercial_type = optional(string)
    labels          = optional(map(string), {})
  }))
  default = {}

  validation {
    condition     = alltrue([for id in keys(var.nodes) : can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", id))])
    error_message = "Node IDs must be DNS-1123 labels: they name the EdgeNode and are a NATS subject token."
  }
  validation {
    condition     = alltrue(flatten([for n in values(var.nodes) : [for k in keys(n.labels) : startswith(k, "orbit.io/")]]))
    error_message = "Node labels must start with orbit.io/: the agent refuses others (ADR-0007)."
  }
}

variable "k3s_version" {
  description = "Pinned k3s version, e.g. v1.37.2+k3s1. Never use 'latest' on a fleet."
  type        = string
}

variable "hub_leaf_url" {
  description = "The hub's public leaf-node URL, e.g. nats-leaf://34.76.1.2:7422 (envs/dev hub_leaf_public_ip): these nodes are outside the hub's VPC (ADR-0016)."
  type        = string
}

variable "leaf_ca_cert" {
  description = "The leaf CA's certificate, PEM (orbit-creds tls-ca-cert): public. The node verifies the hub's TLS leaf port against it (ADR-0016). Empty: the node cannot join the hub."
  type        = string
  default     = ""
  validation {
    condition     = var.leaf_ca_cert == "" || strcontains(var.leaf_ca_cert, "-----BEGIN CERTIFICATE-----")
    error_message = "leaf_ca_cert must be a PEM certificate (orbit-creds tls-ca-cert), or empty."
  }
}

variable "gitops_repo" {
  description = "GitHub repository (owner/name) the nodes bootstrap Flux from. Public: fetched without credentials."
  type        = string
}

variable "gitops_ref" {
  description = "Branch, tag or commit of gitops_repo used for the bootstrap apply. Flux then follows the branch in gitops/clusters/edge/flux-system."
  type        = string
  default     = "main"
}

# Scaleway only.

variable "zone" {
  description = "Scaleway zone of the instances."
  type        = string
  default     = "fr-par-1"
}

variable "commercial_type" {
  description = "Default instance type. PLAY2-NANO (2 vCPU AMD EPYC, 4 GB): ran the 2026-12-04 session without a reboot. DEV1-S (2 GB) rebooted every few minutes and crashed processes (#191, cause unknown); STARDUST1-S (1 GB) is too small for k3s, Flux, the leaf NATS, the agent and the payload."
  type        = string
  default     = "PLAY2-NANO"
}

variable "image" {
  description = "Image label, as the GCP satellites' Debian 12. A label, not a data source: planning needs no Scaleway credentials."
  type        = string
  default     = "debian_bookworm"
}

variable "ssh_allowed_cidrs" {
  description = "Sources allowed on SSH (port 22), e.g. the administrator's IPv4 as /32: the only inbound traffic, to copy the credentials (ADR-0016). Empty: no inbound at all."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for c in var.ssh_allowed_cidrs : can(cidrhost(c, 0)) && c != "0.0.0.0/0"])
    error_message = "ssh_allowed_cidrs must be CIDRs (e.g. 203.0.113.10/32), never 0.0.0.0/0."
  }
}

variable "ssh_public_key" {
  description = "An SSH public key to register in the Scaleway project, installed on new instances (root). Empty: use keys already registered in the project."
  type        = string
  default     = ""
}

variable "creds_file" {
  description = "Where the node waits for its NATS credentials, copied over SSH (ADR-0016). Removed once in the nats-leaf-creds Secret."
  type        = string
  default     = "/etc/orbit/nats-creds"
}

variable "tags" {
  description = "Tags on every instance and IP, on top of orbit-node-id and orbit-role."
  type        = list(string)
  default     = []
}
