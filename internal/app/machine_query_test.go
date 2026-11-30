// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
)

func TestMachineInspectResolvesSavedState(t *testing.T) {
	var actions []string
	service := NewMachineService(MachineServiceConfig{

		ResolveMachine: func(_ context.Context, target string) (domain.Machine, error) {
			actions = append(actions, "resolve "+target)
			return domain.Machine{ID: "machine-id", Name: "node"}, nil
		},
	})
	response, err := service.Inspect(t.Context(), MachineTargetRequest{Target: "node"})
	if err != nil {
		t.Fatal(err)
	}
	if response.Machine.ID != "machine-id" || !reflect.DeepEqual(actions, []string{"resolve node"}) {
		t.Fatalf("response/actions = %#v/%#v", response, actions)
	}
}

func TestMachinePublicationCapabilitiesOwnDeadlines(t *testing.T) {
	publication := domain.PortPublication{ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80, Protocol: "tcp"}
	var actions []string
	service := NewMachineService(MachineServiceConfig{

		PublishResolved: func(ctx context.Context, target string, got domain.PortPublication) (lifecycle.PublicationResult, error) {
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("publish context has no deadline")
			}
			actions = append(actions, "publish "+target)
			return lifecycle.PublicationResult{Machine: domain.Machine{Name: target}, Publication: got}, nil
		},
		UnpublishResolved: func(ctx context.Context, endpoint domain.PublicationEndpoint) (lifecycle.PublicationResult, error) {
			if endpoint != publication.Endpoint() {
				t.Fatalf("unpublish endpoint = %+v", endpoint)
			}
			if _, ok := ctx.Deadline(); !ok {
				t.Fatal("unpublish context has no deadline")
			}
			actions = append(actions, "unpublish")
			return lifecycle.PublicationResult{Machine: domain.Machine{Name: "node"}, Publication: publication}, nil
		},
		ListPublicationsResolved: func(_ context.Context, target string) ([]lifecycle.PublicationResult, error) {
			actions = append(actions, "list "+target)
			return []lifecycle.PublicationResult{{Machine: domain.Machine{Name: target}, Publication: publication}}, nil
		},
	})

	published, err := service.Publish(t.Context(), PublishMachinePortRequest{Target: "node", Publication: publication})
	if err != nil {
		t.Fatal(err)
	}
	if published.Result.Machine.Name != "node" || published.Result.Publication.GuestPort != 80 {
		t.Fatalf("publish response = %#v", published)
	}
	if _, err := service.Unpublish(t.Context(), UnpublishMachinePortRequest{Endpoint: publication.Endpoint()}); err != nil {
		t.Fatal(err)
	}
	listed, err := service.ListPublications(t.Context(), ListMachinePublicationsRequest{Target: "node"})
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Results) != 1 || listed.Results[0].Machine.Name != "node" {
		t.Fatalf("list response = %#v", listed)
	}
	wantActions := []string{"publish node", "unpublish", "list node"}
	if !reflect.DeepEqual(actions, wantActions) {
		t.Fatalf("actions = %#v, want %#v", actions, wantActions)
	}
}

func TestInspectPreservesOperationError(t *testing.T) {

	operationFailure := errors.New("target machine does not exist")
	service := NewMachineService(MachineServiceConfig{

		ResolveMachine: func(context.Context, string) (domain.Machine, error) { return domain.Machine{}, operationFailure },
	})
	if _, err := service.Inspect(t.Context(), MachineTargetRequest{Target: "node"}); !errors.Is(err, operationFailure) {
		t.Fatalf("inspect error = %v, want operation failure", err)
	}
}
