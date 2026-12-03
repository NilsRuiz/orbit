terraform {
  required_version = ">= 1.6"

  required_providers {
    google = {
      source  = "hashicorp/google"
      version = "~> 8.12"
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

locals {
  labels = {
    project     = "orbit"
    environment = "dev"
    managed-by  = "terraform"
  }
}

module "network" {
  source = "../../modules/network"

  name        = "orbit-dev"
  region      = var.region
  enable_nat  = var.private_nodes
  public_leaf = length(var.edge_external_cidrs) > 0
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

locals {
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
