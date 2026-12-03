output "hub_get_credentials" {
  description = "Command that writes the hub cluster's kubeconfig entry."
  value       = module.hub.get_credentials_command
}

output "hub_leaf_ip" {
  description = "Static internal IP of the hub's leaf port: LEAF_LB_IP in the hub's orbit-hub ConfigMap (hack/gcp/bootstrap-hub.sh)."
  value       = module.network.hub_leaf_ip
}

output "edge_nodes" {
  description = "Edge nodes: VM name, internal IP, service account, and the Secret Manager secret of their NATS credentials."
  value       = module.edge.nodes
}

output "hub_leaf_public_ip" {
  description = "Public IP of the hub's leaf port for satellites outside GCP; empty with GCP satellites only (bootstrap-hub.sh)."
  value       = module.network.hub_leaf_public_ip == null ? "" : module.network.hub_leaf_public_ip
}

output "leaf_public_source_ranges" {
  description = "Sources allowed on the public leaf port, as a YAML flow list for the orbit-hub ConfigMap (bootstrap-hub.sh)."
  value       = "[${join(", ", local.leaf_public_sources)}]"
}

output "scaleway_edge_nodes" {
  description = "Edge nodes on Scaleway: name and public IP (hack/scaleway/upload-node-creds.sh)."
  value       = module.edge_scaleway.nodes
}
