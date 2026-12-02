// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/google/go-containerregistry/pkg/name"
)

type PushStack func(context.Context, StackPushRequest) (StackImageTransferResponse, error)
type PullStack func(context.Context, StackPullRequest) (StackImageTransferResponse, error)

type StackPushRequest struct {
	Config  vmstack.Config
	Targets []string
	Replace bool
}

type StackPullRequest struct {
	Config  vmstack.Config
	Targets []string
	Replace bool
}

type StackImageTransfer struct {
	Reference string
	Image     domain.Image
	Metadata  ociregistry.Metadata
}

type StackImageSkip struct {
	Machine string
	Image   string
	Reason  string
}

// StackPackageTransfer identifies a cached device or firmware package.
type StackPackageTransfer struct {
	Kind         string
	Reference    string
	Digest       string
	Architecture string
}

// StackImageTransferResponse retains completed work if a later transfer fails.
// Multiple asset transfers are not a registry transaction.
type StackImageTransferResponse struct {
	Packages    []StackPackageTransfer
	Transferred []StackImageTransfer
	Skipped     []StackImageSkip
}

type stackImageSelection struct {
	tag       string
	reference name.Reference
	machines  []string
	buildable bool
	image     domain.Image
}

func stackPullPolicy(config vmstack.Config, policy string) (string, error) {
	switch policy {
	case "":
		if config.Version == vmstack.FormatVersionV7 {
			return "missing", nil
		}
		return "never", nil
	case "never":
		return policy, nil
	case "missing":
		if config.Version == vmstack.FormatVersionV7 {
			return policy, nil
		}
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "automatic stack image pulls require stack format 0.7",
			Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "stack format", Value: config.Version}, {Label: "pull policy", Value: policy}},
			Hint:   "use '--pull never' with this stack format or explicitly migrate the stack to version \"0.7\""}
	default:
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack image pull policy is invalid",
			Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "received policy", Value: policy}, {Label: "accepted policies", Value: "missing, never"}}}
	}
}

func publishedStackConfig(config vmstack.Config, operation string) error {
	if err := config.RequireRuntimeSupport(operation); err != nil {
		return err
	}
	if config.Version != vmstack.FormatVersionV7 {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack image publishing requires stack format 0.7",
			Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "stack format", Value: config.Version}, {Label: "command", Value: "vm stack " + operation}},
			Hint:   "explicitly migrate the stack to version \"0.7\" to use stack image publishing"}
	}
	return config.Validate()
}

func selectedStackMachines(config vmstack.Config, targets []string) ([]string, error) {
	if len(targets) == 0 {
		return vmstack.SortedKeys(config.VMs), nil
	}
	selected := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		if _, exists := config.VMs[target]; !exists {
			return nil, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "stack image target not found",
				Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "requested VM", Value: target}},
				Hint:   "select VM keys declared under 'vms' in the stack"}
		}
		selected[target] = struct{}{}
	}
	return vmstack.SortedKeys(selected), nil
}

func stackImageSelections(config vmstack.Config, machines []string, push bool) ([]stackImageSelection, []StackImageSkip, error) {
	groups := make(map[string]*stackImageSelection)
	var skipped []StackImageSkip
	for _, machine := range machines {
		vm := config.VMs[machine]
		if push && vm.ImageBuild == nil {
			skipped = append(skipped, StackImageSkip{Machine: machine, Image: vm.Image, Reason: "image has no declared build"})
			continue
		}
		var reference name.Reference
		var registry bool
		if vm.HasExplicitImageReference() {
			var err error
			reference, registry, err = vmstack.RegistryImageReference(vm.Image, push)
			if err != nil {
				return nil, nil, stackImageFailure(config, vm.Image, []string{machine}, "reference is invalid", err, "")
			}
		}
		if !registry {
			if push {
				return nil, nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack build output has no registry destination",
					Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "machine", Value: machine}, {Label: "image", Value: vm.Image}},
					Hint:   "set the build's image.tag to an explicit registry-qualified tag before publishing"}
			}
			skipped = append(skipped, StackImageSkip{Machine: machine, Image: vm.Image, Reason: "image is local-only"})
			continue
		}
		tag := reference.Name()
		group := groups[tag]
		if group == nil {
			group = &stackImageSelection{tag: tag, reference: reference}
			groups[tag] = group
		}
		group.machines = append(group.machines, machine)
		group.buildable = group.buildable || vm.ImageBuild != nil
	}
	result := make([]stackImageSelection, 0, len(groups))
	for _, tag := range vmstack.SortedKeys(groups) {
		result = append(result, *groups[tag])
	}
	return result, skipped, nil
}

