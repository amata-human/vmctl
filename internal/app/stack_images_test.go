// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
)

func publishingImage(tag string) domain.Image {
	return domain.Image{ID: "image-id", Tag: tag, Hash: "sha256:original", Current: true,
		Arch: "x86_64", CPUModel: "qemu64", CPUs: 2, MemoryMiB: 128, SSHUser: "vm"}
}

func publishingConfig(vms map[string]vmstack.VMConfig) vmstack.Config {
	return vmstack.Config{Version: vmstack.FormatVersionV7, Name: "demo", VMs: vms}
}

func publishingBuild(path string) *vmstack.VMImageBuildConfig {
	return &vmstack.VMImageBuildConfig{Path: path}
}

func publishingService(t *testing.T, configure func(*StackServiceConfig)) StackService {
	t.Helper()
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	resolved := vmstack.NewStackService(store, nil)
	config := StackServiceConfig{
		ResolveUpResolved: resolved.ResolveUp, ResolveNetwork: store.ResolveNetwork,
		ResolveImage:     func(context.Context, string) (domain.Image, error) { return domain.Image{}, identifier.ErrNotFound },
		HostArchitecture: "amd64",
	}
	configure(&config)
	return NewStackService(config)
}

func TestStackPushPreflightsAllOutputsBeforeUploading(t *testing.T) {
	for _, test := range []struct {
		name    string
		vms     map[string]vmstack.VMConfig
		targets []string
		missing string
		want    string
	}{
		{name: "local output", vms: map[string]vmstack.VMConfig{
			"first":  {Image: "registry.example/alpha:v1", ImageBuild: publishingBuild("/absent")},
			"second": {Image: "local/b", ImageBuild: publishingBuild("/absent")},
		}, want: "stack build output has no registry destination\n  stack: demo\n  machine: second\n  image: local/b\n  hint: set the build's image.tag to an explicit registry-qualified tag before publishing"},
		{name: "missing output", vms: map[string]vmstack.VMConfig{
			"first":  {Image: "registry.example/alpha:v1", ImageBuild: publishingBuild("/absent")},
			"second": {Image: "registry.example/bravo:v1", ImageBuild: publishingBuild("/absent")},
		}, missing: "registry.example/bravo:v1", want: "stack image could not be resolved for publishing\n  stack: demo\n  image: registry.example/bravo:v1\n  machines: second\n  hint: run 'vm stack build' before publishing the declared images"},
		{name: "invalid selection", vms: map[string]vmstack.VMConfig{
			"first": {Image: "registry.example/alpha:v1", ImageBuild: publishingBuild("/absent")},
		}, targets: []string{"first", "unknown"}, want: "stack image target not found\n  stack: demo\n  requested VM: unknown\n  hint: select VM keys declared under 'vms' in the stack"},
	} {
		t.Run(test.name, func(t *testing.T) {
			uploads := 0
			service := NewStackService(StackServiceConfig{
				ResolveImage: func(_ context.Context, tag string) (domain.Image, error) {
					if tag == test.missing {
						return domain.Image{}, identifier.ErrNotFound
					}
					return publishingImage(tag), nil
				},
				PushImage: func(context.Context, PushImageRequest) (PushImageResponse, error) {
					uploads++
					return PushImageResponse{}, nil
				},
			})
			response, err := service.Push(t.Context(), StackPushRequest{Config: publishingConfig(test.vms), Targets: test.targets})
			if err == nil || err.Error() != test.want {
				t.Fatalf("error = %v, want %s", err, test.want)
			}
			if uploads != 0 || len(response.Transferred) != 0 {
				t.Fatalf("preflight uploaded %d images: %#v", uploads, response)
			}
			if test.missing != "" && !errors.Is(err, identifier.ErrNotFound) {
				t.Fatalf("missing lookup cause lost: %v", err)
			}
		})
	}
}

