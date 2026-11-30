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
  vm_name        = "library/dhcp-arm64"
  vm_from        = "library/ubuntu-26.04-arm64:latest"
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

source "qemu" "dhcp" {
  iso_url              = var.vm_parent_url
  iso_checksum         = var.vm_parent_checksum
  disk_image           = true
  qemu_binary          = "qemu-system-aarch64"
  accelerator          = "kvm"
  machine_type          = "virt"
  cpu_model             = "host"
  efi_boot              = true
  efi_firmware_code     = "/usr/share/AAVMF/AAVMF_CODE.fd"
  efi_firmware_vars     = "/usr/share/AAVMF/AAVMF_VARS.fd"
  efi_drop_efivars      = true
  qemuargs              = [["-serial", "file:/tmp/vm-library-arm64-serial.log"]]
  headless             = true
  format               = "qcow2"
  use_backing_file     = true
  skip_compaction      = true
  disk_size            = "8192M"
  output_directory     = "output/dhcp"
  vm_name              = "dhcp-arm64.qcow2"
  memory               = 2048
  cpus                 = 1
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "30m"
  shutdown_command     = "sudo systemctl --force poweroff"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-library-dhcp-arm64\nlocal-hostname: dhcp\n"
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
  sources = ["source.qemu.dhcp"]

  provisioner "file" {
    source      = "install.sh"
    destination = "/tmp/vm-component-install"
  }

  provisioner "file" {
    source      = "first-boot.sh"
    destination = "/tmp/vm-component-configure"
  }

  provisioner "file" {
    source      = "netplan.yaml.tmpl"
    destination = "/tmp/vm-component-netplan"
  }

  provisioner "file" {
    source      = "runtime/first-boot.sh"
    destination = "/tmp/vm-library-first-boot"
  }

  provisioner "file" {
    source      = "runtime/vm-guest-environment.service"
    destination = "/tmp/vm-guest-environment.service"
  }

  provisioner "shell" {
    execute_command = "chmod +x '{{ .Path }}'; sudo env {{ .Vars }} '{{ .Path }}'"
    environment_vars = [
      "VM_LIBRARY_IMAGE=dhcp",
      "VM_LIBRARY_COMPONENT=network--dhcp",
    ]
    script = "runtime/install-component.sh"
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "aarch64"
  vm_cpus       = "1"
  vm_memory_mib = "1024"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "cloud-init", success_marker = "VM-GUEST-ENV/1 READY", failure_marker = "VM-GUEST-ENV/1 ERROR" } })
}
