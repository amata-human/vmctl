// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package projectconfig

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/machineview"
	"github.com/NVIDIA/vmctl/internal/registryhost"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"gopkg.in/yaml.v3"
)

const Filename = ".vm.cfg"

type Config struct {
	Path      string
	StateDir  string
	Output    *OutputConfig
	VMDConfig vmdconfig.VMDConfig
}

type OutputConfig struct {
	PSColumns []machineview.Column
}

type fileCompressionConfig struct {
	Level          *string `yaml:"level,omitempty"`
	Workers        *int    `yaml:"workers,omitempty"`
	ParallelBlocks *bool   `yaml:"parallel-blocks,omitempty"`
}

// YAML's ordinary integer decoder truncates floats; bandwidth must be integral.
type snapshotBandwidth int64

func (b *snapshotBandwidth) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode || node.Tag != "!!int" {
		return fmt.Errorf("snapshot.migration-bandwidth-mib must be an integer, received %q", node.Value)
	}
	var value int64
	if err := node.Decode(&value); err != nil {
		return err
	}
	*b = snapshotBandwidth(value)
	return nil
}

type fileSnapshotConfig struct {
	MigrationBandwidthMiB *snapshotBandwidth `yaml:"migration-bandwidth-mib,omitempty"`
	CaptureWorkers        *int               `yaml:"capture-workers,omitempty"`
}

type fileReconciliationConfig struct {
	Interval yaml.Node `yaml:"interval"`
}

type fileNativeQEMUConfig struct {
	PrebuiltURL    string `yaml:"prebuilt-url,omitempty"`
	PrebuiltSHA256 string `yaml:"prebuilt-sha256,omitempty"`

	SourceSHA256 string `yaml:"source-sha256,omitempty"`
	QMPSHA256    string `yaml:"qmp-wheel-sha256,omitempty"`
	SourceURL    string `yaml:"source-url,omitempty"`
	QMPWheelURL  string `yaml:"qmp-wheel-url,omitempty"`
}

type fileConfig struct {
	QEMURuntimePath    string `yaml:"qemu_runtime_path,omitempty"`
	QEMURuntimeBuildID string `yaml:"qemu_runtime_build_id,omitempty"`

	NativeQEMU      *fileNativeQEMUConfig     `yaml:"native-qemu,omitempty"`
	Snapshot        *fileSnapshotConfig       `yaml:"snapshot,omitempty"`
	Compression     *fileCompressionConfig    `yaml:"compression,omitempty"`
	StateDir        *string                   `yaml:"state-dir,omitempty"`
	LogLevel        *string                   `yaml:"log-level,omitempty"`
	DefaultRegistry *string                   `yaml:"default-registry,omitempty"`
	Output          *fileOutputConfig         `yaml:"output,omitempty"`
	Timeouts        map[string]string         `yaml:"timeouts,omitempty"`
	SSH             *fileSSHConfig            `yaml:"ssh,omitempty"`
	Reconciliation  *fileReconciliationConfig `yaml:"reconciliation,omitempty"`
}

type fileSSHConfig struct {
	StrictHostKeyChecking *bool `yaml:"strict-host-key-checking,omitempty"`
}

type fileOutputConfig struct {
	PS *filePSOutputConfig `yaml:"ps,omitempty"`
}

type filePSOutputConfig struct {
	Columns []string `yaml:"columns,omitempty"`
}

func Discover(startDir string) (Config, error) {
	if startDir == "" {
		var err error
		startDir, err = os.Getwd()
		if err != nil {
			return Config{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "working directory cannot be determined", Cause: err}
		}
	}
	dir, err := filepath.Abs(startDir)
	if err != nil {
		return Config{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "project configuration search path is invalid", Fields: []diagnostic.Field{{Label: "received path", Value: startDir}}, Cause: err}
	}
	for {
		path := filepath.Join(dir, Filename)
		_, err := os.Stat(path)
		switch {
		case err == nil:
			return Load(path)
		case !os.IsNotExist(err):
			return Config{}, fileAccessError("project configuration cannot be inspected", path, err)
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return Config{}, nil
		}
		dir = parent
	}
}

