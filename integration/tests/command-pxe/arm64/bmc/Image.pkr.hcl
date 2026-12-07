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

locals {
  vm_from = "library/ubuntu-26.04-arm64:latest"
}

variable "vm_parent_url" { type = string }
variable "vm_parent_checksum" { type = string }
variable "vm_parent_virtual_size_bytes" { type = string }

source "qemu" "bmc" {
  iso_url              = var.vm_parent_url
  iso_checksum         = var.vm_parent_checksum
  disk_image           = true
  qemu_binary          = "qemu-system-aarch64"
  accelerator          = "kvm"
  machine_type         = "virt"
  cpu_model            = "host"
  efi_boot             = true
  efi_firmware_code    = "/usr/share/AAVMF/AAVMF_CODE.fd"
  efi_firmware_vars    = "/usr/share/AAVMF/AAVMF_VARS.fd"
  efi_drop_efivars     = true
  headless             = true
  format               = "qcow2"
  use_backing_file     = true
  skip_compaction      = true
  disk_size            = "8G"
  output_directory     = "output/bmc"
  vm_name              = "bmc.qcow2"
  memory               = 1024
  cpus                 = 1
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "10m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-integration-command-pxe-bmc\nlocal-hostname: command-pxe-bmc\n"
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
  sources = ["source.qemu.bmc"]

  provisioner "file" {
    source      = "command-pxe-redfish"
    destination = "/tmp/command-pxe-redfish"
  }

  provisioner "file" {
    source      = "vm-bmc-virsh"
    destination = "/tmp/vm-bmc-virsh"
  }

  provisioner "file" {
    source      = "command-pxe-redfish.service"
    destination = "/tmp/command-pxe-redfish.service"
  }

  provisioner "shell" {
    execute_command = "chmod +x '{{ .Path }}'; sudo -E '{{ .Path }}'"
    script          = "provision.sh"
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "aarch64"
  vm_cpus       = "1"
  vm_memory_mib = "1024"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", user = "vm", timeout = "30s", command = ["sh", "-ceu", "systemctl is-active --quiet command-pxe-redfish.service; curl --silent --show-error --insecure --output /dev/null https://127.0.0.1/"] } })
}
