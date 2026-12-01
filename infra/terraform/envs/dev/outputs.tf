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
