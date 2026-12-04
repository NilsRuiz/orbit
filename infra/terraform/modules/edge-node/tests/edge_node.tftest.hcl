# terraform test, offline: a mock google provider stands in for GCP. Run from the module
# directory: terraform init -backend=false && terraform test

mock_provider "google" {}

variables {
  name_prefix  = "orbit-dev"
  zone         = "europe-west1-b"
  subnet_id    = "projects/p/regions/europe-west1/subnetworks/orbit-dev"
  k3s_version  = "v1.37.2+k3s1"
  hub_leaf_url = "nats-leaf://10.10.0.5:7422"
  gitops_repo  = "NilsRuiz/orbit"
  leaf_ca_cert = "-----BEGIN CERTIFICATE-----\nMIIBtest\n-----END CERTIFICATE-----\n"
  nodes = {
    sat-1 = { labels = { "orbit.io/constellation" = "alpha" } }
    sat-2 = { labels = { "orbit.io/constellation" = "beta", "orbit.io/plane" = "2" } }
  }
}

run "each_node_has_its_own_service_account_and_secret" {
  command = apply

  # For every node, not only the first: a mix-up between nodes is the risk.
  assert {
    condition = alltrue([for id, vm in google_compute_instance.node :
    vm.service_account[0].email == google_service_account.edge[id].email])
    error_message = "Each VM must run as its own node's service account."
  }
  assert {
    condition     = length(distinct([for sa in google_service_account.edge : sa.email])) == length(var.nodes)
    error_message = "Nodes must not share a service account: it could read every node's credentials."
  }
  assert {
    condition = alltrue([for id, b in google_secret_manager_secret_iam_member.nats_creds :
    b.member == "serviceAccount:${google_service_account.edge[id].email}" && b.secret_id == google_secret_manager_secret.nats_creds[id].id])
    error_message = "Each node's secret must be readable by that node's service account only."
  }
  assert {
    condition     = alltrue([for b in google_secret_manager_secret_iam_member.nats_creds : b.role == "roles/secretmanager.secretAccessor"])
    error_message = "A node only reads its secret: secretAccessor, nothing wider."
  }
}

run "startup_script_gets_the_node_values" {
  command = apply

  assert {
    condition     = strcontains(google_compute_instance.node["sat-2"].metadata_startup_script, "NODE_ID=\"sat-2\"")
    error_message = "NODE_ID not rendered."
  }
  assert {
    condition     = strcontains(google_compute_instance.node["sat-2"].metadata_startup_script, "NODE_LABELS=\"orbit.io/constellation=beta,orbit.io/plane=2,orbit.io/provider=gcp\"")
    error_message = "NODE_LABELS must be the node's labels as k=v, comma-separated (ORBIT_NODE_LABELS)."
  }
  assert {
    condition     = strcontains(google_compute_instance.node["sat-2"].metadata_startup_script, "HUB_LEAF_URL=\"nats-leaf://10.10.0.5:7422\"")
    error_message = "HUB_LEAF_URL not rendered."
  }
  assert {
    condition     = strcontains(google_compute_instance.node["sat-2"].metadata_startup_script, "SECRET=\"${google_secret_manager_secret.nats_creds["sat-2"].name}\"")
    error_message = "The script must read sat-2's own secret."
  }
  assert {
    condition     = strcontains(google_compute_instance.node["sat-2"].metadata_startup_script, "INSTALL_K3S_VERSION=\"v1.37.2+k3s1\"")
    error_message = "k3s must be the pinned version."
  }
  # A download failing at boot stopped the script until the next boot (#91, first GCP run).
  assert {
    condition     = strcontains(google_compute_instance.node["sat-2"].metadata_startup_script, "retry install_k3s")
    error_message = "The k3s install must be retried: a failed download at boot must not stop the script."
  }
  assert {
    condition     = strcontains(google_compute_instance.node["sat-2"].metadata_startup_script, "retry fetch_repo")
    error_message = "The repository download must be retried: a failed download at boot must not stop the script."
  }
  assert {
    condition     = !strcontains(google_compute_instance.node["sat-2"].metadata_startup_script, "$${")
    error_message = "A bash $${...} escape was left unrendered."
  }
}

run "node_ids_must_be_dns_labels" {
  command = plan
  variables {
    nodes = { "sat.1" = {} }
  }
  expect_failures = [var.nodes]
}

run "node_labels_must_be_orbit_io_labels" {
  command = plan
  variables {
    nodes = { sat-1 = { labels = { "team" = "a" } } }
  }
  expect_failures = [var.nodes]
}

run "startup_script_gets_the_leaf_ca_certificate" {
  command = apply

  assert {
    condition     = strcontains(google_compute_instance.node["sat-1"].metadata_startup_script, "LEAF_CA_CERT='-----BEGIN CERTIFICATE-----\nMIIBtest\n-----END CERTIFICATE-----'")
    error_message = "The leaf CA's certificate must be rendered, trimmed, for the nats-leaf-ca ConfigMap (ADR-0016)."
  }
}

run "leaf_ca_cert_must_be_a_certificate" {
  command = plan

  variables {
    leaf_ca_cert = "not a certificate"
  }
  expect_failures = [var.leaf_ca_cert]
}

# On GCP the credentials come from Secret Manager, never from a copied file (ADR-0016).
run "credentials_come_from_secret_manager" {
  command = apply

  assert {
    condition     = !strcontains(google_compute_instance.node["sat-1"].metadata_startup_script, "CREDS_FILE")
    error_message = "No copied-file credentials step on GCP."
  }
}

# The module says where the node runs: a caller's orbit.io/provider is overridden.
run "provider_label_is_set_by_the_module" {
  command = apply

  variables {
    nodes = {
      sat-1 = { labels = { "orbit.io/provider" = "scaleway" } }
    }
  }
  assert {
    condition     = strcontains(google_compute_instance.node["sat-1"].metadata_startup_script, "NODE_LABELS=\"orbit.io/provider=gcp\"")
    error_message = "orbit.io/provider must be gcp, whatever the caller says."
  }
}
