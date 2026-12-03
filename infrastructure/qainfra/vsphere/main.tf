# Root template for QA_INFRA_PROVIDER=vsphere; opentofu.go rewrites the module source to the pinned qa-infra commit.
# Credentials come from VSPHERE_SERVER/VSPHERE_USER/VSPHERE_PASSWORD, never from tfvars.
module "cluster_nodes" {
  source = "placeholder-for-remote-module"

  vsphere_datacenter      = var.vsphere_datacenter
  vsphere_compute_cluster = var.vsphere_compute_cluster
  vsphere_datastore       = var.vsphere_datastore
  vsphere_network         = var.vsphere_network
  vsphere_template        = var.vsphere_template
  vsphere_firmware        = var.vsphere_firmware
  vsphere_folder          = var.vsphere_folder
  vsphere_hostname_prefix = var.vsphere_hostname_prefix

  ssh_user        = var.ssh_user
  public_ssh_key  = var.public_ssh_key
  private_ssh_key = var.private_ssh_key
  fqdn            = var.fqdn

  num_cpus         = var.num_cpus
  memory_mb        = var.memory_mb
  disk_size_gb     = var.disk_size_gb
  enable_disk_uuid = var.enable_disk_uuid
  vm_extra_config  = var.vm_extra_config

  nodes        = var.nodes
  run_id       = var.run_id
  qa_infra_sha = var.qa_infra_sha
  arch         = var.arch
}

output "fqdn" {
  value = module.cluster_nodes.fqdn
}

output "kube_api_host" {
  value = module.cluster_nodes.kube_api_host
}

output "cluster_nodes_json" {
  value = module.cluster_nodes.cluster_nodes_json
}
