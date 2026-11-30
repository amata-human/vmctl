// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package lifecycle

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestStartClassifiesImageValidationTimeoutAndLeavesStateAvailable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large-content")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(4 << 30); err != nil {
		t.Fatal(errors.Join(err, file.Close()))
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	store := state.MustNew(t.TempDir())
	image := domain.Image{
		ID: "image-id", Tag: "large-layer", Hash: "sha256:image", DiskPath: path,
		Managed: true, SizeBytes: 4 << 30, ContentDigest: "sha256:" + strings.Repeat("0", 64), CreatedAt: time.Now().UTC(),
	}
	if err := store.AddImage(t.Context(), image); err != nil {
		t.Fatal(err)
	}
	machine := domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineStopped,
		BackingImageID: image.ID, BackingImageHash: image.Hash,
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	config := vmdconfig.Default()
	config.ImageValidationTimeout = 20 * time.Millisecond
	service := NewMachineService(store, nil, nil, nil, config)
	_, err = service.Start(t.Context(), machine.ID)
	if !diagnostic.IsCode(err, diagnostic.CodeTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Start() error = %v, want classified image-validation timeout", err)
	}
	for _, expected := range []string{"phase: image validation", "configured timeout: 20ms", "timeout setting: timeouts.image-validation", "hint: increase timeouts.image-validation in .vm.cfg and retry"} {
		if !strings.Contains(err.Error(), expected) {
			t.Fatalf("Start() error = %q, want %q", err, expected)
		}
	}
	if strings.Contains(err.Error(), "database unavailable") {
		t.Fatalf("Start() misclassified image timeout as database failure: %v", err)
	}
	if _, err := store.Resolve(t.Context(), machine.ID); err != nil {
		t.Fatalf("state operation after image-validation timeout = %v", err)
	}
}

func TestTransitionRejectsStateChangeBeforeRuntimeMutation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	runtime := &fakeBackend{}
	service := transitionService{Store: store, Backend: runtime}
	change, err := service.prepareFreeze(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Update(t.Context(), "node", func(machine *domain.Machine) error {
		machine.State = domain.MachineFrozen
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err = service.execute(t.Context(), change)
	if !errors.Is(err, ErrInvalidState) {
		t.Fatalf("execute error = %v, want ErrInvalidState", err)
	}
	if len(runtime.commands) != 0 {
		t.Fatalf("runtime commands = %#v, want none", runtime.commands)
	}
}

type catalogFreezeBackend struct {
	*fakeBackend
	store *state.Store
}

func (b catalogFreezeBackend) Freeze(ctx context.Context, machine domain.Machine) error {
	if _, err := b.store.List(ctx); err != nil {
		return err
	}
	return b.fakeBackend.Freeze(ctx, machine)
}

func TestFreezeDoesNotHoldStateTransactionDuringRuntimeMutation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineRunning}); err != nil {
		t.Fatal(err)
	}
	service := MachineService{transitions: transitionService{Store: store, Backend: catalogFreezeBackend{fakeBackend: &fakeBackend{}, store: store}}}
	done := make(chan error, 1)
	go func() {
		_, err := service.Freeze(t.Context(), "node")
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Freeze held the state transaction while mutating runtime")
	}
}

type failingUpdateStore struct {
	MachineStore
	err error
}

func (s failingUpdateStore) Update(context.Context, string, func(*domain.Machine) error) (domain.Machine, error) {
	return domain.Machine{}, s.err
}

type orderedBackend struct {
	events   *[]string
	startErr error
	stopErr  error
	killErr  error
}

func (b orderedBackend) record(event string) { *b.events = append(*b.events, event) }
func (b orderedBackend) Start(context.Context, domain.Machine, domain.NetworkAttachment, backend.StartOptions) (*domain.Runtime, error) {
	b.record("start-runtime")
	return &domain.Runtime{QMPPath: "/qmp"}, b.startErr
}
func (b orderedBackend) Stop(context.Context, domain.Machine) error {
	b.record("stop-runtime")
	return b.stopErr
}
func (b orderedBackend) Kill(context.Context, domain.Machine) error {
	b.record("kill-runtime")
	return b.killErr
}
func (b orderedBackend) Freeze(context.Context, domain.Machine) error {
	b.record("freeze-runtime")
	return nil
}
func (b orderedBackend) Unfreeze(context.Context, domain.Machine) error {
	b.record("resume-runtime")
	return nil
}

