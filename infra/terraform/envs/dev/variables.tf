variable "project_id" {
  description = "GCP project ID."
  type        = string
}

variable "region" {
  description = "Region of the network and the state."
  type        = string
  default     = "europe-west1"
}

variable "zone" {
  description = "Zone of the hub cluster and the edge VMs (zonal: GKE free tier)."
  type        = string
  default     = "europe-west1-b"
}

variable "github_repository" {
  type        = string
  description = "owner/repo, e.g. jdoe/orbit."
}

variable "private_nodes" {
  description = "Private GKE nodes behind Cloud NAT: the production setting, off for cost (ADR-0005)."
  type        = bool
  default     = false
}

variable "master_authorized_cidrs" {
  description = "CIDRs allowed to reach the Kubernetes API, e.g. your IP/32. Empty = unrestricted."
  type        = list(string)
  default     = []
}

variable "k3s_version" {
  description = "k3s on the edge VMs, pinned: bump deliberately, never latest on a fleet."
  type        = string
  default     = "v1.37.2+k3s1" # the Kubernetes minor of the hub (k3d) and envtest
}

variable "edge_nodes" {
  description = "Edge nodes to create, keyed by node ID (a DNS-1123 label, e.g. sat-1)."
  type = map(object({
    machine_type = optional(string)
    labels       = optional(map(string), {})
  }))
  # The same constellations as the docker compose and k3d fleets (hack/demo/fleet.yaml).
  default = {
    sat-1 = { labels = { "orbit.io/constellation" = "alpha" } }
    sat-2 = { labels = { "orbit.io/constellation" = "alpha" } }
    sat-3 = { labels = { "orbit.io/constellation" = "beta" } }
  }
}

variable "gitops_ref" {
  description = "Ref of github_repository the edge VMs bootstrap Flux from (main, or a branch to try a change)."
  type        = string
  default     = "main"
}

variable "leaf_ca_cert_file" {
  description = "Path to the leaf CA's certificate, PEM, public (written by orbit-creds tls-ca next to the NATS keys, e.g. ~/.config/orbit/nats/leaf-ca.crt): the edge nodes verify the hub's TLS leaf port against it (ADR-0016). Empty: the nodes cannot join the hub (a warning, so that CI can still plan)."
  type        = string
  default     = ""
}

variable "edge_external_cidrs" {
  description = "Addresses of the satellites outside GCP (e.g. Scaleway), as CIDRs: the only sources allowed on the hub's public leaf port (ADR-0016). Empty (the default): GCP satellites only, no public leaf port."
  type        = list(string)
  default     = []
  validation {
    condition     = alltrue([for c in var.edge_external_cidrs : can(cidrhost(c, 0)) && c != "0.0.0.0/0"])
    error_message = "edge_external_cidrs must be CIDRs (e.g. 51.15.1.2/32), never 0.0.0.0/0: the leaf port is not for the whole internet."
  }
}

variable "scaleway_nodes" {
  description = "Edge nodes on Scaleway, keyed by node ID (ADR-0016), e.g. { sat-4 = { labels = { \"orbit.io/constellation\" = \"gamma\" } } }. Empty (the default): a GCP-only fleet, no Scaleway resource, no Scaleway account needed."
  type = map(object({
    commercial_type = optional(string)
    labels          = optional(map(string), {})
  }))
  default = {}
}

variable "scaleway_zone" {
  description = "Scaleway zone of the Scaleway edge nodes, e.g. fr-par-1 (Paris)."
  type        = string
  default     = "fr-par-1"
}

variable "scaleway_ssh_public_key_file" {
  description = "Path to your SSH public key, registered in the Scaleway project so that hack/scaleway/upload-node-creds.sh can copy the credentials. Empty: use keys already registered there. SSH is allowed from master_authorized_cidrs only."
  type        = string
  default     = ""
}
