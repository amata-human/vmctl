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

source "qemu" "endpoint" {
  iso_url              = "https://cloud-images.ubuntu.com/releases/resolute/release/ubuntu-26.04-server-cloudimg-amd64.img"
  iso_checksum         = "file:https://cloud-images.ubuntu.com/releases/resolute/release/SHA256SUMS"
  disk_image           = true
  accelerator          = "kvm"
  headless             = true
  format               = "qcow2"
  disk_size            = "8G"
  output_directory     = "output/endpoint"
  vm_name              = "endpoint.qcow2"
  memory               = 1024
  cpus                 = 1
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "10m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-endpoint\nlocal-hostname: endpoint\n"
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
  sources = ["source.qemu.endpoint"]

  provisioner "file" {
    destination = "/tmp/vm-first-boot"
    content     = <<-SCRIPT
      #!/bin/sh
      set -eu
      trap 'printf "%s\\n" "VM-BEHAVIORAL-ENDPOINT/1 ERROR" >/dev/ttyS0' EXIT
      . /etc/vm/environment

      : "$${ENDPOINT_MAC:?ENDPOINT_MAC is required}"
      : "$${ENDPOINT_ADDRESS:?ENDPOINT_ADDRESS is required}"
      ENDPOINT_INTERFACE=$${ENDPOINT_INTERFACE:-dataplane0}
      ENDPOINT_MTU=$${ENDPOINT_MTU:-1500}

      case "$ENDPOINT_INTERFACE" in
        *[!A-Za-z0-9_.-]*|'') echo "invalid ENDPOINT_INTERFACE" >&2; exit 1 ;;
      esac
      case "$ENDPOINT_MTU" in
        *[!0-9]*|'') echo "invalid ENDPOINT_MTU" >&2; exit 1 ;;
      esac
      ipaddress=$(python3 - "$ENDPOINT_ADDRESS" <<'PY'
      import ipaddress
      import sys
      print(ipaddress.ip_interface(sys.argv[1]))
      PY
      )
      interface_for_mac() {
        wanted=$(printf '%s' "$1" | tr 'A-F' 'a-f')
        for address_file in /sys/class/net/*/address; do
          [ "$(cat "$address_file")" = "$wanted" ] || continue
          basename "$(dirname "$address_file")"
          return 0
        done
        return 1
      }
      current=$(interface_for_mac "$ENDPOINT_MAC") || {
        echo "interface with MAC $ENDPOINT_MAC was not found" >&2
        exit 1
      }
      if [ "$current" != "$ENDPOINT_INTERFACE" ]; then
        ip link set dev "$current" down
        ip link set dev "$current" name "$ENDPOINT_INTERFACE"
      fi
      ip address flush dev "$ENDPOINT_INTERFACE"
      ip link set dev "$ENDPOINT_INTERFACE" mtu "$ENDPOINT_MTU"
      ip address add "$ipaddress" dev "$ENDPOINT_INTERFACE"
      ip link set dev "$ENDPOINT_INTERFACE" up

      if [ -n "$${ENDPOINT_MANAGEMENT_MAC:-}" ] || [ -n "$${ENDPOINT_MANAGEMENT_ADDRESS:-}" ]; then
        : "$${ENDPOINT_MANAGEMENT_MAC:?ENDPOINT_MANAGEMENT_MAC is required}"
        : "$${ENDPOINT_MANAGEMENT_ADDRESS:?ENDPOINT_MANAGEMENT_ADDRESS is required}"
        management=$(interface_for_mac "$ENDPOINT_MANAGEMENT_MAC")
        management_address=$(python3 - "$ENDPOINT_MANAGEMENT_ADDRESS" <<'PY'
      import ipaddress
      import sys
      print(ipaddress.ip_interface(sys.argv[1]))
      PY
        )
        ip address flush dev "$management"
        ip address add "$management_address" dev "$management"
        ip link set dev "$management" up
        systemctl enable --now vm-endpoint-probe.service
      fi

      : > /run/vm-behavioral-endpoint-ready
      printf "%s\\n" "VM-BEHAVIORAL-ENDPOINT/1 READY" >/dev/ttyS0
      trap - EXIT
    SCRIPT
  }

  provisioner "file" {
    source      = "vm-endpoint-probe.py"
    destination = "/tmp/vm-endpoint-probe"
  }

  provisioner "file" {
    source      = "vm-endpoint-probe.service"
    destination = "/tmp/vm-endpoint-probe.service"
  }

  provisioner "file" {
    destination = "/tmp/vm-vsock-ssh.service"
    content     = <<-UNIT
      [Unit]
      Description=Bridge VM vsock to local SSH
      After=ssh.service
      Requires=ssh.service

      [Service]
      ExecStart=/usr/bin/socat VSOCK-LISTEN:22,reuseaddr,fork TCP:127.0.0.1:22
      Restart=always

      [Install]
      WantedBy=multi-user.target
    UNIT
  }

  provisioner "shell" {
    inline = [
      "sudo cloud-init status --wait",
      "sudo apt-get update",
      "sudo DEBIAN_FRONTEND=noninteractive apt-get install -y iputils-ping python3 socat",
      "echo 'network: {config: disabled}' | sudo tee /etc/cloud/cloud.cfg.d/99-disable-network-config.cfg >/dev/null",
      "sudo rm -f /etc/netplan/50-cloud-init.yaml",
      "sudo systemctl mask systemd-networkd-wait-online.service",
      "sudo install -d -m 0755 /usr/local/libexec",
      "sudo install -m 0755 /tmp/vm-first-boot /usr/local/libexec/vm-first-boot",
      "sudo install -m 0755 /tmp/vm-endpoint-probe /usr/local/libexec/vm-endpoint-probe",
      "sudo install -m 0644 /tmp/vm-endpoint-probe.service /etc/systemd/system/vm-endpoint-probe.service",
      "sudo install -m 0644 /tmp/vm-vsock-ssh.service /etc/systemd/system/vm-vsock-ssh.service",
      "sudo systemctl enable vm-vsock-ssh.service",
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
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", user = "vm", command = ["test", "-f", "/run/vm-behavioral-endpoint-ready"], attempts = 100, interval = "2s", timeout = "3s" } })
}
