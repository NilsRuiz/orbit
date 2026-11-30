output "nodes" {
  description = "node_id => { name, internal_ip, service_account, nats_creds_secret }"
  value = {
    for id, vm in google_compute_instance.node : id => {
      name              = vm.name
      internal_ip       = vm.network_interface[0].network_ip
      service_account   = google_service_account.edge[id].email
      nats_creds_secret = google_secret_manager_secret.nats_creds[id].secret_id
    }
  }
}
