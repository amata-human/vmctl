// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/NVIDIA/vmctl/internal/domain"
	"gopkg.in/yaml.v3"
)

// checkpointPowerBindings reads only the captured relationships. Restoring a
// checkpoint must not require the original image/device build directories.
func checkpointPowerBindings(ctx context.Context, directory string, b Bundle) (_ []domain.PowerBinding, resultErr error) {
	if b.StackYAML == nil {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if b.StackYAML.Path != "stack.yaml" {
		return nil, failure("checkpoint stack YAML path is invalid", nil)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	data, err := root.ReadFile("stack.yaml")
	if err != nil {
		return nil, err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	if int64(len(data)) != b.StackYAML.Size || digest != b.StackYAML.SHA256 || b.Stack.SourceDigest != "sha256:"+digest {
		return nil, failure("checkpoint stack YAML integrity check failed", nil)
	}
	var config struct {
		VMs map[string]struct {
			PowerTarget string `yaml:"power_target"`
		} `yaml:"vms"`
	}
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, failure("checkpoint power relationships cannot be decoded", err)
	}
	var bindings []domain.PowerBinding
	targets := map[string]bool{}
	for name, vm := range config.VMs {
		if vm.PowerTarget == "" {
			continue
		}
		bmc, ok := b.Machines[name]
		target, targetOK := b.Machines[vm.PowerTarget]
		if !ok || !targetOK || bmc.Spec.ID == target.Spec.ID || targets[target.Spec.ID] {
			return nil, failure("checkpoint power relationship is invalid", fmt.Errorf("BMC %s, target %s", name, vm.PowerTarget))
		}
		targets[target.Spec.ID] = true
		bindings = append(bindings, domain.PowerBinding{BMCMachineID: bmc.Spec.ID, TargetMachineID: target.Spec.ID})
	}
	sort.Slice(bindings, func(i, j int) bool { return bindings[i].BMCMachineID < bindings[j].BMCMachineID })
	return bindings, nil
}
