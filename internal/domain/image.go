// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"time"

	"github.com/NVIDIA/vmctl/internal/buildinput"
)

// ImageRecipe contains dependency and runtime metadata declared by an image
// build recipe.
type ImageRecipe struct {
	Parent          string
	Format          string
	Arch            string
	CPUModel        string
	CPUs            int
	MemoryMiB       int
	BootOnceNetwork bool
	SSHUser         string
	Probes          *ProbeRegistration
}

type Image struct {
	ID               string               `json:"id"`
	Tag              string               `json:"tag"`
	Hash             string               `json:"hash"`
	Version          int64                `json:"version"`
	Current          bool                 `json:"current"`
	DiskPath         string               `json:"disk_path"`
	Format           string               `json:"format"`
	Arch             string               `json:"arch"`
	CPUModel         string               `json:"cpu_model,omitempty"`
	CPUs             int                  `json:"cpus"`
	MemoryMiB        int                  `json:"memory_mib"`
	BootOnceNetwork  bool                 `json:"boot_once_network,omitempty"`
	SSHUser          string               `json:"ssh_user,omitempty"`
	Probes           *ProbeRegistration   `json:"probes,omitempty"`
	SizeBytes        int64                `json:"size_bytes,omitempty"`
	ContentDigest    string               `json:"content_digest,omitempty"`
	ParentHash       string               `json:"parent_hash,omitempty"`
	VirtualSizeBytes int64                `json:"virtual_size_bytes,omitempty"`
	Managed          bool                 `json:"managed"`
	IdentityVersion  int                  `json:"identity_version,omitempty"`
	BuildInput       *buildinput.Metadata `json:"build_input,omitempty"`
	CreatedAt        time.Time            `json:"created_at"`
}