func (s stackApplication) push(ctx context.Context, request StackPushRequest) (StackImageTransferResponse, error) {
	response := StackImageTransferResponse{}
	if err := publishedStackConfig(request.Config, "push"); err != nil {
		return response, err
	}
	machines, err := selectedStackMachines(request.Config, request.Targets)
	if err != nil {
		return response, err
	}
	selected, skipped, err := stackImageSelections(request.Config, machines, true)
	if err != nil {
		return response, err
	}
	response.Skipped = skipped
	if len(selected) != 0 && (s.config.ResolveImage == nil || s.config.PushImage == nil) {
		return response, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack image push capability is unavailable",
			Fields: []diagnostic.Field{{Label: "stack", Value: request.Config.Name}}}
	}
	// Resolve every mutable local tag before the first upload. Each subsequent
	// export uses the immutable image hash, even if a tag advances meanwhile.
	for index := range selected {
		selection := &selected[index]
		selection.image, err = s.config.ResolveImage(ctx, selection.tag)
		if err != nil {
			hint := ""
			if diagnostic.IsPrimary(err, identifier.ErrNotFound) {
				hint = "run 'vm stack build' before publishing the declared images"
			}
			return response, stackImageFailure(request.Config, selection.tag, selection.machines, "could not be resolved for publishing", err, hint)
		}
		if selection.image.Hash == "" {
			return response, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "stack image has no immutable identity",
				Fields: []diagnostic.Field{{Label: "stack", Value: request.Config.Name}, {Label: "image", Value: selection.tag}},
				Hint:   "restore or rebuild this image before publishing"}
		}
	}
	for _, selection := range selected {
		result, err := s.config.PushImage(ctx, PushImageRequest{Target: selection.image.Hash, Reference: selection.reference, Replace: request.Replace})
		// A completed upload can still return a cleanup or progress-delivery
		// error. Its confirmed manifest remains published and must be reported.
		if err == nil || result.Metadata.ManifestDigest != "" {
			response.Transferred = append(response.Transferred, StackImageTransfer{Reference: selection.tag, Image: selection.image, Metadata: result.Metadata})
		}
		if err != nil {
			return response, stackImageFailure(request.Config, selection.tag, selection.machines, "could not be pushed", err, "")
		}
	}
	return response, nil
}

func (s stackApplication) pull(ctx context.Context, request StackPullRequest) (StackImageTransferResponse, error) {
	response := StackImageTransferResponse{}
	if err := publishedStackConfig(request.Config, "pull"); err != nil {
		return response, err
	}
	machines, err := selectedStackMachines(request.Config, request.Targets)
	if err != nil {
		return response, err
	}
	selected, skipped, err := stackImageSelections(request.Config, machines, false)
	if err != nil {
		return response, err
	}
	response.Skipped = skipped
	packages, err := s.stackPackageSelections(request.Config, machines, len(request.Targets) == 0)
	if err != nil {
		return response, err
	}
	if len(selected) != 0 && s.config.PullImage == nil {
		return response, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack image pull capability is unavailable",
			Fields: []diagnostic.Field{{Label: "stack", Value: request.Config.Name}}}
	}
	for _, selection := range selected {
		result, err := s.config.PullImage(ctx, PullImageRequest{Reference: selection.reference, Tag: selection.tag, Replace: request.Replace})
		// Import commits before cleanup and stack architecture validation. Keep
		// that durable completion visible even when either later step fails.
		if err == nil || result.Image.ID != "" && result.Image.Hash != "" {
			response.Transferred = append(response.Transferred, StackImageTransfer{Reference: selection.tag, Image: result.Image, Metadata: result.Metadata})
		}
		if err != nil {
			return response, stackImageFailure(request.Config, selection.tag, selection.machines, "could not be pulled", err, "")
		}
		if err := s.checkImageArchitectures(request.Config, selection.machines, result.Image); err != nil {
			return response, err
		}
	}
	if err := s.pullStackPackages(ctx, request.Config, packages, &response); err != nil {
		return response, err
	}
	return response, nil
}

