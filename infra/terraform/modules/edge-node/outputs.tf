output "nodes" {
  description = "node_id => { name, internal_ip, public_ip, service_account, nats_creds_secret }. name, internal_ip and public_ip are common to every provider's edge module (ADR-0016); public_ip is null without public_ip."
  value = {
    for id, vm in google_compute_instance.node : id => {
      name              = vm.name
      internal_ip       = vm.network_interface[0].network_ip
      public_ip         = var.public_ip ? vm.network_interface[0].access_config[0].nat_ip : null
      service_account   = google_service_account.edge[id].email
      nats_creds_secret = google_secret_manager_secret.nats_creds[id].secret_id
    }
  }
}
