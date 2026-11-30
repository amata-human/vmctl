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

source "qemu" "web" {
  iso_url          = "https://cloud-images.ubuntu.com/releases/resolute/release/ubuntu-26.04-server-cloudimg-amd64.img"
  iso_checksum     = "file:https://cloud-images.ubuntu.com/releases/resolute/release/SHA256SUMS"
  disk_image       = true
  accelerator      = "kvm"
  headless         = true
  format           = "qcow2"
  disk_size        = "8G"
  output_directory = "output/web"
  vm_name          = "web.qcow2"
  memory           = 1024
  cpus             = 1

  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "15m"
  shutdown_command     = "sudo shutdown -P now"

  cd_label = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-port-publish-image\nlocal-hostname: publish-nginx\n"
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
      packages:
        - nginx
        - socat
      write_files:
        - path: /tmp/vm-index.html
          permissions: "0644"
          content: |
            vm port publishing reached nginx
        - path: /etc/systemd/system/vm-vsock-ssh.service
          permissions: "0644"
          content: |
            [Unit]
            Description=Bridge VM vsock to local SSH
            After=ssh.service
            Requires=ssh.service

            [Service]
            ExecStart=/usr/bin/socat VSOCK-LISTEN:22,reuseaddr,fork TCP:127.0.0.1:22
            Restart=always

            [Install]
            WantedBy=multi-user.target
      runcmd:
        - [install, -m, "0644", /tmp/vm-index.html, /var/www/html/index.html]
        - [systemctl, enable, --now, nginx.service]
        - [systemctl, enable, vm-vsock-ssh.service]
    CLOUD
  }
}

build {
  sources = ["source.qemu.web"]

  provisioner "shell" {
    inline = [
      "sudo cloud-init status --wait",
      "sudo test \"$(cat /var/www/html/index.html)\" = 'vm port publishing reached nginx'",
      "sudo systemctl is-active nginx.service",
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
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", user = "vm", attempts = 60, interval = "2s", timeout = "3s" } })
}