func (s stackApplication) preparePublishedImages(ctx context.Context, request StackUpRequest, policy string) (map[string]domain.Image, []domain.Image, error) {
	if err := request.Config.Validate(); err != nil {
		return nil, nil, err
	}
	if request.RebuildImages {
		// Validate every VM source before acquiring dependencies or starting builds.
		if err := request.Config.ValidateImageBuilds(vmstack.SortedKeys(request.Config.ImageBuilds())); err != nil {
			return nil, nil, err
		}
	}
	images, err := s.acquireStackImages(ctx, request.Config, !request.RebuildImages, policy)
	if err != nil {
		return nil, nil, err
	}
	if !request.RebuildImages {
		return images, nil, nil
	}
	// VM image acquisition must succeed before device/runtime preparation. The
	// ordinary PrepareUp path below prepares device and firmware assets once all
	// guest images, including explicit build outputs, are available and checked.
	built, err := s.buildImages(ctx, StackBuildRequest{Config: request.Config, NoCache: request.NoCache}, false)
	if err != nil {
		return nil, built.Images, err
	}
	byTag := make(map[string]domain.Image, len(built.Images))
	for _, image := range built.Images {
		byTag[image.Tag] = image
	}
	builds := request.Config.ImageBuilds()
	for _, machine := range vmstack.SortedKeys(request.Config.VMs) {
		vm := request.Config.VMs[machine]
		if _, builtHere := builds[vm.Image]; !builtHere {
			continue
		}
		image, ok := byTag[vm.Image]
		if !ok {
			return nil, built.Images, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "stack build did not return its declared image",
				Fields: []diagnostic.Field{{Label: "stack", Value: request.Config.Name}, {Label: "machine", Value: machine}, {Label: "expected image", Value: vm.Image}}}
		}
		if err := s.checkImageArchitectures(request.Config, []string{machine}, image); err != nil {
			return nil, built.Images, err
		}
		images[vm.Image] = image
	}
	return images, built.Images, nil
}

