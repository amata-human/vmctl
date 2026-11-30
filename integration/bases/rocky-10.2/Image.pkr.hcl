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

variable "vm_parent_url" {
  type = string
}

variable "vm_parent_checksum" {
  type = string
}

variable "vm_parent_virtual_size_bytes" {
  type = string
}

source "qemu" "integration_host" {
  iso_url              = var.vm_parent_url
  iso_checksum         = var.vm_parent_checksum
  disk_image           = true
  headless             = true
  format               = "qcow2"
  use_backing_file     = true
  skip_compaction      = true
  disk_size            = "40G"
  output_directory     = "output/integration-host"
  vm_name              = "rocky-10.2.qcow2"
  memory               = 4096
  cpus                 = 4
  cpu_model            = "max"
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "15m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-integration-rocky-10.2\nlocal-hostname: vm-integration-rocky-10.2\n"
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
  sources = ["source.qemu.integration_host"]

  provisioner "file" {
    source      = "first-boot.sh"
    destination = "/tmp/vm-integration-first-boot"
  }

  provisioner "file" {
    source      = "install-passt.sh"
    destination = "/tmp/vm-install-passt"
  }

  # systemd-ssh-generator supplies Rocky 10.2's native AF_VSOCK port 22
  # listener. A second socat listener would contend with that socket.

  provisioner "shell" {
    execute_command = "chmod +x '{{ .Path }}'; sudo -E '{{ .Path }}'"
    script          = "provision.sh"
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "x86_64"
  vm_cpus       = "4"
  vm_memory_mib = "8192"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", user = "vm", command = ["test", "-f", "/run/vm-integration-ready"], attempts = 100, interval = "3s", timeout = "3s" } })
}
