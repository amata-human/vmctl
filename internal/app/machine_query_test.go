// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/reconcile"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"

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

func TestInspectJoinsOnlyActiveMachineJob(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	entered := make(chan struct{})
	finish := make(chan struct{})
	saved := domain.Machine{ID: "id-a", Name: "node", State: domain.MachineStopped}
	background := reconcile.NewBackgroundService(func(string, vmdconfig.VMDConfig) (reconcile.StartupRuntime, error) {
		return reconcile.StartupRuntime{ReconcileMachine: func(ctx context.Context, _ string) error {
			close(entered)
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-finish:
				saved.State = domain.MachineRunning
				return nil
			}
		}}, nil
	})
	exited := make(chan error, 1)
	go func() { exited <- background.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-exited; err != nil {
			t.Error(err)
		}
	}()
	background.RequestMachine("dir", vmdconfig.Default(), saved.ID)
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if background.ActiveMachineDone("other-dir", saved.ID) != nil || background.ActiveMachineDone("dir", "other-machine") != nil {
		t.Fatal("unrelated inspect would wait for this job")
	}
	joined := make(chan struct{}, 2)
	service := NewMachineService(MachineServiceConfig{
		ResolveMachine: func(_ context.Context, target string) (domain.Machine, error) {
			if target != "node" && target != "id-a" {
				return domain.Machine{}, errors.New("unexpected target")
			}
			return saved, nil
		},
		ActiveMachineDone: func(id string) <-chan struct{} {
			done := background.ActiveMachineDone("dir", id)
			joined <- struct{}{}
			return done
		},
	})
	inspect := func(ctx context.Context) <-chan error {
		result := make(chan error, 1)
		go func() {
			r, err := service.Inspect(ctx, MachineTargetRequest{Target: "node"})
			if err == nil && r.Machine.State != domain.MachineRunning {
				err = errors.New("inspect returned stale state")
			}
			result <- err
		}()
		return result
	}
	waiter, stopWaiting := context.WithCancel(ctx)
	defer stopWaiting()
	first := inspect(waiter)
	second := inspect(ctx)
	for range 2 {
		select {
		case <-joined:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	stopWaiting()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled inspect: %v", err)
	}
	close(finish)
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if background.ActiveMachineDone("dir", "id-a") != nil {
		t.Fatal("completed job remains joinable")
	}
}

func TestInspectBoundsWaitForUnfinishedJob(t *testing.T) {
	config := vmdconfig.Default()
	config.ReconciliationTimeout = time.Millisecond
	active := make(chan struct{})
	service := NewMachineService(MachineServiceConfig{VMDConfig: config,
		ResolveMachine:    func(context.Context, string) (domain.Machine, error) { return domain.Machine{ID: "node"}, nil },
		ActiveMachineDone: func(string) <-chan struct{} { return active },
	})
	_, err := service.Inspect(t.Context(), MachineTargetRequest{Target: "node"})
	if !errors.Is(err, context.DeadlineExceeded) || err.Error() != "timed out waiting for machine reconciliation\n  machine: node\n  hint: use vm inspect --no-wait to read the last committed snapshot" {
		t.Fatalf("inspect error = %v", err)
	}
}

func TestInspectDuringRetry(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	config := vmdconfig.Default()
	config.ReconciliationTimeout = 250 * time.Millisecond
	attempts := make(chan struct{}, 16)
	background := reconcile.NewBackgroundService(func(string, vmdconfig.VMDConfig) (reconcile.StartupRuntime, error) {
		return reconcile.StartupRuntime{ReconcileMachine: func(context.Context, string) error {
			select {
			case attempts <- struct{}{}:
			case <-ctx.Done():
			}
			return errors.New("temporary failure")
		}}, nil
	})
	exited := make(chan error, 1)
	go func() { exited <- background.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-exited; err != nil {
			t.Error(err)
		}
	}()
	background.RequestMachine("dir", config, "node")
	for range 2 {
		select {
		case <-attempts:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	service := NewMachineService(MachineServiceConfig{
		VMDConfig: config,
		ResolveMachine: func(context.Context, string) (domain.Machine, error) {
			return domain.Machine{ID: "node", State: domain.MachineStopped}, nil
		},
		ActiveMachineDone: func(id string) <-chan struct{} {
			return background.ActiveMachineDone("dir", id)
		},
	})
	if _, err := service.Inspect(ctx, MachineTargetRequest{Target: "node"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("inspect of retrying job: %v", err)
	}
}

func TestInspectWaitsForCommittedObservationAfterStaleAck(t *testing.T) {
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	id := "node"
	if err := store.Add(t.Context(), domain.Machine{ID: id, Name: id, State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	read := make(chan struct{})
	ack := make(chan struct{})
	first := true
	background := reconcile.NewBackgroundService(func(string, vmdconfig.VMDConfig) (reconcile.StartupRuntime, error) {
		return reconcile.StartupRuntime{ReconcileMachine: func(attempt context.Context, id string) error {
			revision, err := store.MachineDesiredRevision(attempt, id)
			if err != nil {
				return err
			}
			if first {
				first = false
				close(read)
				select {
				case <-ack:
				case <-attempt.Done():
					return attempt.Err()
				}
			}
			return store.RecordMachineReconciled(attempt, id, revision)
		}}, nil
	})
	exited := make(chan error, 1)
	go func() { exited <- background.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-exited; err != nil {
			t.Error(err)
		}
	}()
	background.RequestMachine(store.Dir(), vmdconfig.Default(), id)
	select {
	case <-read:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := store.Update(ctx, id, func(m *domain.Machine) error { m.DesiredState = domain.MachineRunning; return nil }); err != nil {
		t.Fatal(err)
	}
	joined := make(chan struct{})
	service := NewMachineService(MachineServiceConfig{ResolveMachine: store.Resolve, ActiveMachineDone: func(id string) <-chan struct{} {
		done := background.ActiveMachineDone(store.Dir(), id)
		close(joined)
		return done
	}})
	result := make(chan error, 1)
	go func() {
		res, err := service.Inspect(ctx, MachineTargetRequest{Target: id})
		if err == nil && (res.Machine.LastReconciledAt == nil || res.Machine.LastObservedState != domain.MachineStopped) {
			err = errors.New("inspect returned before an observation committed")
		}
		result <- err
	}()
	select {
	case <-joined:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(ack)
	if err := <-result; err != nil {
		t.Fatal(err)
	}
}