func (s stackApplication) acquireStackImages(ctx context.Context, config vmstack.Config, includeBuildable bool, policy string) (map[string]domain.Image, error) {
	groups := make(map[string]*stackImageSelection)
	builds := config.ImageBuilds()
	for _, machine := range vmstack.SortedKeys(config.VMs) {
		vm := config.VMs[machine]
		_, buildable := builds[vm.Image]
		if buildable && !includeBuildable {
			continue
		}
		var reference name.Reference
		var registry bool
		if vm.HasExplicitImageReference() {
			var err error
			reference, registry, err = vmstack.RegistryImageReference(vm.Image, false)
			if err != nil {
				return nil, stackImageFailure(config, vm.Image, []string{machine}, "reference is invalid", err, "")
			}
		}
		tag := vm.Image
		if registry {
			tag = reference.Name()
		}
		if groups[tag] == nil {
			groups[tag] = &stackImageSelection{tag: tag, reference: reference, buildable: buildable}
		}
		groups[tag].machines = append(groups[tag].machines, machine)
	}
	images := make(map[string]domain.Image, len(groups))
	var missing []string
	var missingCauses []error
	var pending []*stackImageSelection
	for _, tag := range vmstack.SortedKeys(groups) {
		selection := groups[tag]
		image, err := s.config.ResolveImage(ctx, tag)
		if err == nil {
			if err := s.checkImageArchitectures(config, selection.machines, image); err != nil {
				return nil, err
			}
			for _, machine := range selection.machines {
				images[config.VMs[machine].Image] = image
			}
			continue
		}
		if !diagnostic.IsPrimary(err, identifier.ErrNotFound) {
			return nil, stackImageFailure(config, tag, selection.machines, "could not be resolved", err, "")
		}
		if selection.reference == nil || policy == "never" {
			missing = append(missing, fmt.Sprintf("%s (machines: %s)", tag, strings.Join(selection.machines, ", ")))
			missingCauses = append(missingCauses, err)
			continue
		}
		pending = append(pending, selection)
	}
	if len(missing) != 0 {
		return nil, &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "stack images are unavailable",
			Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "missing images", Lines: missing}},
			Hint:   "build or import missing local images, or run 'vm stack pull' for registry images before retrying",
			Cause:  errors.Join(missingCauses...)}
	}
	if len(pending) != 0 && s.config.PullImage == nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack image pull capability is unavailable",
			Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}}}
	}
	for _, selection := range pending {
		result, err := s.config.PullImage(ctx, PullImageRequest{Reference: selection.reference, Tag: selection.tag})
		if err != nil {
			hint := ""
			primary := diagnostic.Primary(err)
			if selection.buildable && (diagnostic.IsPrimary(err, identifier.ErrNotFound) || primary != nil && primary.Code == diagnostic.CodeNotFound) {
				hint = "build and publish this image on the producer, or explicitly run 'vm stack up --build' where its sources are available"
			}
			return nil, stackImageFailure(config, selection.tag, selection.machines, "could not be pulled", err, hint)
		}
		if err := s.checkImageArchitectures(config, selection.machines, result.Image); err != nil {
			return nil, err
		}
		for _, machine := range selection.machines {
			images[config.VMs[machine].Image] = result.Image
		}
	}
	return images, nil
}

func (s stackApplication) checkImageArchitectures(config vmstack.Config, machines []string, image domain.Image) error {
	host := s.config.HostArchitecture
	if host == "" {
		host = architecture.X86_64
	}
	for _, machine := range machines {
		selected, err := architecture.Resolve(config.VMs[machine].WithBoardDefaults().Arch, host)
		if err != nil {
			return stackImageFailure(config, image.Tag, []string{machine}, "architecture selection is invalid", err, "")
		}
		if image.Arch == "" {
			continue
		}
		actual, err := architecture.Canonical(image.Arch)
		if err != nil {
			return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "image architecture is not supported",
				Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "machine", Value: machine}, {Label: "image", Value: image.Tag}, {Label: "received architecture", Value: image.Arch}}, Cause: err}
		}
		if selected != actual {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "machine architecture does not match its image",
				Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "machine", Value: machine}, {Label: "selected architecture", Value: selected}, {Label: "image", Value: image.Tag}, {Label: "image architecture", Value: actual}},
				Hint:   fmt.Sprintf("select %s for this machine or use an image built for %s", actual, selected)}
		}
	}
	return nil
}

func stackImageFailure(config vmstack.Config, tag string, machines []string, operation string, cause error, hint string) error {
	machines = append([]string(nil), machines...)
	sort.Strings(machines)
	fields := []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "image", Value: tag}, {Label: "machines", Value: strings.Join(machines, ", ")}}
	if primary := diagnostic.Primary(cause); primary != nil {
		result := *primary
		result.Fields = append(fields, primary.Fields...)
		// Keep the complete incoming chain inspectable without rendering the
		// same structured diagnostic again as its own system-error context.
		result.Related = append(append([]error(nil), primary.Related...), cause)
		if hint != "" {
			result.Hint = hint
		}
		return &result
	}
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, identifier.ErrNotFound) {
		code = diagnostic.CodeNotFound
	}
	return &diagnostic.Error{Code: code, Summary: "stack image " + operation, Fields: fields, Hint: hint, Cause: cause}
}
