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

source "qemu" "dhcp_server" {
  iso_url              = "https://cloud-images.ubuntu.com/releases/resolute/release/ubuntu-26.04-server-cloudimg-amd64.img"
  iso_checksum         = "file:https://cloud-images.ubuntu.com/releases/resolute/release/SHA256SUMS"
  disk_image           = true
  accelerator          = "kvm"
  headless             = true
  format               = "qcow2"
  disk_size            = "4G"
  output_directory     = "output/dhcp-server"
  vm_name              = "dhcp-server.qcow2"
  memory               = 1024
  cpus                 = 1
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "10m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-dhcp-server\nlocal-hostname: dhcp-server\n"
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
  sources = ["source.qemu.dhcp_server"]

  provisioner "file" {
    destination = "/tmp/90-vm.yaml"
    content     = <<-NETPLAN
      network:
        version: 2
        ethernets:
          enp0s3:
            addresses: [10.77.0.3/24]
            routes:
              - to: default
                via: 10.77.0.1
            nameservers:
              addresses: [1.1.1.1, 8.8.8.8]
    NETPLAN
  }

  provisioner "file" {
    destination = "/tmp/vm-first-boot"
    content     = <<-SCRIPT
      #!/bin/sh
      set -eu
      trap 'printf "%s\\n" "VM-GUEST-ENV/1 ERROR" >/dev/ttyS0' EXIT
      . /etc/vm/environment
      if [ -z "$DHCP_CIDR" ]; then
        echo "DHCP_CIDR is required" >&2
        exit 1
      fi
      interface=$(ip -o link show | awk -F': ' '$2 != "lo" {sub(/@.*/, "", $2); print $2; exit}')
      if [ -z "$interface" ]; then
        echo "no DHCP interface found" >&2
        exit 1
      fi
      python3 - "$DHCP_CIDR" "$interface" > /etc/dnsmasq.d/vm.conf <<'PYTHON'
      import ipaddress
      import sys

      network = ipaddress.ip_network(sys.argv[1], strict=True)
      interface = sys.argv[2]
      if network.version != 4 or network.num_addresses < 16:
          raise SystemExit("DHCP_CIDR must be an IPv4 network with at least 16 addresses")
      address = lambda offset: str(network.network_address + offset)
      print(f"interface={interface}")
      print("bind-interfaces")
      print("dhcp-authoritative")
      print(f"dhcp-range={address(10)},{network.broadcast_address - 2},{network.netmask},12h")
      print(f"dhcp-option=option:router,{address(1)}")
      print(f"dhcp-option=option:dns-server,{address(3)}")
      print("server=1.1.1.1")
      print("server=8.8.8.8")
      print(f"dhcp-boot=boot.ipxe,pxe-server,{address(2)}")
      PYTHON
      dnsmasq --test
      systemctl restart dnsmasq
      printf "%s\\n" "VM-GUEST-ENV/1 READY" >/dev/ttyS0
      trap - EXIT
    SCRIPT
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
      "sudo DEBIAN_FRONTEND=noninteractive apt-get install -y dnsmasq python3 socat",
      "sudo install -m 0644 /tmp/90-vm.yaml /etc/netplan/90-vm.yaml",
      "echo 'network: {config: disabled}' | sudo tee /etc/cloud/cloud.cfg.d/99-disable-network-config.cfg >/dev/null",
      "sudo install -d -m 0755 /usr/local/libexec",
      "sudo install -m 0755 /tmp/vm-first-boot /usr/local/libexec/vm-first-boot",
      "sudo install -m 0644 /tmp/vm-vsock-ssh.service /etc/systemd/system/vm-vsock-ssh.service",
      "sudo systemctl enable dnsmasq vm-vsock-ssh.service",
      "sudo cloud-init clean --logs"
    ]
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "x86_64"
  vm_cpus       = "1"
  vm_memory_mib = "1024"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", user = "vm" } })
}