func TestStackPushDeduplicatesAndPinsAllLocalVersions(t *testing.T) {
	const first = "registry.example/team/a:v1"
	const second = "registry.example/team/b:v1"
	config := publishingConfig(map[string]vmstack.VMConfig{
		"a":          {Image: first, ImageBuild: publishingBuild("/absent")},
		"a-copy":     {Image: first, ImageBuild: publishingBuild("/absent")},
		"b":          {Image: second, ImageBuild: publishingBuild("/absent")},
		"image-only": {Image: "local/base"},
	})
	var events []string
	var targets []string
	current := map[string]string{first: "sha256:first", second: "sha256:second"}
	service := NewStackService(StackServiceConfig{
		ResolveImage: func(_ context.Context, tag string) (domain.Image, error) {
			events = append(events, "resolve "+tag)
			image := publishingImage(tag)
			image.Hash = current[tag]
			return image, nil
		},
		PushImage: func(_ context.Context, request PushImageRequest) (PushImageResponse, error) {
			events = append(events, "push "+request.Reference.Name())
			targets = append(targets, request.Target)
			if !request.Replace {
				t.Fatal("replace intent was dropped")
			}
			current[second] = "sha256:advanced"
			return PushImageResponse{}, nil
		},
	})
	response, err := service.Push(t.Context(), StackPushRequest{Config: config, Replace: true})
	if err != nil {
		t.Fatal(err)
	}
	wantEvents := []string{"resolve " + first, "resolve " + second, "push " + first, "push " + second}
	if !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("events = %v", events)
	}
	if !reflect.DeepEqual(targets, []string{"sha256:first", "sha256:second"}) {
		t.Fatalf("mutable push targets = %v", targets)
	}
	if len(response.Transferred) != 2 || len(response.Skipped) != 1 || response.Skipped[0].Machine != "image-only" {
		t.Fatalf("response = %#v", response)
	}
}

func TestStackPushReportsPartialCompletionAndPreservesCause(t *testing.T) {
	failure := &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "registry write denied", Fields: []diagnostic.Field{{Label: "registry", Value: "registry.example"}}, Cause: os.ErrPermission}
	service := NewStackService(StackServiceConfig{
		ResolveImage: func(_ context.Context, tag string) (domain.Image, error) { return publishingImage(tag), nil },
		PushImage: func(_ context.Context, request PushImageRequest) (PushImageResponse, error) {
			if request.Reference.Name() == "registry.example/bravo:v1" {
				return PushImageResponse{}, failure
			}
			return PushImageResponse{}, nil
		},
	})
	response, err := service.Push(t.Context(), StackPushRequest{Config: publishingConfig(map[string]vmstack.VMConfig{
		"a": {Image: "registry.example/alpha:v1", ImageBuild: publishingBuild("/absent")},
		"b": {Image: "registry.example/bravo:v1", ImageBuild: publishingBuild("/absent")},
	})})
	if !errors.Is(err, os.ErrPermission) || !diagnostic.IsCode(err, diagnostic.CodePermission) {
		t.Fatalf("cause/classification = %v", err)
	}
	if len(response.Transferred) != 1 || response.Transferred[0].Reference != "registry.example/alpha:v1" {
		t.Fatalf("response = %#v", response)
	}
	want := "registry write denied\n  stack: demo\n  image: registry.example/bravo:v1\n  machines: b\n  registry: registry.example\n  system error: permission denied"
	if err.Error() != want {
		t.Fatalf("error = %q, want %q", err.Error(), want)
	}
}

