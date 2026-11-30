// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestStartRequestCarriesTPMPaths(t *testing.T) {
	machine := domain.Machine{ID: "id", Name: "host", Arch: "aarch64", DiskPath: "/state/machines/id/disk.qcow2", TPM: true}
	options := backend.StartOptions{TPM: &backend.TPMOptions{StateDirectory: "/state/machines/id/tpm", CertificateAuthorityDirectory: "/state/tpm-ca"}}
	request := startRequest(machine, domain.NetworkAttachment{}, options)
	if request.TPMStateDir != "/state/machines/id/tpm" || request.TPMCADir != "/state/tpm-ca" {
		t.Fatalf("TPMStateDir = %q, TPMCADir = %q", request.TPMStateDir, request.TPMCADir)
	}
	if got := startRequest(machine, domain.NetworkAttachment{}, backend.StartOptions{}); got.TPMStateDir != "" || got.TPMCADir != "" {
		t.Fatalf("TPM without start options: %+v", got)
	}
}
