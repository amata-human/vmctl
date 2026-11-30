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

source "qemu" "pxe_server" {
  iso_url              = "https://cloud-images.ubuntu.com/releases/resolute/release/ubuntu-26.04-server-cloudimg-amd64.img"
  iso_checksum         = "file:https://cloud-images.ubuntu.com/releases/resolute/release/SHA256SUMS"
  disk_image           = true
  accelerator          = "kvm"
  headless             = true
  format               = "qcow2"
  disk_size            = "8G"
  output_directory     = "output/pxe-server"
  vm_name              = "pxe-server.qcow2"
  memory               = 2048
  cpus                 = 2
  ssh_username         = "vm"
  ssh_private_key_file = var.vm_ssh_private_key_file
  ssh_timeout          = "10m"
  shutdown_command     = "sudo shutdown -P now"
  cd_label             = "cidata"
  cd_content = {
    "meta-data" = "instance-id: vm-pxe-server\nlocal-hostname: pxe-server\n"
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
  sources = ["source.qemu.pxe_server"]

  provisioner "file" {
    destination = "/tmp/90-vm.yaml"
    content     = <<-NETPLAN
      network:
        version: 2
        ethernets:
          enp0s3:
            addresses: [10.77.0.2/24]
            routes:
              - to: default
                via: 10.77.0.1
            nameservers:
              addresses: [10.77.0.3]
    NETPLAN
  }

  provisioner "file" {
    destination = "/tmp/boot.ipxe"
    content     = <<-IPXE
      #!ipxe
      dhcp
      kernel http://10.77.0.2/vmlinuz initrd=initrd ip=dhcp url=http://10.77.0.2/ubuntu-26.04-live-server-amd64.iso autoinstall ds=nocloud-net;s=http://10.77.0.2/autoinstall/
      initrd http://10.77.0.2/initrd
      boot
    IPXE
  }

  provisioner "file" {
    destination = "/tmp/autoinstall-user-data"
    content     = <<-AUTOINSTALL
      #cloud-config
      autoinstall:
        version: 1
        locale: en_US.UTF-8
        keyboard:
          layout: us
        source:
          id: ubuntu-server-minimal
        apt:
          mirror-selection:
            primary:
              - uri: http://10.77.0.2/ubuntu
                arches: [amd64]
          fallback: offline-install
          geoip: false
        storage:
          layout:
            name: direct
        identity:
          hostname: workload
          username: vm
          password: "$6$vm-v0$5Iyvbze6YM6qgWvnh1f3h1Ej6dC49HOOQxV77zdIsbLMojYcdsGo/NkfSW3FB5NTvntGaRfHyFEsQmfpTtEMr."
        ssh:
          install-server: true
          allow-pw: false
          authorized-keys:
            - ${var.vm_ssh_authorized_key}
        user-data:
          disable_root: true
          ssh_pwauth: false
          write_files:
            - path: /etc/sudoers.d/90-vm
              owner: root:root
              permissions: '0440'
              content: |
                vm ALL=(ALL) NOPASSWD:ALL
          runcmd:
            - [passwd, -l, vm]
        shutdown: reboot
    AUTOINSTALL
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
      "sudo DEBIAN_FRONTEND=noninteractive apt-get install -y nginx tftpd-hpa socat",
      "sudo install -d -m 0755 /srv/http/autoinstall /srv/tftp /mnt/ubuntu-iso",
      "sudo install -m 0644 /tmp/90-vm.yaml /etc/netplan/90-vm.yaml",
      "echo 'network: {config: disabled}' | sudo tee /etc/cloud/cloud.cfg.d/99-disable-network-config.cfg >/dev/null",
      "sudo install -m 0644 /tmp/boot.ipxe /srv/tftp/boot.ipxe",
      "sudo install -m 0644 /tmp/autoinstall-user-data /srv/http/autoinstall/user-data",
      "sudo touch /srv/http/autoinstall/meta-data /srv/http/autoinstall/network-config /srv/http/autoinstall/vendor-data",
      "sudo wget -q https://releases.ubuntu.com/26.04/ubuntu-26.04-live-server-amd64.iso -O /srv/http/ubuntu-26.04-live-server-amd64.iso",
      "echo 'dec49008a71f6098d0bcfc822021f4d042d5f2db279e4d75bdd981304f1ca5d9  /srv/http/ubuntu-26.04-live-server-amd64.iso' | sudo sha256sum -c -",
      "sudo mount -o loop,ro /srv/http/ubuntu-26.04-live-server-amd64.iso /mnt/ubuntu-iso",
      "sudo cp /mnt/ubuntu-iso/casper/vmlinuz /mnt/ubuntu-iso/casper/initrd /srv/http/",
      "sudo umount /mnt/ubuntu-iso",
      "sudo cp /srv/http/vmlinuz /srv/http/initrd /srv/tftp/",
      "echo 'TFTP_USERNAME=\"tftp\"\nTFTP_DIRECTORY=\"/srv/tftp\"\nTFTP_ADDRESS=\":69\"\nTFTP_OPTIONS=\"--secure\"' | sudo tee /etc/default/tftpd-hpa >/dev/null",
      "echo 'server { listen 80 default_server; root /srv/http; location / { autoindex on; } }' | sudo tee /etc/nginx/sites-available/default >/dev/null",
      "sudo install -m 0644 /tmp/vm-vsock-ssh.service /etc/systemd/system/vm-vsock-ssh.service",
      "sudo systemctl enable nginx tftpd-hpa vm-vsock-ssh.service",
      "sudo cloud-init clean --logs"
    ]
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "x86_64"
  vm_cpus       = "2"
  vm_memory_mib = "2048"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "ssh", user = "vm" } })
}
