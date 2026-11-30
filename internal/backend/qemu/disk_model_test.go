// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"testing"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func TestDiskModelReachesLaunchAndKeepsRootIdentity(t *testing.T) {
	request := startRequest(domain.Machine{ID: "dpu", Name: "dpu", Arch: "aarch64", DiskPath: "/managed/disk.qcow2", PrimaryDisk: domain.DiskAttachment{Controller: "nvme"}, Volumes: []domain.VolumeAttachment{{VolumeID: "data", Path: "/data.raw", Controller: "nvme"}}}, domain.NetworkAttachment{}, backend.StartOptions{RestoreExecution: "/execution.bin", LeavePaused: true})
	if request.RestoreExecution != "/execution.bin" || !request.LeavePaused {
		t.Fatal("checkpoint restore options lost")
	}
	if len(request.Volumes) != 1 || request.Volumes[0].Controller != "nvme" {
		t.Fatalf("named attachment controller lost: %+v", request.Volumes)
	}
	if request.Disk.Controller != "nvme" || request.DiskPath != "/managed/disk.qcow2" || request.ID != "dpu" {
		t.Fatalf("NVMe launch request lost managed root identity: %#v", request)
	}
}