func TestStackPullPreservesFullNamesDeduplicatesAndAlwaysFetches(t *testing.T) {
	digest := "registry.example/team/base@sha256:" + strings.Repeat("a", 64)
	config := publishingConfig(map[string]vmstack.VMConfig{
		"build":           {Image: "registry.example/team/node:v1", ImageBuild: publishingBuild("/absent")},
		"copy":            {Image: "registry.example/team/node:v1"},
		"other-namespace": {Image: "registry.example/other/node:v1"},
		"digest":          {Image: digest},
		"local":           {Image: "local/base"},
	})
	var received []string
	service := NewStackService(StackServiceConfig{
		PullImage: func(_ context.Context, request PullImageRequest) (PullImageResponse, error) {
			if request.Tag != request.Reference.Name() || !request.Replace {
				t.Fatalf("pull request = %#v", request)
			}
			received = append(received, request.Tag)
			return PullImageResponse{Image: publishingImage(request.Tag)}, nil
		},
	})
	for range 2 {
		response, err := service.Pull(t.Context(), StackPullRequest{Config: config, Replace: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(response.Transferred) != 3 || len(response.Skipped) != 1 || response.Skipped[0].Machine != "local" {
			t.Fatalf("response = %#v", response)
		}
	}
	want := []string{"registry.example/other/node:v1", digest, "registry.example/team/node:v1"}
	want = append(want, want...)
	if !reflect.DeepEqual(received, want) {
		t.Fatalf("pull references = %v, want %v", received, want)
	}
}

func TestStackPullSelectionPreflightAndPartialFailure(t *testing.T) {
	config := publishingConfig(map[string]vmstack.VMConfig{
		"a": {Image: "registry.example/alpha:v1"}, "b": {Image: "registry.example/bravo:v1"},
	})
	failure := errors.New("transport unavailable")
	pulls := 0
	service := NewStackService(StackServiceConfig{PullImage: func(_ context.Context, request PullImageRequest) (PullImageResponse, error) {
		pulls++
		if request.Reference.Name() == "registry.example/bravo:v1" {
			return PullImageResponse{}, failure
		}
		return PullImageResponse{Image: publishingImage(request.Tag)}, nil
	}})
	if _, err := service.Pull(t.Context(), StackPullRequest{Config: config, Targets: []string{"a", "missing"}}); err == nil || pulls != 0 {
		t.Fatalf("selection preflight: calls=%d, error=%v", pulls, err)
	}
	response, err := service.Pull(t.Context(), StackPullRequest{Config: config})
	if !errors.Is(err, failure) || pulls != 2 || len(response.Transferred) != 1 {
		t.Fatalf("partial pull = %#v, calls=%d, err=%v", response, pulls, err)
	}
}

func TestStackUpAcquiresOnceThenReusesCacheWithoutBuildSources(t *testing.T) {
	const reference = "registry.example/team/node:v1"
	config := publishingConfig(map[string]vmstack.VMConfig{
		"node": {Image: reference, ImageBuild: publishingBuild("/does-not-exist")},
		"peer": {Image: reference},
	})
	cache := make(map[string]domain.Image)
	pulls, lookups := 0, 0
	service := publishingService(t, func(cfg *StackServiceConfig) {
		cfg.ResolveImage = func(_ context.Context, tag string) (domain.Image, error) {
			lookups++
			if image, ok := cache[tag]; ok {
				return image, nil
			}
			return domain.Image{}, identifier.ErrNotFound
		}
		cfg.PullImage = func(_ context.Context, request PullImageRequest) (PullImageResponse, error) {
			pulls++
			if request.Tag != reference || request.Replace {
				t.Fatalf("pull request = %#v", request)
			}
			image := publishingImage(request.Tag)
			cache[request.Tag] = image
			return PullImageResponse{Image: image}, nil
		}
		cfg.BuildImage = func(context.Context, BuildImageRequest) (ImageResponse, error) {
			t.Fatal("implicit build")
			return ImageResponse{}, nil
		}
	})
	for range 2 {
		plan, err := service.PrepareUp(t.Context(), StackUpRequest{Config: config})
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.request.Machines) != 2 || plan.request.Machines["node"].Image.Hash != "sha256:original" || plan.request.Machines["peer"].Image.Hash != "sha256:original" {
			t.Fatalf("plan images = %#v", plan.request.Machines)
		}
	}
	if pulls != 1 || lookups != 2 {
		t.Fatalf("pulls/lookups = %d/%d, want 1/2", pulls, lookups)
	}
}

func TestStackUpPinsAcquiredImageBeforeRuntimePlanning(t *testing.T) {
	const reference = "registry.example/node:v1"
	lookups := 0
	service := publishingService(t, func(cfg *StackServiceConfig) {
		cfg.ResolveImage = func(context.Context, string) (domain.Image, error) {
			lookups++
			if lookups != 1 {
				t.Fatal("resolved mutable tag after acquisition")
			}
			return domain.Image{}, identifier.ErrNotFound
		}
		cfg.PullImage = func(_ context.Context, request PullImageRequest) (PullImageResponse, error) {
			return PullImageResponse{Image: publishingImage(request.Tag)}, nil
		}
	})
	plan, err := service.PrepareUp(t.Context(), StackUpRequest{Config: publishingConfig(map[string]vmstack.VMConfig{"node": {Image: reference}})})
	if err != nil {
		t.Fatal(err)
	}
	if plan.request.Machines["node"].Image.Hash != "sha256:original" {
		t.Fatalf("plan = %#v", plan)
	}
}

func TestStackUpDoesNotPullForLookupFailuresOrLocalNames(t *testing.T) {
	for _, test := range []struct {
		name, reference, policy string
		lookupErr               error
	}{
		{name: "permission", reference: "registry.example/node:v1", lookupErr: fmt.Errorf("catalog: %w", os.ErrPermission)},
		{name: "unrelated missing cleanup", reference: "registry.example/node:v1", lookupErr: &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "catalog denied", Cause: os.ErrPermission, Related: []error{identifier.ErrNotFound}}},
		{name: "ambiguous", reference: "registry.example/node:v1", lookupErr: identifier.ErrAmbiguous},
		{name: "local name", reference: "team/node", lookupErr: identifier.ErrNotFound},
		{name: "local hash", reference: "sha256:" + strings.Repeat("b", 64), lookupErr: identifier.ErrNotFound},
		{name: "never", reference: "registry.example/node:v1", policy: "never", lookupErr: identifier.ErrNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			service := publishingService(t, func(cfg *StackServiceConfig) {
				cfg.ResolveImage = func(context.Context, string) (domain.Image, error) { return domain.Image{}, test.lookupErr }
				cfg.PullImage = func(context.Context, PullImageRequest) (PullImageResponse, error) {
					t.Fatal("unexpected pull")
					return PullImageResponse{}, nil
				}
				cfg.ResolveUpResolved = func(context.Context, vmstack.Config) (vmstack.UpTargets, error) {
					t.Fatal("runtime planning before image failure")
					return vmstack.UpTargets{}, nil
				}
			})
			_, err := service.PrepareUp(t.Context(), StackUpRequest{Config: publishingConfig(map[string]vmstack.VMConfig{"node": {Image: test.reference}}), PullPolicy: test.policy})
			if !errors.Is(err, test.lookupErr) {
				t.Fatalf("cause = %v, want %v", err, test.lookupErr)
			}
		})
	}
}

