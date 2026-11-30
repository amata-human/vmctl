// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package egress

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/passt"
)

type fakeClient struct {
	readyTarget   string
	noReadyFile   bool
	listener      net.Listener
	starts, stops int
	fail          error
	failNext      error
}

func (f *fakeClient) Start(_ context.Context, c passt.Config) error {
	f.starts++
	if f.failNext != nil {
		err := f.failNext
		f.failNext = nil
		return err
	}
	if f.fail != nil {
		return f.fail
	}
	listener, err := net.Listen("unix", c.Socket)
	if err != nil {
		return err
	}
	f.listener = listener
	if f.readyTarget != "" {
		return os.Symlink(f.readyTarget, filepath.Join(filepath.Dir(c.Socket), "passt.pid"))
	}
	if f.noReadyFile {
		return nil
	}
	return os.WriteFile(filepath.Join(filepath.Dir(c.Socket), "passt.pid"), []byte(strconv.Itoa(os.Getpid())), 0600)
}
func (f *fakeClient) Stop(context.Context, string) error {
	f.stops++
	if f.listener != nil {
		err := f.listener.Close()
		f.listener = nil
		return err
	}
	return nil
}
func (f *fakeClient) Running(context.Context, string) (bool, error) { return f.listener != nil, nil }

func TestRuntimeSurvivesManagerRecreationAndStopsIdempotently(t *testing.T) {
	dir := t.TempDir()
	client := &fakeClient{}
	manager := &Manager{Client: client}
	forward := passt.Forward{Protocol: "tcp", ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80}
	if err := manager.Start(context.Background(), dir, []passt.Forward{forward}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Stop(context.Background(), dir); err != nil {
			t.Error(err)
		}
	})
	recreated := &Manager{Client: client}
	if managed, err := recreated.Managed(dir); err != nil || !managed {
		t.Fatalf("managed=%v error=%v", managed, err)
	}
	if present, err := recreated.Present(context.Background(), dir, forward); err != nil || !present {
		t.Fatalf("present=%v error=%v", present, err)
	}
	for i := 0; i < 2; i++ {
		if err := recreated.Stop(context.Background(), dir); err != nil {
			t.Fatal(err)
		}
	}
	want := "external network helper is stopped with a saved publication\n  runtime directory: " + dir
	if present, err := recreated.Present(context.Background(), dir, forward); present || err == nil || err.Error() != want {
		t.Fatalf("stopped publication present=%v error=%v", present, err)
	}
}

func TestFailedStartCleansServiceAndPreservesCause(t *testing.T) {
	cause := errors.New("start failure")
	client := &fakeClient{fail: cause}
	manager := &Manager{Client: client}
	if err := manager.Start(context.Background(), t.TempDir(), nil); !errors.Is(err, cause) {
		t.Fatalf("lost cause: %v", err)
	}
	if client.stops != 2 {
		t.Fatalf("expected stale and failed-start cleanup, got %d", client.stops)
	}
}

