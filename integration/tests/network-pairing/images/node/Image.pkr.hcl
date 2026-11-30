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
  vm_from = "library/ubuntu-26.04-amd64:latest"
}

variable "vm_parent_url" { type = string }
variable "vm_parent_checksum" { type = string }
variable "vm_parent_virtual_size_bytes" { type = string }

source "qemu" "node" {
  iso_url              = var.vm_parent_url
  iso_checksum         = var.vm_parent_checksum
  disk_image           = true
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
  ssh_timeout          = "10m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-integration-network-pairing\nlocal-hostname: network-node\n"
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

  provisioner "file" {
    destination = "/tmp/vm-first-boot"
    content     = <<-SCRIPT
      #!/bin/sh
      set -eu
      trap 'printf "%s\\n" "VM-NETWORK-PAIRING/1 ERROR" >/dev/ttyS0' EXIT
      . /etc/vm/environment

      : "$${ENDPOINT_MAC:?ENDPOINT_MAC is required}"
      : "$${ENDPOINT_ADDRESS:?ENDPOINT_ADDRESS is required}"
      ENDPOINT_MTU=$${ENDPOINT_MTU:-1300}

      wanted=$(printf '%s' "$ENDPOINT_MAC" | tr 'A-F' 'a-f')
      interface=''
      for address_file in /sys/class/net/*/address; do
        [ "$(cat "$address_file")" = "$wanted" ] || continue
        interface=$(basename "$(dirname "$address_file")")
        break
      done
      test -n "$interface"
      ip address flush dev "$interface"
      ip link set dev "$interface" mtu "$ENDPOINT_MTU"
      ip address add "$ENDPOINT_ADDRESS" dev "$interface"
      ip link set dev "$interface" up

      : > /run/vm-network-pairing-ready
      printf "%s\\n" "VM-NETWORK-PAIRING/1 READY" >/dev/ttyS0
      trap - EXIT
    SCRIPT
  }

  provisioner "shell" {
    inline = [
      "sudo cloud-init status --wait",
      "sudo apt-get update",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get install -y iputils-ping",
      "echo 'network: {config: disabled}' | sudo tee /etc/cloud/cloud.cfg.d/99-disable-network-config.cfg >/dev/null",
      "sudo rm -f /etc/netplan/50-cloud-init.yaml",
      "sudo systemctl mask systemd-networkd-wait-online.service",
      "sudo install -d -m 0755 /usr/local/libexec",
      "sudo install -m 0755 /tmp/vm-first-boot /usr/local/libexec/vm-first-boot",
      "sudo cloud-init clean --logs",
      "sudo rm -f /var/lib/dbus/machine-id",
      "sudo truncate -s 0 /etc/machine-id"
    ]
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "x86_64"
  vm_cpus       = "1"
  vm_memory_mib = "1024"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", user = "vm", command = ["test", "-f", "/run/vm-network-pairing-ready"], attempts = 100, interval = "2s", timeout = "3s" } })
}