func TestStackUpFailedPullDoesNotBuildOrPrepareRuntime(t *testing.T) {
	cause := &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "registry manifest was not found", Cause: identifier.ErrNotFound}
	service := publishingService(t, func(cfg *StackServiceConfig) {
		cfg.PullImage = func(context.Context, PullImageRequest) (PullImageResponse, error) { return PullImageResponse{}, cause }
		cfg.BuildImage = func(context.Context, BuildImageRequest) (ImageResponse, error) {
			t.Fatal("build fallback")
			return ImageResponse{}, nil
		}
		cfg.ResolveUpResolved = func(context.Context, vmstack.Config) (vmstack.UpTargets, error) {
			t.Fatal("runtime planning")
			return vmstack.UpTargets{}, nil
		}
	})
	_, err := service.PrepareUp(t.Context(), StackUpRequest{Config: publishingConfig(map[string]vmstack.VMConfig{
		"node": {Image: "registry.example/node:v1", ImageBuild: publishingBuild("/absent")},
		"peer": {Image: "registry.example/node:v1"},
	})})
	want := "registry manifest was not found\n  stack: demo\n  image: registry.example/node:v1\n  machines: node, peer\n  hint: build and publish this image on the producer, or explicitly run 'vm stack up --build' where its sources are available"
	if err == nil || err.Error() != want || !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("error = %v, want %s", err, want)
	}
}

func TestStackUpRejectsWrongArchitectureBeforeRuntimePreparation(t *testing.T) {
	for _, cached := range []bool{false, true} {
		t.Run(fmt.Sprintf("cached=%t", cached), func(t *testing.T) {
			wrong := publishingImage("registry.example/node:v1")
			wrong.Arch = "arm64"
			service := publishingService(t, func(cfg *StackServiceConfig) {
				if cached {
					cfg.ResolveImage = func(context.Context, string) (domain.Image, error) { return wrong, nil }
				}
				cfg.PullImage = func(context.Context, PullImageRequest) (PullImageResponse, error) {
					return PullImageResponse{Image: wrong}, nil
				}
				cfg.ResolveUpResolved = func(context.Context, vmstack.Config) (vmstack.UpTargets, error) {
					t.Fatal("runtime planning")
					return vmstack.UpTargets{}, nil
				}
			})
			_, err := service.PrepareUp(t.Context(), StackUpRequest{Config: publishingConfig(map[string]vmstack.VMConfig{"node": {Image: wrong.Tag}})})
			want := "machine architecture does not match its image\n  stack: demo\n  machine: node\n  selected architecture: x86_64\n  image: registry.example/node:v1\n  image architecture: aarch64\n  hint: select aarch64 for this machine or use an image built for x86_64"
			if err == nil || err.Error() != want {
				t.Fatalf("error = %v, want %s", err, want)
			}
		})
	}
}

