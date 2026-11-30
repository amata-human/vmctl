// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"fmt"
	"math"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

const (
	maximumMediaBytesPerBMC     int64 = 8 << 30
	maximumMediaBytesPerState   int64 = 32 << 30
	maximumMediaObjectsPerBMC         = 8
	maximumMediaObjectsPerState       = 64
)

// Creating records reserve capacity before any upload bytes are consumed.
// Ready and deleting records keep that reservation until filesystem cleanup
// and record removal finish. Call only inside the volume insertion transaction.
func validateMediaQuota(directory string, requested domain.Volume, volumes []domain.Volume) error {
	if requested.Type != domain.VolumeTypeMedia {
		return nil
	}
	if requested.SizeBytes <= 0 {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "virtual media size must be positive", Fields: []diagnostic.Field{{Label: "requested bytes", Value: fmt.Sprint(requested.SizeBytes)}}}
	}
	var ownerBytes, stateBytes int64
	var ownerCount, stateCount int
	ownerScope, ownerLabel, ownerID := "BMC", "BMC machine", requested.OwnerBMCMachineID
	ownerByteLimit, ownerObjectLimit := maximumMediaBytesPerBMC, int64(maximumMediaObjectsPerBMC)
	if requested.OwnerDevice != nil {
		ownerScope, ownerLabel, ownerID = "device uploads", "device", requested.OwnerDevice.DeviceID
		ownerByteLimit, ownerObjectLimit = maximumMediaBytesPerState, 32
	}
	for _, v := range volumes {
		if v.Type != domain.VolumeTypeMedia {
			continue
		}
		if v.SizeBytes <= 0 {
			return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "saved virtual media size is invalid", Fields: []diagnostic.Field{{Label: "volume", Value: v.ID}, {Label: "saved bytes", Value: fmt.Sprint(v.SizeBytes)}}}
		}
		stateBytes = addMediaBytes(stateBytes, v.SizeBytes)
		stateCount++
		if v.OwnerBMCMachineID == requested.OwnerBMCMachineID {
			ownerBytes = addMediaBytes(ownerBytes, v.SizeBytes)
			ownerCount++
		}
	}
	for _, quota := range []struct {
		scope, unit            string
		used, requested, limit int64
	}{
		{ownerScope, "bytes", ownerBytes, requested.SizeBytes, ownerByteLimit},
		{ownerScope, "objects", int64(ownerCount), 1, ownerObjectLimit},
		{"state directory", "bytes", stateBytes, requested.SizeBytes, maximumMediaBytesPerState},
		{"state directory", "objects", int64(stateCount), 1, maximumMediaObjectsPerState},
	} {
		if quota.used > quota.limit || quota.requested > quota.limit-quota.used {
			return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "virtual media quota would be exceeded", Fields: []diagnostic.Field{
				{Label: "quota scope", Value: quota.scope}, {Label: "state directory", Value: directory}, {Label: ownerLabel, Value: ownerID},
				{Label: "reserved " + quota.unit, Value: fmt.Sprint(quota.used)}, {Label: "requested " + quota.unit, Value: fmt.Sprint(quota.requested)}, {Label: "maximum " + quota.unit, Value: fmt.Sprint(quota.limit)},
			}, Hint: "delete unused virtual media and retry the upload"}
		}
	}
	return nil
}

func addMediaBytes(total, size int64) int64 {
	if size > math.MaxInt64-total {
		return math.MaxInt64
	}
	return total + size
}
