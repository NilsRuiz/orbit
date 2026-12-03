output "network_id" {
  value = google_compute_network.this.id
}

output "network_name" {
  value = google_compute_network.this.name
}

output "subnet_id" {
  value = google_compute_subnetwork.this.id
}

output "subnet_name" {
  value = google_compute_subnetwork.this.name
}

output "pods_range_name" {
  value = "pods"
}

output "services_range_name" {
  value = "services"
}

output "hub_network_tag" {
  value = var.hub_network_tag
}

output "edge_network_tag" {
  value = var.edge_network_tag
}

output "hub_leaf_ip" {
  description = "Static internal IP of the hub's leaf-node load balancer (port 7422)."
  value       = google_compute_address.hub_leaf.address
}

output "hub_leaf_public_ip" {
  description = "Static public IP of the hub's leaf port for satellites outside GCP, or empty when public_leaf is off."
  value       = one(google_compute_address.hub_leaf_public[*].address)
}