func TestStackUpBuildAcquiresImageOnlyDependenciesAndPinsBuiltOutputs(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "Image.pkr.hcl"), []byte("# fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	const built = "registry.example/build:v1"
	const dependency = "registry.example/dependency:v1"
	var events []string
	service := publishingService(t, func(cfg *StackServiceConfig) {
		cfg.ResolveImage = func(_ context.Context, tag string) (domain.Image, error) {
			events = append(events, "resolve "+tag)
			if tag != dependency {
				t.Fatalf("lookup of build output %q", tag)
			}
			return domain.Image{}, identifier.ErrNotFound
		}
		cfg.PullImage = func(_ context.Context, request PullImageRequest) (PullImageResponse, error) {
			events = append(events, "pull "+request.Tag)
			return PullImageResponse{Image: publishingImage(request.Tag)}, nil
		}
		cfg.BuildImage = func(_ context.Context, request BuildImageRequest) (ImageResponse, error) {
			events = append(events, "build "+request.Tag)
			if request.NoCache || request.Directory != directory {
				t.Fatalf("build request = %#v", request)
			}
			image := publishingImage(request.Tag)
			image.Hash = "sha256:built"
			return ImageResponse{Image: image}, nil
		}
	})
	plan, err := service.PrepareUp(t.Context(), StackUpRequest{Config: publishingConfig(map[string]vmstack.VMConfig{
		"builder":    {Image: built, ImageBuild: publishingBuild(directory)},
		"shared":     {Image: built},
		"dependency": {Image: dependency},
	}), RebuildImages: true})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(events, []string{"resolve " + dependency, "pull " + dependency, "build " + built}) {
		t.Fatalf("events = %v", events)
	}
	if plan.request.Machines["shared"].Image.Hash != "sha256:built" || len(plan.BuiltImages) != 1 {
		t.Fatalf("built images = %#v", plan)
	}
}

func TestStackBuildValidatesAllSelectedSourcesBeforeBuilding(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "Image.pkr.hcl"), []byte("# fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	service := NewStackService(StackServiceConfig{BuildImage: func(_ context.Context, request BuildImageRequest) (ImageResponse, error) {
		calls++
		return ImageResponse{Image: publishingImage(request.Tag)}, nil
	}})
	config := publishingConfig(map[string]vmstack.VMConfig{
		"valid":  {Image: "registry.example/alpha:v1", ImageBuild: publishingBuild(directory)},
		"absent": {Image: "registry.example/bravo:v1", ImageBuild: publishingBuild(filepath.Join(directory, "absent"))},
	})
	if _, err := service.Build(t.Context(), StackBuildRequest{Config: config}); !errors.Is(err, os.ErrNotExist) || calls != 0 {
		t.Fatalf("preflight calls=%d,error=%v", calls, err)
	}
	response, err := service.Build(t.Context(), StackBuildRequest{Config: config, Targets: []string{"valid"}})
	if err != nil || calls != 1 || len(response.Images) != 1 {
		t.Fatalf("selected build=%#v,calls=%d,error=%v", response, calls, err)
	}
}

func TestStackPublishingKeepsLegacyFormatsLocalOnly(t *testing.T) {
	for _, version := range []string{vmstack.FormatVersion, vmstack.FormatVersionV2, vmstack.FormatVersionV3, vmstack.FormatVersionV4, vmstack.FormatVersionV5, vmstack.FormatVersionV6} {
		t.Run(version, func(t *testing.T) {
			service := publishingService(t, func(cfg *StackServiceConfig) {
				cfg.PullImage = func(context.Context, PullImageRequest) (PullImageResponse, error) {
					t.Fatal("legacy stack pulled image")
					return PullImageResponse{}, nil
				}
				cfg.PushImage = func(context.Context, PushImageRequest) (PushImageResponse, error) {
					t.Fatal("legacy stack pushed image")
					return PushImageResponse{}, nil
				}
			})
			config := publishingConfig(map[string]vmstack.VMConfig{"node": {Image: "registry.example/node:v1"}})
			config.Version = version
			if _, err := service.PrepareUp(t.Context(), StackUpRequest{Config: config}); err == nil {
				t.Fatal("missing legacy image accepted")
			}
			if _, err := service.PrepareUp(t.Context(), StackUpRequest{Config: config, PullPolicy: "missing"}); !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
				t.Fatalf("explicit missing = %v", err)
			}
			if _, err := service.Push(t.Context(), StackPushRequest{Config: config}); !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
				t.Fatalf("push = %v", err)
			}
			if _, err := service.Pull(t.Context(), StackPullRequest{Config: config}); !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
				t.Fatalf("pull = %v", err)
			}
		})
	}
}

