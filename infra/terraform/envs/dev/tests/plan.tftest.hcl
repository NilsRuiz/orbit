# terraform test, offline: mock providers stand in for GCP and Scaleway, the backend is
# not used. Run from this directory: terraform init -backend=false && terraform test
#
# The environment must plan in both of its shapes (ADR-0016): GCP satellites only (the
# default, no Scaleway account), and with satellites on Scaleway.

mock_provider "google" {}
mock_provider "scaleway" {}

# Every input the tests rely on is set here: terraform test also reads a local
# terraform.tfvars, which must not change the outcome.
variables {
  project_id          = "orbit-test"
  github_repository   = "NilsRuiz/orbit"
  leaf_ca_cert_file   = "tests/fake-leaf-ca.txt"
  edge_external_cidrs = []
  scaleway_nodes      = {}
  # A real file of the configuration, as the key: the test must not read the user's ~.
  scaleway_ssh_public_key_file = "tests/fake-leaf-ca.txt"
}

# The default: no Scaleway node, no public leaf port. It once failed on coalesce(null, "")
# for the Scaleway module's hub_leaf_url.
run "gcp_only_plans" {
  command = plan

  assert {
    condition     = module.network.hub_leaf_public_ip == null
    error_message = "GCP only: no public leaf address."
  }
  assert {
    condition     = output.hub_leaf_public_ip == "" && output.leaf_public_source_ranges == "[]"
    error_message = "GCP only: empty public leaf outputs, for bootstrap-hub.sh."
  }
}

run "with_scaleway_nodes_plans" {
  command = plan

  variables {
    scaleway_nodes = {
      sat-4 = { labels = { "orbit.io/constellation" = "gamma" } }
      sat-5 = { labels = { "orbit.io/constellation" = "gamma" } }
    }
  }
  assert {
    condition     = toset(keys(module.edge_scaleway.nodes)) == toset(["sat-4", "sat-5"])
    error_message = "With scaleway_nodes, the Scaleway module plans exactly those nodes."
  }
}
