# Simulated edge nodes ("satellites"): one spot VM per node, running k3s, that joins the
# fleet from its startup script alone (no SSH, no token): k3s, its orbit-node ConfigMap, its
# NATS credentials from Secret Manager, then the single bootstrap apply of
# gitops/clusters/edge/flux-system (gitops/README.md).
#
# Provider-neutral interface (ADR-0001): inputs `nodes`, `k3s_version`, `machine_type`,
# `hub_leaf_url`; outputs `nodes`. A future `edge-node-scaleway` module must expose the same
# interface so envs can swap providers without other changes.

# One service account per node: it may read that node's credentials and nothing else
# (ADR-0010). A shared account would let any node read every node's credentials.
resource "google_service_account" "edge" {
  for_each = var.nodes

  account_id   = "${var.name_prefix}-${each.key}"
  display_name = "Orbit edge node ${each.key}"
  description  = "Reads ${each.key}'s NATS credentials; no other permission."
}

# The node's NATS credentials (orbit-creds node). Terraform creates the secret only: its
# value is added by hack/gcp/upload-node-creds.sh, so it never enters the Terraform state.
resource "google_secret_manager_secret" "nats_creds" {
  for_each = var.nodes

  secret_id = "${var.name_prefix}-${each.key}-nats-creds"
  labels    = var.labels

  replication {
    auto {}
  }
}

resource "google_secret_manager_secret_iam_member" "nats_creds" {
  for_each = var.nodes

  secret_id = google_secret_manager_secret.nats_creds[each.key].id
  role      = "roles/secretmanager.secretAccessor"
  member    = "serviceAccount:${google_service_account.edge[each.key].email}"
}

resource "google_compute_instance" "node" {
  for_each = var.nodes

  name         = "${var.name_prefix}-${each.key}"
  zone         = var.zone
  machine_type = coalesce(each.value.machine_type, var.machine_type)
  tags         = [var.network_tag]

  labels = merge(var.labels, {
    orbit-node-id = each.key
    orbit-role    = "edge"
  })

  scheduling {
    provisioning_model          = "SPOT"
    preemptible                 = true
    automatic_restart           = false
    instance_termination_action = "STOP"
  }

  boot_disk {
    initialize_params {
      image = var.image
      size  = 20
      type  = "pd-standard"
    }
  }

  network_interface {
    subnetwork = var.subnet_id
    # Ephemeral public IP for egress (image pulls) since Cloud NAT is off by default.
    dynamic "access_config" {
      for_each = var.public_ip ? [1] : []
      content {}
    }
  }

  service_account {
    email = google_service_account.edge[each.key].email
    # Access is decided by IAM, which grants this account one secret only; the
    # cloud-platform scope is Google's recommended pairing with a dedicated account.
    scopes = ["https://www.googleapis.com/auth/cloud-platform"]
  }

  shielded_instance_config {
    enable_secure_boot = true
  }

  metadata = {
    enable-oslogin = "TRUE"
  }

  # Shared with the other providers' edge modules (ADR-0016): only the credentials step differs.
  metadata_startup_script = templatefile("${path.module}/../../templates/edge-startup.sh.tftpl", {
    node_id = each.key
    # orbit.io/provider is set here, after the caller's labels: it always says where the
    # node runs, and Fleets may select on it.
    node_labels  = join(",", [for k, v in merge(each.value.labels, { "orbit.io/provider" = "gcp" }) : "${k}=${v}"])
    k3s_version  = var.k3s_version
    hub_leaf_url = var.hub_leaf_url
    leaf_ca_cert = trimspace(var.leaf_ca_cert)
    creds_source = "gcp_secret_manager"
    secret_name  = google_secret_manager_secret.nats_creds[each.key].name
    creds_file   = ""
    gitops_repo  = var.gitops_repo
    gitops_ref   = var.gitops_ref
  })

  # The VM reads its secret at boot: grant access first.
  depends_on = [google_secret_manager_secret_iam_member.nats_creds]
}