func TestStackPullPolicyDiagnostics(t *testing.T) {
	config := publishingConfig(map[string]vmstack.VMConfig{"node": {Image: "local/node"}})
	if _, err := stackPullPolicy(config, "always"); err == nil || err.Error() != "stack image pull policy is invalid\n  stack: demo\n  received policy: always\n  accepted policies: missing, never" {
		t.Fatalf("invalid policy = %v", err)
	}
	config.Version = vmstack.FormatVersionV6
	if _, err := stackPullPolicy(config, "missing"); err == nil || err.Error() != "automatic stack image pulls require stack format 0.7\n  stack: demo\n  stack format: 0.6\n  pull policy: missing\n  hint: use '--pull never' with this stack format or explicitly migrate the stack to version \"0.7\"" {
		t.Fatalf("legacy policy = %v", err)
	}
	if policy, err := stackPullPolicy(config, "never"); err != nil || policy != "never" {
		t.Fatalf("legacy never = %q,%v", policy, err)
	}
}

func TestStackImageTransfersNeedCapabilitiesOnlyForSelectedTransfers(t *testing.T) {
	service := NewStackService(StackServiceConfig{})
	config := publishingConfig(map[string]vmstack.VMConfig{"local": {Image: "local/base"}})
	for _, operation := range []func() (StackImageTransferResponse, error){
		func() (StackImageTransferResponse, error) {
			return service.Push(t.Context(), StackPushRequest{Config: config})
		},
		func() (StackImageTransferResponse, error) {
			return service.Pull(t.Context(), StackPullRequest{Config: config})
		},
	} {
		response, err := operation()
		if err != nil || len(response.Transferred) != 0 || len(response.Skipped) != 1 {
			t.Fatalf("skip-only operation = %#v, %v", response, err)
		}
	}
	config.VMs["remote"] = vmstack.VMConfig{Image: "registry.example/node:v1", ImageBuild: publishingBuild("/absent")}
	if _, err := service.Push(t.Context(), StackPushRequest{Config: config}); !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != "stack image push capability is unavailable\n  stack: demo" {
		t.Fatalf("unavailable push = %v", err)
	}
	if _, err := service.Pull(t.Context(), StackPullRequest{Config: config}); !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != "stack image pull capability is unavailable\n  stack: demo" {
		t.Fatalf("unavailable pull = %v", err)
	}
}

func TestStackInferredRegistryLookingNameRemainsLocal(t *testing.T) {
	directory := t.TempDir()
	manifest := filepath.Join(directory, "vm.yaml")
	if err := os.WriteFile(manifest, []byte("version: \"0.7\"\nname: lab.example\nvms:\n  node:\n    image:\n      build:\n        path: ./absent\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := vmstack.Load(manifest)
	if err != nil {
		t.Fatal(err)
	}
	service := publishingService(t, func(cfg *StackServiceConfig) {
		cfg.PullImage = func(context.Context, PullImageRequest) (PullImageResponse, error) {
			t.Fatal("inferred name triggered a registry pull")
			return PullImageResponse{}, nil
		}
		cfg.PushImage = func(context.Context, PushImageRequest) (PushImageResponse, error) {
			t.Fatal("inferred name was accepted as a registry destination")
			return PushImageResponse{}, nil
		}
	})
	if _, err := service.PrepareUp(t.Context(), StackUpRequest{Config: config}); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("local-only missing image = %v", err)
	}
	if _, err := service.Push(t.Context(), StackPushRequest{Config: config}); !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
		t.Fatalf("inferred push destination = %v", err)
	}
	response, err := service.Pull(t.Context(), StackPullRequest{Config: config})
	if err != nil || len(response.Skipped) != 1 || len(response.Transferred) != 0 {
		t.Fatalf("inferred pull selection = %#v, %v", response, err)
	}
}

