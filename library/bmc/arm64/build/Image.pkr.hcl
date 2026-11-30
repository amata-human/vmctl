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

locals {
  vm_name = "library/bmc-arm64"
  vm_from = "library/ubuntu-26.04-arm64:latest"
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

# Public build arguments: vm_* names are reserved by the vm CLI.
variable "bmc_accelerator" {
  type = string
  default = ""
  validation {
    condition = contains(["", "kvm", "tcg"], var.bmc_accelerator)
    error_message = "BMC accelerator must be empty, kvm, or tcg."
  }
}
variable "bmc_cpu_model" {
  type = string
  default = ""
}

source "qemu" "bmc" {
  iso_url              = var.vm_parent_url
  iso_checksum         = var.vm_parent_checksum
  disk_image           = true
  qemu_binary          = "qemu-system-aarch64"
  accelerator          = var.bmc_accelerator
  machine_type         = "virt"
  cpu_model            = var.bmc_cpu_model != "" ? var.bmc_cpu_model : "cortex-a72"
  efi_boot             = true
  efi_firmware_code    = "/usr/share/AAVMF/AAVMF_CODE.fd"
  efi_firmware_vars    = "/usr/share/AAVMF/AAVMF_VARS.fd"
  efi_drop_efivars     = true
  headless             = true
  format               = "qcow2"
  use_backing_file     = true
  skip_compaction      = true
  disk_size            = "80G"
  output_directory     = "output/bmc"
  vm_name              = "bmc.qcow2"
  memory               = 16384
  cpus                 = 4
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "30m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-library-bmc-arm64\nlocal-hostname: bmc\n"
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
    source      = "inputs"
    destination = "/tmp/bmc-source"
  }
  provisioner "shell" {
    execute_command = "chmod +x '{{ .Path }}'; sudo -E '{{ .Path }}'"
    script          = "inputs/provision.sh"
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "aarch64"
  vm_cpus       = "1"
  vm_memory_mib = "1024"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", attempts = 60, interval = "2s", timeout = "30s", user = "vm", command = ["sh", "-ceu", "systemctl is-active --quiet vm-bmc-mock.service; curl --fail --silent --show-error --insecure https://127.0.0.1/redfish/v1/"] } })
}