func Load(path string) (_ Config, returnErr error) {
	file, err := os.Open(path) // #nosec G304 -- reading the discovered or user-selected project configuration is the purpose of this loader
	if err != nil {
		return Config{}, fileAccessError("project configuration cannot be read", path, err)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			cleanup := fileAccessError("project configuration cannot be closed", path, closeErr)
			if returnErr == nil {
				returnErr = cleanup
			} else {
				returnErr = diagnostic.WithRelated(returnErr, cleanup)
			}
		}
	}()

	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	var raw fileConfig
	if err := decoder.Decode(&raw); err != nil {
		if err == io.EOF {
			return Config{}, invalidConfig(path, "configuration is empty", nil)
		}
		return Config{}, invalidConfig(path, normalizeYAMLProblem(err), err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return Config{}, invalidConfig(path, "multiple YAML documents are not supported", nil)
		}
		return Config{}, invalidConfig(path, normalizeYAMLProblem(err), err)
	}

	config := Config{Path: path, VMDConfig: vmdconfig.Default()}
	if raw.Reconciliation != nil && raw.Reconciliation.Interval.Kind != 0 {
		var value string
		if err := raw.Reconciliation.Interval.Decode(&value); err != nil {
			return Config{}, invalidConfig(path, normalizeYAMLProblem(err), err)
		}
		interval, err := time.ParseDuration(strings.TrimSpace(value))
		if err != nil || interval <= 0 {
			return Config{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "project reconciliation interval is invalid",
				Fields: []diagnostic.Field{
					{Label: "source", Value: path},
					{Label: "setting", Value: "reconciliation.interval"},
					{Label: "received interval", Value: fmt.Sprintf("%q", value)},
					{Label: "expected", Value: "a duration greater than zero, such as 30s or 2m"},
				},
				Cause: err,
			}
		}
		config.VMDConfig.ReconciliationInterval = interval
	}
	config.VMDConfig.QEMURuntimePath = raw.QEMURuntimePath
	config.VMDConfig.QEMURuntimeBuildID = raw.QEMURuntimeBuildID
	if raw.NativeQEMU != nil {
		config.VMDConfig.QEMUPrebuiltURL = raw.NativeQEMU.PrebuiltURL
		config.VMDConfig.QEMUPrebuiltSHA256 = raw.NativeQEMU.PrebuiltSHA256
		config.VMDConfig.NativeQEMUSourceSHA256 = raw.NativeQEMU.SourceSHA256
		config.VMDConfig.NativeQEMUQMPSHA256 = raw.NativeQEMU.QMPSHA256
		config.VMDConfig.NativeQEMUSourceURL = raw.NativeQEMU.SourceURL
		config.VMDConfig.NativeQEMUQMPWheelURL = raw.NativeQEMU.QMPWheelURL
	}
	if raw.Snapshot != nil && raw.Snapshot.MigrationBandwidthMiB != nil {
		config.VMDConfig.SnapshotMigrationBandwidthMiB = int64(*raw.Snapshot.MigrationBandwidthMiB)
	}
	if raw.Snapshot != nil && raw.Snapshot.CaptureWorkers != nil {
		config.VMDConfig.SnapshotCaptureWorkers = *raw.Snapshot.CaptureWorkers
	}
	if raw.Compression != nil {
		c := &config.VMDConfig.Compression
		if raw.Compression.Level != nil {
			c.Level = *raw.Compression.Level
		}
		if raw.Compression.Workers != nil {
			c.Workers = *raw.Compression.Workers
		}
		if raw.Compression.ParallelBlocks != nil {
			c.ParallelBlocks = *raw.Compression.ParallelBlocks
		}
		if err := c.Validate(); err != nil {
			return Config{}, invalidConfig(path, "compression settings are invalid", err)
		}
	}
	if raw.LogLevel != nil {
		level, err := logging.ParseLevel(*raw.LogLevel)
		if err != nil {
			return Config{}, invalidConfig(path, "log-level must be debug, info, warn, or error", err)
		}
		config.VMDConfig.LogLevel = level
	}
	if raw.StateDir != nil {
		if strings.TrimSpace(*raw.StateDir) == "" {
			return Config{}, invalidConfig(path, "state-dir must not be empty", nil)
		}
		config.StateDir = *raw.StateDir
		if !filepath.IsAbs(config.StateDir) {
			config.StateDir = filepath.Join(filepath.Dir(path), config.StateDir)
		}
		config.StateDir = filepath.Clean(config.StateDir)
	}
	if raw.DefaultRegistry != nil {
		if strings.TrimSpace(*raw.DefaultRegistry) == "" {
			return Config{}, invalidConfig(path, "default-registry must not be empty", nil)
		}
		if _, err := registryhost.Parse(*raw.DefaultRegistry); err != nil {
			return Config{}, invalidConfig(path, "default-registry must be an explicit registry host without a scheme or path", err)
		}
		config.VMDConfig.DefaultImageRegistry = *raw.DefaultRegistry
	}
	if raw.Output != nil && raw.Output.PS != nil && raw.Output.PS.Columns != nil {
		columns, err := machineview.Parse(raw.Output.PS.Columns)
		if err != nil {
			return Config{}, invalidConfig(path, "output.ps.columns "+err.Error(), err)
		}
		config.Output = &OutputConfig{PSColumns: columns}
	}
	if raw.SSH != nil && raw.SSH.StrictHostKeyChecking != nil {
		config.VMDConfig.StrictHostKeyChecking = *raw.SSH.StrictHostKeyChecking
	}
	keys := make([]string, 0, len(raw.Timeouts))
	for key := range raw.Timeouts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		received := strings.TrimSpace(raw.Timeouts[key])
		duration, parseErr := time.ParseDuration(received)
		if parseErr != nil || duration <= 0 {
			return Config{}, invalidConfig(path, "timeouts."+key+" must be a duration greater than zero", parseErr)
		}
		if !setTimeout(&config.VMDConfig, key, duration) {
			return Config{}, invalidConfig(path, "timeouts."+key+" is not supported", nil)
		}
	}
	if err := config.VMDConfig.Validate(); err != nil {
		return Config{}, invalidConfig(path, "timeout settings are inconsistent", err)
	}
	return config, nil
}