func TestStackUpBuildMissingSourceFailsBeforeDependencyAcquisition(t *testing.T) {
	service := publishingService(t, func(cfg *StackServiceConfig) {
		cfg.ResolveImage = func(context.Context, string) (domain.Image, error) {
			t.Fatal("image lookup before source preflight")
			return domain.Image{}, nil
		}
		cfg.BuildImage = func(context.Context, BuildImageRequest) (ImageResponse, error) {
			t.Fatal("build before all source preflight")
			return ImageResponse{}, nil
		}
	})
	_, err := service.PrepareUp(t.Context(), StackUpRequest{Config: publishingConfig(map[string]vmstack.VMConfig{
		"build":      {Image: "registry.example/build:v1", ImageBuild: publishingBuild(filepath.Join(t.TempDir(), "absent"))},
		"dependency": {Image: "registry.example/dependency:v1"},
	}), RebuildImages: true})
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source = %v", err)
	}
}

func TestStackUpBuildUnavailableDoesNotPanic(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "Image.pkr.hcl"), []byte("# fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	service := publishingService(t, func(*StackServiceConfig) {})
	_, err := service.PrepareUp(t.Context(), StackUpRequest{Config: publishingConfig(map[string]vmstack.VMConfig{
		"build": {Image: "registry.example/build:v1", ImageBuild: publishingBuild(directory)},
	}), RebuildImages: true})
	if !diagnostic.IsCode(err, diagnostic.CodeUnavailable) || err.Error() != "stack build capability is unavailable" {
		t.Fatalf("missing builder = %v", err)
	}
}

func TestStackImageFailureAnnotatesOnceAndPreservesJoinedCauses(t *testing.T) {
	primary := &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "registry read denied",
		Fields: []diagnostic.Field{{Label: "registry", Value: "registry.example"}}, Cause: os.ErrPermission}
	cleanup := &os.PathError{Op: "remove", Path: "/temporary/artifact", Err: os.ErrNotExist}
	joined := errors.Join(fmt.Errorf("registry transport: %w", primary), cleanup)
	err := stackImageFailure(publishingConfig(nil), "registry.example/node:v1", []string{"z", "a"}, "could not be pulled", joined, "")
	want := "registry read denied\n  stack: demo\n  image: registry.example/node:v1\n  machines: a, z\n  registry: registry.example\n  system error: permission denied"
	if err.Error() != want {
		t.Fatalf("diagnostic = %q, want %q", err.Error(), want)
	}
	for _, cause := range []error{primary, joined, os.ErrPermission, os.ErrNotExist} {
		if !errors.Is(err, cause) {
			t.Fatalf("wrapped cause %v was lost in %v", cause, err)
		}
	}
	var pathError *os.PathError
	if !errors.As(err, &pathError) || pathError != cleanup {
		t.Fatalf("secondary typed error = %#v", pathError)
	}
	if len(primary.Fields) != 1 || len(primary.Related) != 0 {
		t.Fatalf("annotation mutated original diagnostic: %#v", primary)
	}
}

func TestStackImageFailurePreservesSensitiveCauseSuppression(t *testing.T) {
	secret := errors.New("credential: do-not-render")
	primary := &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "registry authentication failed", Cause: secret, CauseSensitive: true}
	err := stackImageFailure(publishingConfig(nil), "registry.example/node:v1", []string{"node"}, "could not be pulled", primary, "")
	want := "registry authentication failed\n  stack: demo\n  image: registry.example/node:v1\n  machines: node"
	if err.Error() != want || !errors.Is(err, secret) {
		t.Fatalf("sensitive diagnostic = %v", err)
	}
}

func TestStackPublishingPreflightDiagnostics(t *testing.T) {
	config := publishingConfig(map[string]vmstack.VMConfig{"node": {Image: "registry.example/node:v1"}})
	service := publishingService(t, func(*StackServiceConfig) {})
	if _, err := service.PrepareUp(t.Context(), StackUpRequest{Config: config}); err == nil || err.Error() != "stack image pull capability is unavailable\n  stack: demo" {
		t.Fatalf("missing pull capability = %v", err)
	}
	if _, err := service.PrepareUp(t.Context(), StackUpRequest{Config: config, PullPolicy: "never"}); err == nil || err.Error() != "stack images are unavailable\n  stack: demo\n  missing images:\n    registry.example/node:v1 (machines: node)\n  hint: build or import missing local images, or run 'vm stack pull' for registry images before retrying" {
		t.Fatalf("missing local image = %v", err)
	}
	config.Version = vmstack.FormatVersionV6
	for _, operation := range []string{"push", "pull"} {
		err := publishedStackConfig(config, operation)
		want := "stack image publishing requires stack format 0.7\n  stack: demo\n  stack format: 0.6\n  command: vm stack " + operation + "\n  hint: explicitly migrate the stack to version \"0.7\" to use stack image publishing"
		if err == nil || err.Error() != want {
			t.Fatalf("legacy %s = %v", operation, err)
		}
	}
}

