variable "vsphere_datacenter" {
  type = string
}

variable "vsphere_compute_cluster" {
  type = string
}

variable "vsphere_datastore" {
  type = string
}

variable "vsphere_network" {
  type = string
}

variable "vsphere_template" {
  type = string
}

variable "vsphere_firmware" {
  type    = string
  default = "bios"
}

variable "vsphere_folder" {
  type    = string
  default = ""
}

variable "vsphere_hostname_prefix" {
  type = string
}

variable "ssh_user" {
  type = string
}

variable "public_ssh_key" {
  type = string
}

variable "private_ssh_key" {
  type    = string
  default = ""
}

variable "fqdn" {
  type    = string
  default = ""
}

variable "num_cpus" {
  type    = number
  default = 4
}

variable "memory_mb" {
  type    = number
  default = 8192
}

variable "disk_size_gb" {
  type    = number
  default = 0
}

variable "enable_disk_uuid" {
  type    = bool
  default = false
}

variable "vm_extra_config" {
  type    = map(string)
  default = {}
}

variable "run_id" {
  type    = string
  default = ""
}

variable "qa_infra_sha" {
  type    = string
  default = ""
}

variable "arch" {
  type    = string
  default = ""
}

variable "nodes" {
  description = "Configuration for cluster nodes"
  type = list(object({
    count     = number
    role      = list(string)
    num_cpus  = optional(number)
    memory_mb = optional(number)
    os        = optional(string, "linux")
  }))
}
