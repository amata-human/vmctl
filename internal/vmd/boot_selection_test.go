// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/lifecycle"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func newBootSelectionBroker(t *testing.T) (*PowerBroker, *state.Store) {
	t.Helper()
	store := state.MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	machines := map[string]domain.Machine{
		"bmc": {ID: "bmc", Name: "bmc", VsockCID: 88, State: domain.MachineRunning},
		"target": {ID: "target", Name: "target", State: domain.MachineRunning,
			Runtime: &domain.Runtime{Generation: "original", Phase: domain.RuntimeRunning}},
		"other-bmc":    {ID: "other-bmc", Name: "other-bmc", VsockCID: 89, State: domain.MachineRunning},
		"other-target": {ID: "other-target", Name: "other-target", State: domain.MachineStopped},
	}
	for _, machine := range machines {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range [][2]string{{"bmc", "target"}, {"other-bmc", "other-target"}} {
		if err := store.ConfigurePowerBinding(t.Context(), pair[0], pair[1], time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	volume := domain.Volume{ID: "installer", Name: "installer", Type: domain.VolumeTypeMedia,
		Path: filepath.Join(store.Dir(), "volumes", "installer", "disk.raw"), SizeBytes: 4096, Phase: domain.VolumeReady,
		ContentSHA256: strings.Repeat("a", 64), OwnerBMCMachineID: "bmc", OwnerTargetID: "target", CreatedAt: time.Unix(1, 0)}
	if err := store.AddVolume(t.Context(), volume); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertMediaVolume(t.Context(), "bmc", "target", volume.ID); err != nil {
		t.Fatal(err)
	}
	return &PowerBroker{Registry: fixedStateRegistry{directories: []string{store.Dir()}}, Executor: &recordingPowerExecutor{machines: machines}}, store
}

func TestBootMediaVsockAuthenticatesAndReservesExactIdentity(t *testing.T) {
	broker, store := newBootSelectionBroker(t)
	service := &PowerService{Broker: broker}
	connection := &memoryPowerConnection{input: bytes.NewReader([]byte(`{"version":1,"operation":"set_boot_media","media_id":"installer"}`)), cid: 88}
	if err := service.handle(t.Context(), connection); err != nil {
		t.Fatal(err)
	}
	want := "{\"version\":1,\"selection\":{\"pending\":{\"boot_device\":\"media\",\"media_id\":\"installer\"}}}\n"
	if got := connection.output.String(); got != want {
		t.Fatalf("response = %q, want %q", got, want)
	}
	selected, err := broker.SetBootMedia(t.Context(), 88, "installer")
	if err != nil || selected.Pending.MediaID != "installer" {
		t.Fatalf("idempotent select = %+v, %v", selected, err)
	}
	if _, err := broker.SetBootMedia(t.Context(), 89, "installer"); err == nil || err.Error() != "BMC boot media is not inserted for this target\n  hint: list and insert an owned media ID before selecting it for boot" {
		t.Fatalf("wrong owner = %v", err)
	}
	if _, err := broker.SetBootMedia(t.Context(), 90, "installer"); err == nil {
		t.Fatal("unbound peer accepted")
	}
	for _, id := range []string{"install", "missing", "/host/installer.raw"} {
		if _, err := broker.SetBootMedia(t.Context(), 88, id); err == nil {
			t.Fatalf("accepted nonexact ID %q", id)
		}
	}
	machine, err := lifecycle.NewMachineService(store, nil, nil, nil, vmdconfig.Default()).RequestRestart(t.Context(), "target", true)
	if err != nil {
		t.Fatal(err)
	}
	if machine.BootIntent.Option.Media.MediaID != "installer" || machine.BootSetting == nil {
		t.Fatalf("reservation = %#v", machine)
	}
	if _, err := broker.SetBootDevice(t.Context(), 88, "network"); err != nil {
		t.Fatal(err)
	}
	status, err := broker.BootSelection(t.Context(), 88)
	if err != nil {
		t.Fatal(err)
	}
	if status.Pending.Device != "network" || status.Reserved == nil || status.Reserved.MediaID != "installer" {
		t.Fatalf("status = %+v", status)
	}
	if _, err := broker.SetBootDevice(t.Context(), 88, "disk"); err != nil {
		t.Fatal(err)
	}
	status, err = broker.BootSelection(t.Context(), 88)
	if err != nil || status.Pending.Device != "disk" || status.Reserved.MediaID != "installer" {
		t.Fatalf("clear affected reservation: %+v, %v", status, err)
	}
}

func TestBootMediaConflictsAndEjection(t *testing.T) {
	broker, store := newBootSelectionBroker(t)
	if _, err := broker.SetBootDevice(t.Context(), 88, "network"); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.SetBootMedia(t.Context(), 88, "installer"); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.SetBootDevice(t.Context(), 88, "network"); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.SetBootMedia(t.Context(), 88, "installer"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EjectMediaVolume(t.Context(), "bmc", "target", "installer"); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.SetBootMedia(t.Context(), 88, "installer"); err == nil {
		t.Fatal("ejected media accepted")
	}
	saved, err := store.Resolve(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootSetting == nil || saved.BootSetting.Option.Media == nil {
		t.Fatal("ejection silently lost pending intent")
	}
}

func TestBootSelectionDuringAcceptedBootPreservesReservation(t *testing.T) {
	broker, store := newBootSelectionBroker(t)
	// Future selection must not invoke runtime inspection/reconciliation.
	broker.Executor.(*recordingPowerExecutor).inspectErrors = map[string]error{"target": context.DeadlineExceeded}
	if _, err := store.Update(t.Context(), "target", func(machine *domain.Machine) error {
		machine.BootIntent = &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce,
			SettingID: "reserved", Option: domain.BootOption{Source: domain.BootNetwork}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	release, err := store.ClaimMachineOperation(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	selection, err := broker.SetBootMedia(ctx, 88, "installer")
	if err != nil {
		t.Fatal(err)
	}
	if selection.Pending.Device != domain.BootMedia || selection.Reserved == nil || selection.Reserved.Device != domain.BootNetwork {
		t.Fatalf("selection = %+v", selection)
	}
	saved, err := store.Resolve(ctx, "target")
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootIntent.ID != "accepted" || saved.BootIntent.SettingID != "reserved" || saved.BootSetting.ID == "reserved" {
		t.Fatalf("reservation changed: %+v", saved)
	}
}

func TestBootSelectionProtocolRejectsUnsupportedRequests(t *testing.T) {
	for _, request := range []string{
		`{"operation":"set_boot_media","media_id":"installer"}`,
		`{"version":2,"operation":"set_boot_media","media_id":"installer"}`,
		`{"version":1,"operation":"set_boot_media","media_id":"installer","action":"ForceRestart"}`,
		`{"version":1,"operation":"boot_selection","media_id":"installer"}`,
		`{"operation":"set_boot_device","boot_device":"disk","media_id":"installer"}`,
		`{"version":1,"operation":"set_boot_media","media_id":"installer","host_path":"/disk"}`,
	} {
		t.Run(request, func(t *testing.T) {
			connection := &memoryPowerConnection{input: bytes.NewReader([]byte(request)), cid: 88}
			service := &PowerService{Broker: fixedPowerBroker{}}
			if err := service.handle(t.Context(), connection); err == nil {
				t.Fatal("invalid request accepted")
			}
			var response powerResponse
			if err := json.Unmarshal(connection.output.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if response.Error == "" || response.Selection != nil {
				t.Fatalf("response = %+v", response)
			}
		})
	}
}

func TestBMCForceOffCanResolveUncertainMediaStart(t *testing.T) {
	broker, _ := newBootSelectionBroker(t)
	t.Cleanup(broker.StopWorkers)
	executor := broker.Executor.(*recordingPowerExecutor)
	executor.applied = make(chan string, 1)
	machine := executor.machines["target"]
	machine.State = domain.MachineStopped
	machine.Runtime.Phase = domain.RuntimeLaunching
	machine.BootIntent = &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}}
	executor.machines["target"] = machine
	state, err := broker.Apply(t.Context(), 88, "ForceOff")
	select {
	case action := <-executor.applied:
		if action != "target:ForceOff" {
			t.Fatalf("power action = %q", action)
		}
	case <-time.After(time.Second):
		t.Fatal("ForceOff worker did not apply the power action")
	}
	broker.StopWorkers()
	if err != nil || state != "on" || len(executor.actions) != 1 || executor.actions[0] != "target:ForceOff" {
		t.Fatalf("ForceOff = %q, %v; actions = %v", state, err, executor.actions)
	}
}

func TestOneTimeBootOptionProtocolUsesGenericSetting(t *testing.T) {
	broker, store := newBootSelectionBroker(t)
	for _, source := range []string{"network", "disk"} {
		connection := &memoryPowerConnection{input: bytes.NewReader([]byte(`{"version":1,"operation":"set_one_time_boot_option","one_time_boot_option":{"source":"` + source + `"}}`)), cid: 88}
		service := PowerService{Broker: broker}
		if err := service.handle(t.Context(), connection); err != nil {
			t.Fatal(err)
		}
		machine, err := store.Resolve(t.Context(), "target")
		if err != nil {
			t.Fatal(err)
		}
		if machine.BootSetting == nil || machine.BootSetting.ID == "" || machine.BootSetting.Lifetime != domain.BootOnce || machine.BootSetting.Option.Source != source {
			t.Fatalf("selection = %#v", machine.BootSetting)
		}
	}
	if _, err := broker.SetOneTimeBootOption(t.Context(), 88, oneTimeBootOption{Source: "http"}); err == nil {
		t.Fatal("accepted unsupported HTTP-specific selection")
	}
}

func TestPowerStateDistinguishesPendingBootFromObstruction(t *testing.T) {
	machine := domain.Machine{Name: "target", State: domain.MachineStopped, BootIntent: &domain.BootIntent{ID: "accepted", Option: domain.BootOption{Source: domain.BootNetwork}}}
	_, err := machinePowerState(machine)
	want := "accepted boot is pending recovery\n  machine: target\n  boot intent: accepted\n  boot source: network"
	if err == nil || err.Error() != want {
		t.Fatalf("pending diagnostic = %v", err)
	}
	machine.BootIntent.Obstruction = "legacy launch has no exact runtime generation"
	_, err = machinePowerState(machine)
	want = "accepted boot is obstructed\n  machine: target\n  boot intent: accepted\n  boot source: network\n  reason: legacy launch has no exact runtime generation"
	if err == nil || err.Error() != want {
		t.Fatalf("obstruction diagnostic = %v", err)
	}
}

func TestBMCOnCommitsIntentBeforeAcknowledgement(t *testing.T) {
	broker, store := newBootSelectionBroker(t)
	t.Cleanup(broker.StopWorkers)
	broker.RequestReconcile = func(string, vmdconfig.VMDConfig, string) {}
	if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
		m.State = domain.MachineStopped
		m.Runtime = nil
		m.BootSetting = testNetworkSetting(true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Apply(t.Context(), 88, "On"); err != nil {
		t.Fatal(err)
	}
	saved, err := store.Resolve(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	if saved.BootIntent == nil || saved.BootIntent.PowerOperationID == "" || saved.BootIntent.Option.Source != domain.BootNetwork || saved.BootSetting == nil || saved.Runtime != nil {
		t.Fatalf("acknowledged before durable reservation: %+v", saved)
	}
}

func TestBMCOnAcceptanceFailureFinalizesRequest(t *testing.T) {
	broker, store := newBootSelectionBroker(t)
	if _, err := store.Update(t.Context(), "target", func(m *domain.Machine) error {
		m.State = domain.MachineStopped
		m.Runtime = nil
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Apply(t.Context(), 88, "On"); err == nil {
		t.Fatal("missing reconciler accepted")
	}
	operation, err := store.LatestPowerOperation(t.Context(), "target")
	if err != nil {
		t.Fatal(err)
	}
	if operation.Status != domain.PowerOperationFailed {
		t.Fatalf("rejected request remains active: %+v", operation)
	}
}
