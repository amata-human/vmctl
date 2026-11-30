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
  vm_name = "library/vmctl-dev-arm64"
  vm_from = "library/ubuntu-26.04-arm64:latest"
  vm_repository_input_paths = [
    "cmd",
    "internal",
    "pkg",
    "schema",
    "devicesdk.go",
    "go.mod",
    "go.sum",
  ]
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

source "qemu" "vmctl_dev" {
  qemu_binary          = "qemu-system-aarch64"
  iso_url              = var.vm_parent_url
  iso_checksum         = var.vm_parent_checksum
  disk_image           = true
  accelerator          = "kvm"
  machine_type          = "virt,virtualization=on"
  cpu_model            = "host,sve=off"
  efi_boot              = true
  efi_firmware_code     = "/usr/local/lib/vm/qemu/current/share/qemu/edk2-aarch64-code.fd"
  efi_firmware_vars     = "/usr/local/lib/vm/qemu/current/share/qemu/edk2-arm-vars.fd"
  efi_drop_efivars      = true
  qemuargs              = [["-serial", "file:/tmp/vm-library-arm64-serial.log"]]
  headless             = true
  format               = "qcow2"
  use_backing_file     = true
  skip_compaction      = true
  disk_discard         = "unmap"
  disk_detect_zeroes   = "unmap"
  disk_size            = "220G"
  output_directory     = "output/vmctl-dev"
  vm_name              = "vmctl-dev-arm64.qcow2"
  memory               = 8192
  cpus                 = 4
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "20m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-library-vmctl-dev-arm64\nlocal-hostname: vmctl-dev\n"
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
  sources = ["source.qemu.vmctl_dev"]

  provisioner "file" {
    source      = "source"
    destination = "/tmp/vmctl-source/"
  }

  provisioner "shell" {
    execute_command = "chmod +x '{{ .Path }}'; sudo -E '{{ .Path }}'"
    script          = "provision.sh"
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "aarch64"
  vm_cpus       = "8"
  vm_memory_mib = "16384"
  vm_cpu_model  = "host"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", timeout = "30s", user = "vm", command = ["sh", "-ceu", "test -f /var/lib/vmctl-dev/doctor-passed; systemctl is-active --quiet sshd-vsock.socket"] } })
}