type orderedNetwork struct {
	events     *[]string
	releaseErr error
}

func (n orderedNetwork) Prepare(context.Context, domain.Machine) (domain.NetworkAttachment, error) {
	*n.events = append(*n.events, "prepare-network")
	return domain.NetworkAttachment{}, nil
}
func (n orderedNetwork) Release(context.Context, domain.NetworkAttachment) error {
	*n.events = append(*n.events, "release-network")
	return n.releaseErr
}
func (orderedNetwork) Destroy(context.Context, domain.Network) error { return nil }

func TestStartAcceptanceFailurePrecedesExternalEffects(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	stateErr := errors.New("save failed")
	var events []string
	transitions := transitionService{
		Store:   failingUpdateStore{MachineStore: store, err: stateErr},
		Backend: orderedBackend{events: &events},
		Network: orderedNetwork{events: &events},
	}
	service := MachineService{transitions: transitions}
	_, err := service.Start(t.Context(), "node")
	if !errors.Is(err, stateErr) {
		t.Fatalf("Start error = %v, want state failure", err)
	}
	var wantEvents []string
	if !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("events = %#v, want %#v", events, wantEvents)
	}
}

func TestStartAcceptanceFailureDoesNotRunCompensation(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	stateErr := errors.New("save failed")
	stopErr := errors.New("stop failed")
	var events []string
	transitions := transitionService{
		Store:   failingUpdateStore{MachineStore: store, err: stateErr},
		Backend: orderedBackend{events: &events, killErr: stopErr},
		Network: orderedNetwork{events: &events, releaseErr: errors.New("release must not be attempted")},
	}
	service := MachineService{transitions: transitions}
	_, err := service.Start(t.Context(), "node")
	for _, want := range []error{stateErr} {
		if !errors.Is(err, want) {
			t.Fatalf("Start error does not retain %q: %v", want, err)
		}
	}
	if len(events) != 0 {
		t.Fatalf("events = %#v, want no network release while QEMU may still be alive", events)
	}
}

func TestStartRetainsNetworkCleanupFailureAfterRuntimeFailure(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	startErr := errors.New("start failed")
	releaseErr := errors.New("release failed")
	var events []string
	transitions := transitionService{
		Store:   store,
		Backend: orderedBackend{events: &events, startErr: startErr},
		Network: orderedNetwork{events: &events, releaseErr: releaseErr},
	}
	service := MachineService{transitions: transitions}
	_, err := service.Start(t.Context(), "node")
	for _, want := range []error{startErr, releaseErr} {
		if !errors.Is(err, want) {
			t.Fatalf("Start error does not retain %q: %v", want, err)
		}
	}
	wantEvents := []string{"prepare-network", "start-runtime", "release-network"}
	if !reflect.DeepEqual(events, wantEvents) {
		t.Fatalf("events = %#v, want %#v", events, wantEvents)
	}
}

type stopFailureBackend struct {
	*fakeBackend
	err error
}

func (b stopFailureBackend) Stop(context.Context, domain.Machine) error {
	b.commands = append(b.commands, "stop")
	return b.err
}

func TestStopFailureAfterResumingFrozenMachineReportsDisagreement(t *testing.T) {
	store := state.MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineFrozen, Runtime: &domain.Runtime{QMPPath: "/qmp"}}); err != nil {
		t.Fatal(err)
	}
	stopErr := errors.New("stop failed")
	runtime := stopFailureBackend{fakeBackend: &fakeBackend{}, err: stopErr}
	_, err := (MachineService{transitions: transitionService{Store: store, Backend: runtime}}).Stop(t.Context(), "node")
	if !errors.Is(err, stopErr) {
		t.Fatalf("Stop error = %v, want stop failure", err)
	}
	want := "machine runtime and saved state may disagree\n" +
		"  machine: node\n" +
		"  operation: stop\n" +
		"  saved state: frozen\n" +
		"  possible runtime state: running\n" +
		"  hint: run 'vm inspect node' before retrying"
	if err.Error() != want {
		t.Fatalf("Stop error = %q, want %q", err, want)
	}
	if got := join(runtime.commands); got != "unfreeze,stop" {
		t.Fatalf("commands = %q, want %q", got, "unfreeze,stop")
	}
}
