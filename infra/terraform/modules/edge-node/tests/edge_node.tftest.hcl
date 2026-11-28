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
  nodes = {
    sat-1 = { labels = { "orbit.io/constellation" = "alpha" } }
    sat-2 = { labels = { "orbit.io/constellation" = "beta", "orbit.io/plane" = "2" } }
  }
}

run "each_node_has_its_own_service_account_and_secret" {
  command = apply

  assert {
    condition     = google_compute_instance.node["sat-1"].service_account[0].email == google_service_account.edge["sat-1"].email
    error_message = "sat-1's VM must run as sat-1's service account."
  }
  assert {
    condition     = google_service_account.edge["sat-1"].email != google_service_account.edge["sat-2"].email
    error_message = "Nodes must not share a service account: it could read every node's credentials."
  }
  assert {
    condition     = google_secret_manager_secret_iam_member.nats_creds["sat-1"].member == "serviceAccount:${google_service_account.edge["sat-1"].email}"
    error_message = "sat-1's secret must be readable by sat-1's service account."
  }
  assert {
    condition     = google_secret_manager_secret_iam_member.nats_creds["sat-1"].secret_id == google_secret_manager_secret.nats_creds["sat-1"].id
    error_message = "sat-1's binding must be on sat-1's secret, not another node's."
  }
  assert {
    condition     = google_secret_manager_secret_iam_member.nats_creds["sat-1"].role == "roles/secretmanager.secretAccessor"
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
    condition     = strcontains(google_compute_instance.node["sat-2"].metadata_startup_script, "NODE_LABELS=\"orbit.io/constellation=beta,orbit.io/plane=2\"")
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
