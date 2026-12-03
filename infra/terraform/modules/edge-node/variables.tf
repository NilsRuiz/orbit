variable "name_prefix" {
  description = "Prefix of the VM and service account names, e.g. orbit-dev."
  type        = string
  default     = "orbit"
}

variable "nodes" {
  description = "Edge nodes to create, keyed by node ID (a DNS-1123 label, e.g. sat-1). labels are the node's orbit.io/* labels (ORBIT_NODE_LABELS), which Fleets select on."
  type = map(object({
    machine_type = optional(string)
    labels       = optional(map(string), {})
  }))

  validation {
    condition     = alltrue([for id in keys(var.nodes) : can(regex("^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$", id))])
    error_message = "Node IDs must be DNS-1123 labels: they name the EdgeNode and are a NATS subject token."
  }
  validation {
    condition     = alltrue(flatten([for n in values(var.nodes) : [for k in keys(n.labels) : startswith(k, "orbit.io/")]]))
    error_message = "Node labels must start with orbit.io/: the agent refuses others (ADR-0007)."
  }
}

variable "zone" {
  description = "Zone of the edge VMs."
  type        = string
}

variable "subnet_id" {
  description = "Subnetwork the VMs attach to (network module)."
  type        = string
}

variable "network_tag" {
  description = "Network tag of the VMs, used by firewall rules."
  type        = string
  default     = "orbit-edge"
}

variable "machine_type" {
  type        = string
  default     = "e2-small"
  description = "Default machine type. Try t2a-standard-1 (ARM) in regions that offer it."
}

variable "image" {
  description = "Boot image. Debian 12: small, and k3s supports it."
  type        = string
  default     = "debian-cloud/debian-12"
}

variable "k3s_version" {
  type        = string
  description = "Pinned k3s version, e.g. v1.37.2+k3s1. Never use 'latest' on a fleet."
}

variable "public_ip" {
  description = "Ephemeral public IP for egress (images, GitHub). Needed while Cloud NAT is off (ADR-0005)."
  type        = bool
  default     = true
}

variable "labels" {
  description = "Labels on every VM, on top of orbit-node-id and orbit-role."
  type        = map(string)
  default     = {}
}

variable "hub_leaf_url" {
  description = "The hub's leaf-node URL, e.g. nats-leaf://10.10.0.5:7422 (network module's hub_leaf_ip)."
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
  description = "GitHub repository (owner/name) the VMs bootstrap Flux from. Public: fetched without credentials."
  type        = string
}

variable "gitops_ref" {
  description = "Branch, tag or commit of gitops_repo used for the bootstrap apply. Flux then follows the branch in gitops/clusters/edge/flux-system."
  type        = string
  default     = "main"
}
