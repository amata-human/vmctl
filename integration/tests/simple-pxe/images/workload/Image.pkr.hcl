# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

packer {
  required_version = ">= 1.14.0"
}

variable "vm_ssh_authorized_key" {
  type      = string
  sensitive = true
}

variable "vm_ssh_private_key_file" {
  type      = string
  sensitive = true
}

source "file" "workload" {
  content = "vm integration workload disk seed\n"
  target  = "output/workload/seed"
}

build {
  sources = ["source.file.workload"]

  post-processors {
    post-processor "shell-local" {
      inline = [
        "mkdir -p output/workload",
        "rm -f output/workload/workload.qcow2",
        "qemu-img create -f qcow2 output/workload/workload.qcow2 20G"
      ]
    }
    post-processor "artifice" {
      files = ["output/workload/workload.qcow2"]
    }
  }
}

locals {
  vm_format     = "qcow2"
  vm_arch       = "x86_64"
  vm_cpus       = "2"
  vm_memory_mib = "12288"
  vm_boot_once  = "network"
  vm_ssh_user   = "vm"
  vm_probes     = jsonencode({ version = 1, readiness = { provider = "cloud-init", success_marker = "VM-GUEST-ENV/1 READY", failure_marker = "VM-GUEST-ENV/1 ERROR" } })
}
