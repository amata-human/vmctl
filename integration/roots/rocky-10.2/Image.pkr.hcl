# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

packer {
  required_version = ">= 1.14.0"
  required_plugins {
    qemu = {
      version = "= 1.1.5"
      source  = "github.com/hashicorp/qemu"
    }
  }
}

variable "vm_ssh_authorized_key" {
  type      = string
  sensitive = true
}

variable "vm_ssh_private_key_file" {
  type      = string
  sensitive = true
}

source "qemu" "integration_root" {
  iso_url              = "https://download.rockylinux.org/pub/rocky/10.2/images/x86_64/Rocky-10-GenericCloud-Base-10.2-20260525.0.x86_64.qcow2"
  iso_checksum         = "file:https://download.rockylinux.org/pub/rocky/10.2/images/x86_64/CHECKSUM"
  disk_image           = true
  headless             = true
  format               = "qcow2"
  disk_size            = "16G"
  output_directory     = "output/integration-root"
  vm_name              = "rocky-10.2-root.qcow2"
  memory               = 2048
  cpus                 = 2
  cpu_model            = "max"
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "15m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-integration-root-rocky-10.2\nlocal-hostname: vm-integration-root-rocky-10.2\n"
    "user-data" = <<-CLOUD
      #cloud-config
      users:
        - name: vm
          groups: [wheel]
          shell: /bin/bash
          sudo: ALL=(ALL) NOPASSWD:ALL
          ssh_authorized_keys:
            - ${var.vm_ssh_authorized_key}
      disable_root: true
      ssh_pwauth: false
    CLOUD
  }
}

build {
  sources = ["source.qemu.integration_root"]

  provisioner "shell" {
    inline = ["cloud-init status --wait"]
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "x86_64"
  vm_cpu_model  = "max"
  vm_cpus       = "2"
  vm_memory_mib = "2048"
  vm_ssh_user   = "vm"
}
