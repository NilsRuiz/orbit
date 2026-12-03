# Edge nodes on Scaleway (ADR-0016): the same nodes as modules/edge-node, on another
# provider. Each instance runs k3s and joins the fleet from the shared startup script,
# through the hub's public leaf port; its NATS credentials are copied over SSH, so no
# secret lives in Terraform's state or in the instance's user data.
#
# No data source: planning needs no Scaleway credentials, so an environment with no
# Scaleway node (the default) plans and validates without a Scaleway account.

locals {
  base_tags = concat(var.tags, ["orbit-role=edge"])
}

# Its public IPv4: egress (k3s, images, GitHub) and the hub's allowlist (envs/dev
# edge_external_cidrs). Kept for the node's life: the hub's allowlist depends on it.
resource "scaleway_instance_ip" "node" {
  for_each = var.nodes

  zone = var.zone
  tags = concat(local.base_tags, ["orbit-node-id=${each.key}"])
}

# Nothing comes in but SSH from the administrator: the node dials the hub, never the
# reverse. Everything may go out.
resource "scaleway_instance_security_group" "edge" {
  count = length(var.nodes) > 0 ? 1 : 0

  name                    = "${var.name_prefix}-edge"
  zone                    = var.zone
  inbound_default_policy  = "drop"
  outbound_default_policy = "accept"
  stateful                = true

  dynamic "inbound_rule" {
    for_each = var.ssh_allowed_cidrs
    content {
      action   = "accept"
      protocol = "TCP"
      port     = 22
      ip_range = inbound_rule.value
    }
  }
}

resource "scaleway_iam_ssh_key" "admin" {
  count = var.ssh_public_key != "" && length(var.nodes) > 0 ? 1 : 0

  name       = "${var.name_prefix}-edge-admin"
  public_key = var.ssh_public_key
}

resource "scaleway_instance_server" "node" {
  for_each = var.nodes

  name              = "${var.name_prefix}-${each.key}"
  zone              = var.zone
  type              = coalesce(each.value.commercial_type, var.commercial_type)
  image             = var.image
  ip_id             = scaleway_instance_ip.node[each.key].id
  security_group_id = scaleway_instance_security_group.edge[0].id
  tags              = concat(local.base_tags, ["orbit-node-id=${each.key}"])

  # Shared with the other providers' edge modules: only the credentials step differs.
  user_data = {
    cloud-init = templatefile("${path.module}/../../templates/edge-startup.sh.tftpl", {
      node_id      = each.key
      node_labels  = join(",", [for k, v in each.value.labels : "${k}=${v}"])
      k3s_version  = var.k3s_version
      hub_leaf_url = var.hub_leaf_url
      leaf_ca_cert = trimspace(var.leaf_ca_cert)
      creds_source = "file"
      secret_name  = ""
      creds_file   = var.creds_file
      gitops_repo  = var.gitops_repo
      gitops_ref   = var.gitops_ref
    })
  }

  # The key must be registered before the instance is created to be installed on it.
  depends_on = [scaleway_iam_ssh_key.admin]
}
