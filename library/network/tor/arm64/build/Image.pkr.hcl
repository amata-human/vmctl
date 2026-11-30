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
  vm_name = "library/tor-arm64"
  vm_from = "library/ubuntu-26.04-arm64:latest"
  vm_input_paths = ["network/tor/install.sh", "network/tor/frr.conf", "network/tor/forwarding.conf", "network/tor/networkd.conf", "network/tor/configure-port.sh"]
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
source "qemu" "tor" {
  iso_url              = var.vm_parent_url
  iso_checksum         = var.vm_parent_checksum
  disk_image           = true
  qemu_binary          = "qemu-system-aarch64"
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
  output_directory     = "output/tor"
  vm_name              = "tor.qcow2"
  memory               = 2048
  cpus                 = 2
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "15m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-library-tor-arm64\nlocal-hostname: tor\n"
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
  sources = ["source.qemu.tor"]
  provisioner "file" {
    source      = "../../frr.conf"
    destination = "/tmp/vm-tor-frr.conf"
  }
  provisioner "file" {
    source      = "../../forwarding.conf"
    destination = "/tmp/vm-tor-forwarding.conf"
  }
  provisioner "file" {
    source      = "../../networkd.conf"
    destination = "/tmp/vm-tor-networkd.conf"
  }
  provisioner "file" {
    source      = "../../configure-port.sh"
    destination = "/tmp/vm-tor-configure-port"
  }
  provisioner "shell" {
    execute_command = "chmod +x '{{ .Path }}'; sudo -E '{{ .Path }}'"
    script          = "../../install.sh"
  }
}
locals {
  vm_format     = "qcow2"
  vm_arch       = "aarch64"
  vm_cpus       = "2"
  vm_memory_mib = "2048"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", timeout = "30s", user = "vm", command = ["sh", "-ec", "systemctl is-active --quiet frr; sudo -n vtysh -c 'show version' >/dev/null"] } })
}
