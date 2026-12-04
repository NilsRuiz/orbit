# terraform test, offline: a mock scaleway provider stands in for Scaleway. Run from the
# module directory: terraform init -backend=false && terraform test

mock_provider "scaleway" {
  mock_resource "scaleway_instance_ip" {
    defaults = { address = "51.15.0.1" }
  }
}

variables {
  name_prefix       = "orbit-dev"
  k3s_version       = "v1.37.2+k3s1"
  hub_leaf_url      = "nats-leaf://34.76.1.2:7422"
  leaf_ca_cert      = "-----BEGIN CERTIFICATE-----\nMIIBtest\n-----END CERTIFICATE-----\n"
  gitops_repo       = "NilsRuiz/orbit"
  ssh_allowed_cidrs = ["203.0.113.10/32"]
  nodes = {
    sat-4 = { labels = { "orbit.io/constellation" = "gamma" } }
    sat-5 = { labels = { "orbit.io/constellation" = "gamma" }, commercial_type = "DEV1-M" }
  }
}

# Without nodes (the default in envs/dev): nothing at all, so no Scaleway account needed.
run "no_nodes_no_resources" {
  command = apply

  variables {
    nodes = {}
  }
  assert {
    condition = (length(scaleway_instance_server.node) + length(scaleway_instance_ip.node) +
    length(scaleway_instance_security_group.edge) + length(scaleway_iam_ssh_key.admin)) == 0
    error_message = "No node: no Scaleway resource at all."
  }
}

run "each_node_has_its_own_ip_and_type" {
  command = apply

  assert {
    condition = alltrue([for id, vm in scaleway_instance_server.node :
    vm.ip_id == scaleway_instance_ip.node[id].id])
    error_message = "Each instance must use its own node's IP."
  }
  assert {
    condition     = length(distinct([for ip in scaleway_instance_ip.node : ip.id])) == length(var.nodes)
    error_message = "Nodes must not share an IP: the hub's allowlist is per node."
  }
  assert {
    condition     = scaleway_instance_server.node["sat-4"].type == "PLAY2-NANO" && scaleway_instance_server.node["sat-5"].type == "DEV1-M"
    error_message = "The default type is PLAY2-NANO (#191); a node may override it."
  }
  assert {
    condition     = scaleway_instance_server.node["sat-4"].image == "debian_bookworm"
    error_message = "The image is the label debian_bookworm, as the GCP satellites' Debian 12."
  }
}

# Nothing comes in but SSH from the allowed sources.
run "only_ssh_from_the_allowed_sources" {
  command = apply

  assert {
    condition     = scaleway_instance_security_group.edge[0].inbound_default_policy == "drop"
    error_message = "Inbound must be dropped by default: the node dials the hub, never the reverse."
  }
  assert {
    condition = alltrue([for r in scaleway_instance_security_group.edge[0].inbound_rule :
    r.action == "accept" && r.protocol == "TCP" && r.port == 22 && contains(var.ssh_allowed_cidrs, r.ip_range)])
    error_message = "The only inbound rules: SSH (22/TCP) from ssh_allowed_cidrs."
  }
  assert {
    condition     = length(scaleway_instance_security_group.edge[0].inbound_rule) == length(var.ssh_allowed_cidrs)
    error_message = "One inbound rule per allowed source, nothing more."
  }
}

run "startup_script_gets_the_node_values" {
  command = apply

  assert {
    condition     = strcontains(yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].content, "NODE_ID=\"sat-4\"")
    error_message = "NODE_ID not rendered."
  }
  assert {
    condition     = strcontains(yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].content, "NODE_LABELS=\"orbit.io/constellation=gamma,orbit.io/provider=scaleway\"")
    error_message = "NODE_LABELS not rendered."
  }
  assert {
    condition     = strcontains(yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].content, "HUB_LEAF_URL=\"nats-leaf://34.76.1.2:7422\"")
    error_message = "HUB_LEAF_URL must be the hub's public leaf URL."
  }
  assert {
    condition     = strcontains(yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].content, "LEAF_CA_CERT='-----BEGIN CERTIFICATE-----\nMIIBtest\n-----END CERTIFICATE-----'")
    error_message = "The leaf CA's certificate must be rendered (ADR-0016)."
  }
}

# The credentials come over SSH, as a file: no secret in user data, no Secret Manager.
run "credentials_come_from_the_copied_file" {
  command = apply

  assert {
    condition     = strcontains(yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].content, "CREDS_FILE=\"/etc/orbit/nats-creds\"")
    error_message = "The script must wait for the credentials file copied over SSH."
  }
  assert {
    condition = !strcontains(yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].content, "secretmanager.googleapis.com") && !strcontains(
    yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].content, "SECRET=")
    error_message = "No GCP Secret Manager step outside GCP."
  }
}

run "outputs_match_the_common_interface" {
  command = apply

  assert {
    condition     = output.nodes["sat-4"].name == "orbit-dev-sat-4" && output.nodes["sat-4"].public_ip == "51.15.0.1" && output.nodes["sat-4"].internal_ip == null
    error_message = "nodes must give name, internal_ip and public_ip, as modules/edge-node."
  }
  assert {
    condition     = output.public_cidrs == ["51.15.0.1/32", "51.15.0.1/32"]
    error_message = "public_cidrs must be the nodes' addresses as /32, for the hub's allowlist."
  }
}

run "ssh_key_registered_only_when_given" {
  command = apply

  variables {
    ssh_public_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest admin"
  }
  assert {
    condition     = length(scaleway_iam_ssh_key.admin) == 1 && scaleway_iam_ssh_key.admin[0].public_key == var.ssh_public_key
    error_message = "A given SSH public key must be registered."
  }
}

run "ssh_from_anywhere_is_refused" {
  command = plan

  variables {
    ssh_allowed_cidrs = ["0.0.0.0/0"]
  }
  expect_failures = [var.ssh_allowed_cidrs]
}

# The script runs at every boot, as on GCP (#191): cloud-init runs a user-data script at the
# first boot only, and both Scaleway instances rebooted while it waited for credentials.
# cloud-config installs it in scripts/per-boot, which cloud-init runs at every boot,
# the first one included.
run "startup_script_runs_at_every_boot" {
  command = apply

  assert {
    condition     = startswith(scaleway_instance_server.node["sat-4"].user_data["cloud-init"], "#cloud-config\n")
    error_message = "user_data must be cloud-config, not a bare script (run once by cloud-init)."
  }
  assert {
    condition = (yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].path ==
    "/var/lib/cloud/scripts/per-boot/orbit-edge.sh")
    error_message = "The startup script must be installed in cloud-init's scripts/per-boot."
  }
  assert {
    condition     = yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].permissions == "0700"
    error_message = "The script must be executable, by root only: cloud-init runs per-boot scripts as files."
  }
  assert {
    condition     = startswith(yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].content, "#!/usr/bin/env bash")
    error_message = "The installed file must be the shared startup script."
  }
}

# The module says where the node runs: a caller's orbit.io/provider is overridden.
run "provider_label_is_set_by_the_module" {
  command = apply

  variables {
    nodes = {
      sat-4 = { labels = { "orbit.io/provider" = "gcp" } }
    }
  }
  assert {
    condition     = strcontains(yamldecode(scaleway_instance_server.node["sat-4"].user_data["cloud-init"]).write_files[0].content, "NODE_LABELS=\"orbit.io/provider=scaleway\"")
    error_message = "orbit.io/provider must be scaleway, whatever the caller says."
  }
}
