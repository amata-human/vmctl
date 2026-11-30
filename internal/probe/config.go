// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package probe

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"gopkg.in/yaml.v3"
)

const (
	defaultTimeout  = 3 * time.Second
	defaultInterval = time.Second
	defaultAttempts = 1
)

func DecodeRegistration(raw string) (*domain.ProbeRegistration, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var registration domain.ProbeRegistration
	if err := decoder.Decode(&registration); err != nil {
		return nil, fmt.Errorf("vm.probes: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, fmt.Errorf("vm.probes: trailing JSON value")
		}
		return nil, fmt.Errorf("vm.probes: %w", err)
	}
	if err := NormalizeRegistration(&registration); err != nil {
		return nil, err
	}
	return &registration, nil
}

func ReadOverride(path string) (*domain.ProbeOverride, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- reading the user-selected probe override file is the purpose of this loader
	if err != nil {
		return nil, fmt.Errorf("read probes file %q: %w", path, err)
	}
	return DecodeOverride(data)
}

func DecodeOverride(data []byte) (*domain.ProbeOverride, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("decode probes file: %w", err)
	}
	if len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("decode probes file: root must be a mapping")
	}
	root := document.Content[0]
	override := &domain.ProbeOverride{Version: domain.ProbeVersion}
	seen := map[string]bool{}
	for index := 0; index < len(root.Content); index += 2 {
		key, value := root.Content[index].Value, root.Content[index+1]
		if seen[key] {
			return nil, fmt.Errorf("decode probes file: duplicate field %q", key)
		}
		seen[key] = true
		switch key {
		case "version":
			if err := value.Decode(&override.Version); err != nil {
				return nil, fmt.Errorf("probes.version: %w", err)
			}
		case "readiness":
			spec, disabled, err := decodeSlot(value, "readiness")
			if err != nil {
				return nil, err
			}
			override.Readiness, override.ReadinessDisabled = spec, disabled
		case "health":
			spec, disabled, err := decodeSlot(value, "health")
			if err != nil {
				return nil, err
			}
			override.Health, override.HealthDisabled = spec, disabled
		default:
			return nil, fmt.Errorf("probes: unknown field %q", key)
		}
	}
	if override.Version != domain.ProbeVersion {
		return nil, fmt.Errorf("probes.version: unsupported version %d", override.Version)
	}
	if !seen["readiness"] && !seen["health"] {
		return nil, fmt.Errorf("probes file must set readiness or health")
	}
	if override.Readiness != nil {
		if err := NormalizeSpec(override.Readiness, "readiness"); err != nil {
			return nil, err
		}
	}
	if override.Health != nil {
		if err := NormalizeSpec(override.Health, "health"); err != nil {
			return nil, err
		}
	}
	return override, nil
}