func TestStackPushRejectsMissingImmutableIdentity(t *testing.T) {
	service := NewStackService(StackServiceConfig{
		ResolveImage: func(_ context.Context, tag string) (domain.Image, error) {
			image := publishingImage(tag)
			image.Hash = ""
			return image, nil
		},
		PushImage: func(context.Context, PushImageRequest) (PushImageResponse, error) {
			t.Fatal("unpinned push")
			return PushImageResponse{}, nil
		},
	})
	_, err := service.Push(t.Context(), StackPushRequest{Config: publishingConfig(map[string]vmstack.VMConfig{
		"node": {Image: "registry.example/node:v1", ImageBuild: publishingBuild("/absent")},
	})})
	want := "stack image has no immutable identity\n  stack: demo\n  image: registry.example/node:v1\n  hint: restore or rebuild this image before publishing"
	if err == nil || err.Error() != want || !diagnostic.IsCode(err, diagnostic.CodeCorrupt) {
		t.Fatalf("unpinned image = %v", err)
	}
}

func TestStackPushReportsUploadCompletedBeforeCleanupFailure(t *testing.T) {
	const reference = "registry.example/node:v1"
	const digest = "sha256:published-manifest"
	failure := errors.New("temporary workspace cleanup failed")
	service := NewStackService(StackServiceConfig{
		ResolveImage: func(_ context.Context, tag string) (domain.Image, error) { return publishingImage(tag), nil },
		PushImage: func(context.Context, PushImageRequest) (PushImageResponse, error) {
			return PushImageResponse{Metadata: ociregistry.Metadata{ManifestDigest: digest}}, failure
		},
	})
	response, err := service.Push(t.Context(), StackPushRequest{Config: publishingConfig(map[string]vmstack.VMConfig{
		"node": {Image: reference, ImageBuild: publishingBuild("/absent")},
	})})
	if !errors.Is(err, failure) {
		t.Fatalf("cleanup failure = %v", err)
	}
	if len(response.Transferred) != 1 || response.Transferred[0].Reference != reference || response.Transferred[0].Metadata.ManifestDigest != digest {
		t.Fatalf("completed upload was lost: %#v", response)
	}
}

func TestStackPullReportsImportCompletedBeforeCleanupFailure(t *testing.T) {
	const reference = "registry.example/node:v1"
	failure := errors.New("download progress could not be delivered")
	imported := publishingImage(reference)
	service := NewStackService(StackServiceConfig{PullImage: func(context.Context, PullImageRequest) (PullImageResponse, error) {
		return PullImageResponse{Image: imported}, failure
	}})
	response, err := service.Pull(t.Context(), StackPullRequest{Config: publishingConfig(map[string]vmstack.VMConfig{
		"node": {Image: reference},
	})})
	if !errors.Is(err, failure) {
		t.Fatalf("post-import failure = %v", err)
	}
	if len(response.Transferred) != 1 || response.Transferred[0].Image.ID != imported.ID || response.Transferred[0].Image.Hash != imported.Hash {
		t.Fatalf("completed import was lost: %#v", response)
	}
}

func TestStackPullReportsImportBeforeArchitectureFailure(t *testing.T) {
	const reference = "registry.example/node:v1"
	imported := publishingImage(reference)
	imported.Arch = "arm64"
	service := NewStackService(StackServiceConfig{HostArchitecture: "amd64", PullImage: func(context.Context, PullImageRequest) (PullImageResponse, error) {
		return PullImageResponse{Image: imported}, nil
	}})
	response, err := service.Pull(t.Context(), StackPullRequest{Config: publishingConfig(map[string]vmstack.VMConfig{
		"node": {Image: reference},
	})})
	if !diagnostic.IsCode(err, diagnostic.CodeInvalidInput) {
		t.Fatalf("architecture mismatch = %v", err)
	}
	if len(response.Transferred) != 1 || response.Transferred[0].Image.Hash != imported.Hash {
		t.Fatalf("completed import was lost: %#v", response)
	}
}