func setTimeout(config *vmdconfig.VMDConfig, name string, duration time.Duration) bool {
	switch name {
	case "request":
		config.RequestTimeout = duration
	case "action":
		config.ActionTimeout = duration
	case "reconciliation":
		config.ReconciliationTimeout = duration
	case "startup-reconciliation":
		config.StartupReconciliationTimeout = duration
	case "image-validation":
		config.ImageValidationTimeout = duration
	case "image-build":
		config.ImageBuildTimeout = duration
	case "image-pack":
		config.ImagePackTimeout = duration
	case "image-unpack":
		config.ImageUnpackTimeout = duration
	case "image-pull":
		config.ImagePullTimeout = duration
	case "image-push":
		config.ImagePushTimeout = duration
	case "disk-clone":
		config.DiskCloneTimeout = duration
	case "runtime-launch":
		config.RuntimeLaunchTimeout = duration
	case "graceful-shutdown":
		config.GracefulShutdownTimeout = duration
	case "forced-shutdown":
		config.ForcedShutdownTimeout = duration
	case "runtime-control":
		config.RuntimeControlTimeout = duration
	case "runtime-observation":
		config.RuntimeObservationTimeout = duration
	case "network-operation":
		config.NetworkOperationTimeout = duration
	case "network-namespace-stop":
		config.NetworkNamespaceStopTimeout = duration
	case "database-lock":
		config.DatabaseLockTimeout = duration
	case "publication":
		config.PublicationTimeout = duration
	case "power-request":
		config.PowerRequestTimeout = duration
	case "cleanup":
		config.CleanupTimeout = duration
	case "finalization":
		config.FinalizationTimeout = duration
	default:
		return false
	}
	return true
}

func fileAccessError(summary, path string, cause error) error {
	reason := "filesystem error"
	code := diagnostic.CodeUnavailable
	if os.IsPermission(cause) {
		reason, code = "permission denied", diagnostic.CodePermission
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "reason", Value: reason}}, Cause: cause}
}

func invalidConfig(path, problem string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "project configuration is invalid", Fields: []diagnostic.Field{{Label: "source", Value: path}, {Label: "problem", Value: problem}}, Cause: cause}
}

func normalizeYAMLProblem(err error) string {
	message := err.Error()
	if marker := strings.Index(message, "field "); marker >= 0 {
		field := strings.Fields(message[marker:])
		if len(field) >= 2 {
			return fmt.Sprintf("field %q is not supported", field[1])
		}
	}
	return "malformed YAML"
}
