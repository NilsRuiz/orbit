output "nodes" {
  description = "node_id => { name, internal_ip, public_ip }: name, internal_ip and public_ip are common to every provider's edge module (ADR-0016). internal_ip is null: these nodes are outside the hub's VPC."
  value = {
    for id, vm in scaleway_instance_server.node : id => {
      name        = vm.name
      internal_ip = null
      public_ip   = scaleway_instance_ip.node[id].address
    }
  }
}

output "public_cidrs" {
  description = "The nodes' public IPv4 addresses as /32: the sources to allow on the hub's public leaf port (envs/dev edge_external_cidrs)."
  value       = [for ip in scaleway_instance_ip.node : "${ip.address}/32"]
}
