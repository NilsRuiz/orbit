# terraform test, offline: a mock google provider stands in for GCP. Run from the module
# directory: terraform init -backend=false && terraform test

mock_provider "google" {}

variables {
  name   = "orbit-dev"
  region = "europe-west1"
}

# GCP satellites only (the default): nothing public is reserved, nothing extra is billed.
run "gcp_only_reserves_no_public_address" {
  command = apply

  assert {
    condition     = length(google_compute_address.hub_leaf_public) == 0
    error_message = "No public leaf address without satellites outside GCP (ADR-0016)."
  }
  assert {
    condition     = output.hub_leaf_public_ip == null
    error_message = "hub_leaf_public_ip must be empty with GCP satellites only."
  }
  assert {
    condition     = google_compute_address.hub_leaf.address_type == "INTERNAL"
    error_message = "The GCP satellites' leaf address stays internal."
  }
}

# Satellites outside GCP: one external address, in the hub's region, beside the internal one.
run "public_leaf_reserves_one_external_address" {
  command = apply

  variables {
    public_leaf = true
  }
  assert {
    condition     = length(google_compute_address.hub_leaf_public) == 1
    error_message = "public_leaf must reserve exactly one public address."
  }
  assert {
    condition     = google_compute_address.hub_leaf_public[0].address_type == "EXTERNAL" && google_compute_address.hub_leaf_public[0].region == "europe-west1"
    error_message = "The public leaf address must be external, in the hub's region."
  }
  assert {
    condition     = google_compute_address.hub_leaf.address_type == "INTERNAL"
    error_message = "The internal leaf address must stay, for the GCP satellites."
  }
}
