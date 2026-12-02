// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"encoding/json"
	"strconv"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

const (
	configurationSnapshotVersion = 6
)

type configurationSnapshot struct {
	Version int                 `json:"version"`
	Value   vmdconfig.VMDConfig `json:"value"`
}

func newConfigurationSnapshot(config vmdconfig.VMDConfig) (configurationSnapshot, error) {
	if config == (vmdconfig.VMDConfig{}) {
		config = vmdconfig.Default()
	}
	if err := config.Validate(); err != nil {
		return configurationSnapshot{}, err
	}
	return configurationSnapshot{Version: configurationSnapshotVersion, Value: config}, nil
}

func (s configurationSnapshot) validate() error {
	if s.Version != configurationSnapshotVersion {
		return &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "vm daemon configuration version does not match",
			Fields: []diagnostic.Field{
				{Label: "received version", Value: strconv.Itoa(s.Version)},
				{Label: "expected version", Value: strconv.Itoa(configurationSnapshotVersion)},
			},
			Hint: "restart vm-daemon.service so it uses the same vm executable",
		}
	}
	return s.Value.Validate()
}

func encodeConfigurationSnapshot(snapshot configurationSnapshot) (string, error) {
	if err := snapshot.validate(); err != nil {
		return "", err
	}
	payload, err := json.Marshal(snapshot)
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "vm daemon configuration snapshot cannot be encoded", Cause: err}
	}
	return string(payload), nil
}