func TestLegacyRuntimeDoesNotTouchServices(t *testing.T) {
	client := &fakeClient{}
	manager := &Manager{Client: client}
	dir := t.TempDir()
	if managed, err := manager.Managed(dir); err != nil || managed {
		t.Fatalf("legacy managed=%v error=%v", managed, err)
	}
	if err := manager.Stop(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if client.stops != 0 {
		t.Fatal("legacy stop touched passt")
	}
}

func TestInvalidSavedConfigurationIsNotLegacy(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(dir+"/"+manifestName, []byte(`{"version":2}`), 0600); err != nil {
		t.Fatal(err)
	}
	manager := &Manager{Client: &fakeClient{}}
	if _, err := manager.Managed(dir); err == nil {
		t.Fatal("unknown configuration silently treated as legacy")
	}
}

func TestPublicationUpdateAndRollback(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	client := &fakeClient{}
	manager := &Manager{Client: client}
	if err := manager.Start(ctx, dir, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := manager.Stop(ctx, dir); err != nil {
			t.Error(err)
		}
	})
	forward := passt.Forward{Protocol: "tcp", ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80}
	if err := manager.Update(ctx, dir, forward, true); err != nil {
		t.Fatal(err)
	}
	if present, err := manager.Present(ctx, dir, forward); err != nil || !present {
		t.Fatalf("present=%v error=%v", present, err)
	}
	starts := client.starts
	if err := manager.Update(ctx, dir, forward, true); err != nil {
		t.Fatal(err)
	}
	if client.starts != starts {
		t.Fatal("idempotent publication interrupted connections")
	}
	cause := errors.New("replacement failed")
	client.failNext = cause
	if err := manager.Update(ctx, dir, forward, false); !errors.Is(err, cause) {
		t.Fatalf("lost update error: %v", err)
	}
	if present, err := manager.Present(ctx, dir, forward); err != nil || !present {
		t.Fatalf("rollback present=%v error=%v", present, err)
	}
	if err := manager.Update(ctx, dir, forward, false); err != nil {
		t.Fatal(err)
	}
	if present, err := manager.Present(ctx, dir, forward); err != nil || present {
		t.Fatalf("removed present=%v error=%v", present, err)
	}
}

func TestFailedPublishAndRollbackPreserveOldRulesForRecovery(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	client := &fakeClient{}
	manager := &Manager{Client: client}
	original := passt.Forward{Protocol: "tcp", ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80}
	added := passt.Forward{Protocol: "tcp", ListenAddress: "127.0.0.2", HostPort: 8080, GuestPort: 81}
	if err := manager.Start(ctx, dir, []passt.Forward{original}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Stop(context.Background(), dir); err != nil {
			t.Error(err)
		}
	})
	changeErr, rollbackErr := errors.New("replacement bind failed"), errors.New("restoring helper failed")
	client.failNext, client.fail = changeErr, rollbackErr
	if err := manager.Update(ctx, dir, added, true); !errors.Is(err, changeErr) || !errors.Is(err, rollbackErr) {
		t.Fatalf("update error = %v", err)
	}
	restarted := &Manager{Client: client}
	wantErr := "external network publications are awaiting recovery\n  runtime directory: " + dir
	if present, err := restarted.Present(ctx, dir, added); present || err == nil || err.Error() != wantErr {
		t.Fatalf("incomplete update present = %t, err = %v", present, err)
	}
	client.fail = nil
	if err := restarted.Ensure(ctx, dir, []passt.Forward{original}); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[passt.Forward]bool{original: true, added: false} {
		if present, err := restarted.Present(ctx, dir, f); err != nil || present != want {
			t.Fatalf("recovered forward %+v present = %t, err = %v, want %t", f, present, err, want)
		}
	}
}

func TestSocketAloneDoesNotConfirmPublishedPorts(t *testing.T) {
	client := &fakeClient{noReadyFile: true}
	manager := &Manager{Client: client}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := manager.Start(ctx, t.TempDir(), nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("premature readiness: %v", err)
	}
	if client.listener != nil || client.stops != 2 {
		t.Fatal("unready service was not cleaned up")
	}
}

func TestConfigurationFailureDiagnostic(t *testing.T) {
	cause := errors.New("expected version 1, got 2")
	err := failure("external network configuration version is unsupported", "/runtime/guest", cause)
	want := "external network configuration version is unsupported\n  runtime directory: /runtime/guest\n  system error: expected version 1, got 2"
	if err.Error() != want || !errors.Is(err, cause) {
		t.Fatalf("diagnostic=%q", err.Error())
	}
}

func TestManifestCannotEscapeRuntimeDirectory(t *testing.T) {
	directory := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"version":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(directory, manifestName)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := load(directory); err == nil {
		t.Fatal("read manifest through a symlink outside the runtime directory")
	}
}

