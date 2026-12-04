terraform {
  required_version = ">= 1.6"

  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 8.12"
    }
    # Edge nodes outside GCP (ADR-0016). Needs no credentials while scaleway_nodes is empty.
    scaleway = {
      source  = "scaleway/scaleway"
      version = "~> 2.94"
    }
  }

  # Bucket passed at init: terraform init -backend-config="bucket=<PROJECT_ID>-orbit-tfstate"
  backend "gcs" {
    prefix = "orbit/dev"
  }
}

provider "google" {
  project = var.project_id
  region  = var.region
  zone    = var.zone

  default_labels = local.labels
}

# Scaleway's project and API key come from the environment (SCW_DEFAULT_PROJECT_ID,
# SCW_ACCESS_KEY, SCW_SECRET_KEY), never from a file: needed only to apply Scaleway nodes.
provider "scaleway" {
  zone   = var.scaleway_zone
  region = substr(var.scaleway_zone, 0, length(var.scaleway_zone) - 2)
}

locals {
  labels = {
    project     = "orbit"
    environment = "dev"
    managed-by  = "terraform"
  }
}

module "network" {
  source = "../../modules/network"

  name       = "orbit-dev"
  region     = var.region
  enable_nat = var.private_nodes
  # The leaf port gets a public address only for satellites outside GCP (ADR-0016).
  public_leaf = length(var.edge_external_cidrs) > 0 || length(var.scaleway_nodes) > 0
}

module "hub" {
  source = "../../modules/gke-hub"

  project_id              = var.project_id
  name                    = "orbit-hub-dev"
  zone                    = var.zone
  network_id              = module.network.network_id
  subnet_id               = module.network.subnet_id
  pods_range_name         = module.network.pods_range_name
  services_range_name     = module.network.services_range_name
  network_tag             = module.network.hub_network_tag
  private_nodes           = var.private_nodes
  master_authorized_cidrs = var.master_authorized_cidrs
  labels                  = local.labels
}

module "edge" {
  source = "../../modules/edge-node"

  name_prefix  = "orbit-dev"
  nodes        = var.edge_nodes
  zone         = var.zone
  subnet_id    = module.network.subnet_id
  network_tag  = module.network.edge_network_tag
  k3s_version  = var.k3s_version
  hub_leaf_url = "nats-leaf://${module.network.hub_leaf_ip}:7422"
  leaf_ca_cert = local.leaf_ca_cert
  gitops_repo  = var.github_repository
  gitops_ref   = var.gitops_ref
  labels       = local.labels
}

# Satellites on Scaleway (ADR-0016): none by default, and then nothing is created and no
# Scaleway account is needed. They dial the hub's public leaf port; their addresses are
# the only ones it lets in (local.leaf_public_sources).
module "edge_scaleway" {
  source = "../../modules/edge-node-scaleway"

  name_prefix = "orbit-dev"
  nodes       = var.scaleway_nodes
  zone        = var.scaleway_zone
  k3s_version = var.k3s_version
  # Null without satellites outside GCP: then this module creates nothing and the URL is
  # unused. Not coalesce(): it rejects "" as well as null, and fails.
  hub_leaf_url      = "nats-leaf://${module.network.hub_leaf_public_ip == null ? "" : module.network.hub_leaf_public_ip}:7422"
  leaf_ca_cert      = local.leaf_ca_cert
  gitops_repo       = var.github_repository
  gitops_ref        = var.gitops_ref
  ssh_allowed_cidrs = var.master_authorized_cidrs
  ssh_public_key    = local.scaleway_ssh_public_key
  tags              = [for k, v in local.labels : "${k}=${v}"]
}

locals {
  # Missing file: empty (tflint runs in a container, where ~ is not the user's); the check
  # below says so when Scaleway nodes need it.
  scaleway_ssh_key_path   = pathexpand(var.scaleway_ssh_public_key_file)
  scaleway_ssh_public_key = var.scaleway_ssh_public_key_file != "" && fileexists(local.scaleway_ssh_key_path) ? trimspace(file(local.scaleway_ssh_key_path)) : ""

  # Sources allowed on the hub's public leaf port: the satellites outside GCP.
  leaf_public_sources = concat(var.edge_external_cidrs, module.edge_scaleway.public_cidrs)

  # Missing file: empty, as unset (tflint runs in a container, where ~ is not the user's).
  leaf_ca_cert_path = pathexpand(var.leaf_ca_cert_file)
  leaf_ca_cert      = var.leaf_ca_cert_file != "" && fileexists(local.leaf_ca_cert_path) ? file(local.leaf_ca_cert_path) : ""
}

# A warning, not an error: CI plans without it.
check "leaf_ca_cert" {
  assert {
    condition     = local.leaf_ca_cert != ""
    error_message = "leaf_ca_cert_file is not set, or its file does not exist: the edge nodes will not trust the hub's TLS leaf port and will not join it. Run orbit-creds tls-ca and set it in terraform.tfvars (ADR-0016)."
  }
}

# A warning: without the key, hack/scaleway/upload-node-creds.sh cannot reach the nodes
# (unless a key is already registered in the Scaleway project).
check "scaleway_ssh_public_key" {
  assert {
    condition     = length(var.scaleway_nodes) == 0 || var.scaleway_ssh_public_key_file == "" || local.scaleway_ssh_public_key != ""
    error_message = "scaleway_ssh_public_key_file does not exist: no SSH key is registered for the Scaleway nodes, and the credentials cannot be copied to them."
  }
}
