// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import (
	"encoding/json"
	"fmt"
	"time"
)

const ProbeVersion = 1

type ProbeDuration time.Duration

func (d ProbeDuration) Duration() time.Duration { return time.Duration(d) }

func (d ProbeDuration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

func (d ProbeDuration) MarshalJSON() ([]byte, error) {
	return json.Marshal(time.Duration(d).String())
}

func (d *ProbeDuration) UnmarshalJSON(data []byte) error {
	var value string
	if err := json.Unmarshal(data, &value); err != nil {
		return fmt.Errorf("must be a duration string: %w", err)
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return err
	}
	*d = ProbeDuration(parsed)
	return nil
}

func (d *ProbeDuration) UnmarshalText(data []byte) error {
	parsed, err := time.ParseDuration(string(data))
	if err != nil {
		return err
	}
	*d = ProbeDuration(parsed)
	return nil
}

type ProbeRegistration struct {
	Version   int        `json:"version" yaml:"version"`
	Readiness *ProbeSpec `json:"readiness,omitempty" yaml:"readiness,omitempty"`
	Health    *ProbeSpec `json:"health,omitempty" yaml:"health,omitempty"`
}

type ProbeOverride struct {
	Version           int        `json:"version" yaml:"version"`
	Readiness         *ProbeSpec `json:"readiness,omitempty" yaml:"readiness,omitempty"`
	ReadinessDisabled bool       `json:"readiness_disabled,omitempty" yaml:"readiness_disabled,omitempty"`
	Health            *ProbeSpec `json:"health,omitempty" yaml:"health,omitempty"`
	HealthDisabled    bool       `json:"health_disabled,omitempty" yaml:"health_disabled,omitempty"`
}

type ProbeSpec struct {
	Provider        string        `json:"provider" yaml:"provider"`
	Timeout         ProbeDuration `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	Interval        ProbeDuration `json:"interval,omitempty" yaml:"interval,omitempty"`
	Attempts        int           `json:"attempts,omitempty" yaml:"attempts,omitempty"`
	Reboots         int           `json:"reboots,omitempty" yaml:"reboots,omitempty"`
	User            string        `json:"user,omitempty" yaml:"user,omitempty"`
	Command         []string      `json:"command,omitempty" yaml:"command,omitempty"`
	Transport       string        `json:"transport,omitempty" yaml:"transport,omitempty"`
	Port            uint32        `json:"port,omitempty" yaml:"port,omitempty"`
	Path            string        `json:"path,omitempty" yaml:"path,omitempty"`
	Method          string        `json:"method,omitempty" yaml:"method,omitempty"`
	SuccessStatuses []int         `json:"success_statuses,omitempty" yaml:"success_statuses,omitempty"`
	SuccessMarker   string        `json:"success_marker,omitempty" yaml:"success_marker,omitempty"`
	FailureMarker   string        `json:"failure_marker,omitempty" yaml:"failure_marker,omitempty"`
}

type ProbeStatus string

const (
	ProbeHealthy     ProbeStatus = "healthy"
	ProbeUnhealthy   ProbeStatus = "unhealthy"
	ProbeUnavailable ProbeStatus = "unavailable"
	ProbeUnknown     ProbeStatus = "unknown"
)

type ProbeObservation struct {
	Kind       string      `json:"kind"`
	Status     ProbeStatus `json:"status"`
	ObservedAt time.Time   `json:"observed_at"`
	BootID     string      `json:"boot_id,omitempty"`
	ExitCode   *int        `json:"exit_code,omitempty"`
	Detail     string      `json:"detail,omitempty"`
}