func TestReadinessCannotEscapeRuntimeDirectory(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.pid")
	if err := os.WriteFile(outside, []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	client := &fakeClient{readyTarget: outside}
	manager := &Manager{Client: client}
	if err := manager.Start(context.Background(), t.TempDir(), nil); err == nil {
		t.Fatal("accepted readiness from outside the runtime directory")
	}
	if client.listener != nil {
		t.Fatal("failed start left helper running")
	}
}

func TestSaveReplacesManifestSymlinkWithoutChangingTarget(t *testing.T) {
	directory := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.json")
	const original = `{"version":99}`
	if err := os.WriteFile(outside, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(directory, manifestName)); err != nil {
		t.Fatal(err)
	}
	if err := save(directory, manifest{Version: 1}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(outside)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != original {
		t.Fatalf("outside file changed: %s", data)
	}
	saved, found, err := load(directory)
	if err != nil || !found || saved.Version != 1 {
		t.Fatalf("saved=%+v found=%v err=%v", saved, found, err)
	}
	info, err := os.Lstat(filepath.Join(directory, manifestName))
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
		t.Fatalf("manifest mode=%v", info.Mode())
	}
}

func TestEnsureRecoversTransportAfterManagerRestart(t *testing.T) {
	dir := t.TempDir()
	client := &fakeClient{}
	initial := &Manager{Client: client}
	forward := passt.Forward{Protocol: "tcp", ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80}
	if err := initial.Start(t.Context(), dir, []passt.Forward{forward}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Stop(context.Background(), dir); err != nil {
			t.Error(err)
		}
	})
	recreated := &Manager{Client: client}
	if err := recreated.Ensure(t.Context(), dir, []passt.Forward{forward}); err != nil {
		t.Fatal(err)
	}
	if client.starts != 1 {
		t.Fatal("healthy transport was restarted")
	}
	if err := client.Stop(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if err := recreated.Ensure(t.Context(), dir, []passt.Forward{forward}); err != nil {
		t.Fatal(err)
	}
	if client.starts != 2 {
		t.Fatal("lost transport was not restarted")
	}
	if present, err := recreated.Present(t.Context(), dir, forward); err != nil || !present {
		t.Fatalf("publication lost: present=%v error=%v", present, err)
	}
}

func TestEnsureUsesSavedMachinePublicationsAfterInterruptedUpdate(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	client := &fakeClient{}
	manager := &Manager{Client: client}
	retained := passt.Forward{ListenAddress: "127.0.0.1", Protocol: "tcp", HostPort: 5000, GuestPort: 80}
	uncommitted := passt.Forward{ListenAddress: "127.0.0.2", Protocol: "tcp", HostPort: 5000, GuestPort: 81}
	if err := manager.Start(ctx, dir, []passt.Forward{retained}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := client.Stop(context.Background(), dir); err != nil {
			t.Error(err)
		}
	})
	if err := manager.Update(ctx, dir, uncommitted, true); err != nil {
		t.Fatal(err)
	}
	restarted := &Manager{Client: client}
	if err := restarted.Ensure(ctx, dir, []passt.Forward{uncommitted, retained}); err != nil {
		t.Fatal(err)
	}
	if client.starts != 2 {
		t.Fatal("reordering the SQLite results restarted the transport")
	}
	// Runtime commit completed but the owning machine transaction never committed.
	if err := restarted.Ensure(ctx, dir, []passt.Forward{retained}); err != nil {
		t.Fatal(err)
	}
	for f, want := range map[passt.Forward]bool{retained: true, uncommitted: false} {
		if present, err := restarted.Present(ctx, dir, f); err != nil || present != want {
			t.Fatalf("after reconciliation, %+v present=%t, err=%v", f, present, err)
		}
	}
}

func TestEnsureDoesNotCreateLegacyTransport(t *testing.T) {
	client := &fakeClient{}
	manager := &Manager{Client: client}
	if err := manager.Ensure(t.Context(), t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	if client.starts != 0 {
		t.Fatal("legacy VM received a new transport")
	}
}
