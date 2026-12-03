// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package registrychunk plans bounded OCI transport blobs.
package registrychunk

import "fmt"

const (
	PayloadSize  int64 = 4 << 30
	MaximumSize  int64 = 16 << 40
	MaximumBlobs       = 4096
)

// Plan returns ordered sizes, including one empty blob for an empty payload.
func Plan(diskSize, payloadSize int64, maximumBlobs int) ([]int64, error) {
	if diskSize < 0 || diskSize > MaximumSize {
		return nil, fmt.Errorf("image layer disk size is outside the supported range")
	}
	if payloadSize <= 0 || payloadSize > PayloadSize || maximumBlobs <= 0 || maximumBlobs > MaximumBlobs {
		return nil, fmt.Errorf("registry chunk policy is outside the supported range")
	}
	if diskSize <= payloadSize {
		return []int64{diskSize}, nil
	}
	count := diskSize / payloadSize
	remainder := diskSize % payloadSize
	if remainder != 0 {
		count++
	}
	if count > int64(maximumBlobs) {
		return nil, fmt.Errorf("registry image requires too many physical blobs")
	}
	sizes := make([]int64, int(count))
	for index := range sizes {
		sizes[index] = payloadSize
	}
	if remainder != 0 {
		sizes[len(sizes)-1] = remainder
	}
	return sizes, nil
}
