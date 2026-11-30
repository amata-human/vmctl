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
variable "vm_parent_url" { type = string }
variable "vm_parent_checksum" { type = string }
variable "vm_parent_virtual_size_bytes" { type = string }
variable "test_arch" { type = string }

locals {
  vm_from = "stack-publishing/parent"
}

source "qemu" "node" {
  iso_url              = var.vm_parent_url
  iso_checksum         = var.vm_parent_checksum
  disk_image           = true
  qemu_binary          = var.test_arch == "aarch64" ? "qemu-system-aarch64" : "qemu-system-x86_64"
  machine_type         = var.test_arch == "aarch64" ? "virt" : "q35"
  accelerator          = "kvm"
  cpu_model            = "host"
  efi_boot             = var.test_arch == "aarch64"
  efi_firmware_code    = var.test_arch == "aarch64" ? "${path.root}/firmware/AAVMF_CODE.fd" : ""
  efi_firmware_vars    = var.test_arch == "aarch64" ? "${path.root}/firmware/AAVMF_VARS.fd" : ""
  efi_drop_efivars     = var.test_arch == "aarch64"
  headless             = true
  format               = "qcow2"
  use_backing_file     = true
  skip_compaction      = true
  disk_size            = "8G"
  output_directory     = "output/node"
  vm_name              = "node.qcow2"
  memory               = 1024
  cpus                 = 1
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "15m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-stack-publishing-build\nlocal-hostname: publishing-node\n"
    "user-data" = <<-CLOUD
      #cloud-config
      users:
        - name: vm
          groups: [adm, sudo]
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
  sources = ["source.qemu.node"]
  provisioner "shell" {
    inline = [
      "sudo cloud-init status --wait",
      "printf '%s\\n' 'stack publishing acceptance' | sudo tee /etc/vm-stack-publishing >/dev/null",
      "sudo cloud-init clean --logs",
      "sudo rm -f /var/lib/dbus/machine-id",
      "sudo truncate -s 0 /etc/machine-id"
    ]
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "x86_64"
  vm_cpu_model  = "host"
  vm_cpus       = "1"
  vm_memory_mib = "1024"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", user = "vm", command = ["test", "-f", "/etc/vm-stack-publishing"], attempts = 100, interval = "2s", timeout = "3s" } })
}