func decodeSlot(node *yaml.Node, kind string) (*domain.ProbeSpec, bool, error) {
	if node.Kind == yaml.ScalarNode && node.Value == "disabled" {
		return nil, true, nil
	}
	data, err := yaml.Marshal(node)
	if err != nil {
		return nil, false, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var spec domain.ProbeSpec
	if err := decoder.Decode(&spec); err != nil {
		return nil, false, fmt.Errorf("probes.%s: %w", kind, err)
	}
	return &spec, false, nil
}

func Resolve(defaults *domain.ProbeRegistration, override *domain.ProbeOverride) *domain.ProbeRegistration {
	result := &domain.ProbeRegistration{Version: domain.ProbeVersion}
	if defaults != nil {
		result.Readiness = cloneSpec(defaults.Readiness)
		result.Health = cloneSpec(defaults.Health)
	}
	if override != nil {
		if override.ReadinessDisabled {
			result.Readiness = nil
		} else if override.Readiness != nil {
			result.Readiness = cloneSpec(override.Readiness)
		}
		if override.HealthDisabled {
			result.Health = nil
		} else if override.Health != nil {
			result.Health = cloneSpec(override.Health)
		}
	}
	if result.Readiness == nil && result.Health == nil {
		return nil
	}
	return result
}

func NormalizeRegistration(registration *domain.ProbeRegistration) error {
	if registration.Version != domain.ProbeVersion {
		return fmt.Errorf("vm.probes.version: unsupported version %d", registration.Version)
	}
	if registration.Readiness == nil && registration.Health == nil {
		return fmt.Errorf("vm.probes: readiness or health is required")
	}
	if registration.Readiness != nil {
		if err := NormalizeSpec(registration.Readiness, "readiness"); err != nil {
			return err
		}
	}
	if registration.Health != nil {
		if err := NormalizeSpec(registration.Health, "health"); err != nil {
			return err
		}
	}
	return nil
}

func NormalizeSpec(spec *domain.ProbeSpec, kind string) error {
	prefix := "probes." + kind
	if spec.Timeout == 0 {
		spec.Timeout = domain.ProbeDuration(defaultTimeout)
	}
	if spec.Interval == 0 {
		spec.Interval = domain.ProbeDuration(defaultInterval)
	}
	if spec.Attempts == 0 {
		spec.Attempts = defaultAttempts
	}
	if spec.Timeout.Duration() <= 0 || spec.Timeout.Duration() > 10*time.Minute {
		return fmt.Errorf("%s.timeout: must be between 0 and 10m", prefix)
	}
	if spec.Interval.Duration() <= 0 || spec.Interval.Duration() > 10*time.Minute {
		return fmt.Errorf("%s.interval: must be between 0 and 10m", prefix)
	}
	if spec.Attempts < 1 || spec.Attempts > 100 {
		return fmt.Errorf("%s.attempts: must be between 1 and 100", prefix)
	}
	if spec.Reboots < 0 || spec.Reboots > 100 {
		return fmt.Errorf("%s.reboots: must be between 0 and 100", prefix)
	}
	if len(spec.Command) > 128 {
		return fmt.Errorf("%s.command: too many arguments", prefix)
	}
	for _, argument := range spec.Command {
		if strings.IndexByte(argument, 0) >= 0 {
			return fmt.Errorf("%s.command: arguments may not contain NUL", prefix)
		}
	}
	switch spec.Provider {
	case "ssh":
		if kind != "readiness" && spec.Reboots != 0 {
			return fmt.Errorf("%s.reboots: SSH reboot transitions are readiness-only", prefix)
		}
		if err := reject(spec, prefix, "transport", spec.Transport != "", "port", spec.Port != 0, "path", spec.Path != "", "method", spec.Method != "", "success_statuses", len(spec.SuccessStatuses) != 0, "success_marker", spec.SuccessMarker != "", "failure_marker", spec.FailureMarker != ""); err != nil {
			return err
		}
	case "guest-agent":
		if spec.Reboots != 0 {
			return fmt.Errorf("%s.reboots: incompatible with provider", prefix)
		}
		if len(spec.Command) == 0 || spec.Command[0] == "" {
			return fmt.Errorf("%s.command: guest-agent requires an executable", prefix)
		}
		if err := reject(spec, prefix, "user", spec.User != "", "transport", spec.Transport != "", "port", spec.Port != 0, "path", spec.Path != "", "method", spec.Method != "", "success_statuses", len(spec.SuccessStatuses) != 0, "success_marker", spec.SuccessMarker != "", "failure_marker", spec.FailureMarker != ""); err != nil {
			return err
		}
	case "http":
		if spec.Reboots != 0 {
			return fmt.Errorf("%s.reboots: incompatible with provider", prefix)
		}
		if spec.Transport == "" {
			spec.Transport = "vsock"
		}
		if spec.Transport != "vsock" {
			return fmt.Errorf("%s.transport: only vsock is supported", prefix)
		}
		if spec.Port == 0 {
			return fmt.Errorf("%s.port: must be between 1 and 4294967295", prefix)
		}
		if spec.Path == "" {
			spec.Path = "/"
		}
		if !strings.HasPrefix(spec.Path, "/") {
			return fmt.Errorf("%s.path: must start with /", prefix)
		}
		if spec.Method == "" {
			spec.Method = http.MethodGet
		}
		if spec.Method != http.MethodGet && spec.Method != http.MethodHead {
			return fmt.Errorf("%s.method: only GET and HEAD are supported", prefix)
		}
		if len(spec.SuccessStatuses) == 0 {
			for status := 200; status <= 299; status++ {
				spec.SuccessStatuses = append(spec.SuccessStatuses, status)
			}
		}
		for _, status := range spec.SuccessStatuses {
			if status < 100 || status > 599 {
				return fmt.Errorf("%s.success_statuses: invalid status %d", prefix, status)
			}
		}
		if err := reject(spec, prefix, "user", spec.User != "", "command", len(spec.Command) != 0, "success_marker", spec.SuccessMarker != "", "failure_marker", spec.FailureMarker != ""); err != nil {
			return err
		}
	case "cloud-init":
		if spec.Reboots != 0 {
			return fmt.Errorf("%s.reboots: incompatible with provider", prefix)
		}
		if kind == "health" {
			return fmt.Errorf("%s.provider: cloud-init is readiness-only", prefix)
		}
		if spec.Transport == "" {
			spec.Transport = "serial"
		}
		if spec.Transport != "serial" {
			return fmt.Errorf("%s.transport: only serial is supported", prefix)
		}
		if spec.SuccessMarker == "" || spec.FailureMarker == "" {
			return fmt.Errorf("%s: success_marker and failure_marker are required", prefix)
		}
		if spec.SuccessMarker == spec.FailureMarker {
			return fmt.Errorf("%s: success_marker and failure_marker must differ", prefix)
		}
		if len(spec.SuccessMarker) > 256 || len(spec.FailureMarker) > 256 {
			return fmt.Errorf("%s: markers must be at most 256 bytes", prefix)
		}
		if err := reject(spec, prefix, "user", spec.User != "", "command", len(spec.Command) != 0, "port", spec.Port != 0, "path", spec.Path != "", "method", spec.Method != "", "success_statuses", len(spec.SuccessStatuses) != 0); err != nil {
			return err
		}
	default:
		return fmt.Errorf("%s.provider: unknown provider %q", prefix, spec.Provider)
	}
	return nil
}

func reject(_ *domain.ProbeSpec, prefix string, fields ...any) error {
	if len(fields)%2 != 0 {
		return fmt.Errorf("%s: internal incompatible-field definition is incomplete", prefix)
	}
	for index := 0; index+1 < len(fields); index += 2 {
		if fields[index+1].(bool) {
			return fmt.Errorf("%s.%s: incompatible with provider", prefix, fields[index].(string))
		}
	}
	return nil
}

func cloneSpec(spec *domain.ProbeSpec) *domain.ProbeSpec {
	if spec == nil {
		return nil
	}
	copy := *spec
	copy.Command = append([]string(nil), spec.Command...)
	copy.SuccessStatuses = append([]int(nil), spec.SuccessStatuses...)
	return &copy
}
