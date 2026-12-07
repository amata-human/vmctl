// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/acceleration"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/pressly/goose/v3"
)

func closeTestResource(t *testing.T, resource interface{ Close() error }) {
	t.Helper()
	if err := resource.Close(); err != nil {
		t.Error(err)
	}
}

func TestStoreListHonorsCanceledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := MustNew(t.TempDir()).List(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("List() error = %v, want context cancellation", err)
	}
}

func TestMissingMachineHintListsAllMachines(t *testing.T) {
	store := MustNew(t.TempDir())
	defer closeTestResource(t, store)
	const target = "missing"
	const want = "machine not found\n  requested machine: missing\n  hint: run 'vm ps -a' to see available machines"
	for _, tc := range []struct {
		name   string
		lookup func(context.Context, string) (domain.Machine, error)
	}{
		{"resolve", store.Resolve},
		{"exact ID", store.MachineByID},
		{"clone source", func(ctx context.Context, source string) (domain.Machine, error) {
			return store.Clone(ctx, source, domain.Machine{Name: "copy"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.lookup(t.Context(), target)
			if !errors.Is(err, identifier.ErrNotFound) || err.Error() != want {
				t.Fatalf("lookup error = %v, want %q with not-found cause", err, want)
			}
		})
	}
}

func TestLayerParentArtifactIsRetainedUntilLastChildIsRemoved(t *testing.T) {
	store := MustNew(t.TempDir())
	rootPath := filepath.Join(t.TempDir(), "root.qcow2")
	childPath := filepath.Join(t.TempDir(), "child.qcow2")
	if err := os.WriteFile(rootPath, []byte("root sectors"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(childPath, []byte("child sectors"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := store.PublishImage(t.Context(), domain.Image{
		ID: "root-version", Tag: "base", DiskPath: rootPath, Format: "qcow2", Arch: "x86_64",
		VirtualSizeBytes: 8 << 30, CreatedAt: time.Unix(1, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := store.PublishImage(t.Context(), domain.Image{
		ID: "child-version", Tag: "app", ParentHash: root.Hash, DiskPath: childPath,
		Format: "qcow2", Arch: "x86_64", VirtualSizeBytes: 12 << 30,
		CreatedAt: time.Unix(2, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	chain, err := store.ResolveImageChain(t.Context(), child)
	if err != nil || len(chain) != 2 || chain[0].Hash != root.Hash || chain[1].Hash != child.Hash {
		t.Fatalf("chain = %#v, %v", chain, err)
	}
	if _, err := store.RemoveImage(t.Context(), root.Tag); err != nil {
		t.Fatal(err)
	}
	pruned, err := store.PruneImageArtifacts(t.Context())
	if err != nil || len(pruned) != 0 {
		t.Fatalf("pruned referenced parent = %#v, %v", pruned, err)
	}
	artifacts, err := store.ListImageArtifacts(t.Context())
	if err != nil || len(artifacts) != 2 {
		t.Fatalf("retained artifacts = %#v, %v", artifacts, err)
	}
	if _, err := store.RemoveImage(t.Context(), child.Tag); err != nil {
		t.Fatal(err)
	}
	pruned, err = store.PruneImageArtifacts(t.Context())
	if err != nil || len(pruned) != 2 || pruned[0].Hash != child.Hash || pruned[1].Hash != root.Hash {
		t.Fatalf("pruned chain = %#v, %v", pruned, err)
	}
}

func TestNewReturnsPathResolutionFailure(t *testing.T) {
	cause := errors.New("working directory is unavailable")
	store, err := newStore("relative", func(string) (string, error) { return "", cause })
	if store != nil || !errors.Is(err, cause) {
		t.Fatalf("newStore() = %#v, %v; want path cause", store, err)
	}
}

func TestParseSudoOwnerReturnsMalformedIdentity(t *testing.T) {
	owner, ok, err := parseSudoOwner(0, "not-a-uid", "1000")
	if owner != (sudoOwner{}) || ok || err == nil {
		t.Fatalf("parseSudoOwner() = %#v, %t, %v; want malformed identity error", owner, ok, err)
	}
}

func TestStatePathTypeReturnsInspectionFailure(t *testing.T) {
	if _, _, err := statePathTypeAt(-1, "state.db"); err == nil {
		t.Fatal("statePathTypeAt() suppressed invalid descriptor error")
	}
}

func TestStoreLifecycleAndPersistence(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	machine := domain.Machine{ID: "bb000000-0000-4000-8000-000000000000", Name: "node", State: domain.MachineStopped, CreatedAt: time.Now()}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	got, err := MustNew(dir).Resolve(t.Context(), "b")
	if err != nil || got.Name != "node" {
		t.Fatalf("Resolve(b) = %#v, %v", got, err)
	}
	removed, err := store.Remove(t.Context(), "node")
	if err != nil || removed.ID != machine.ID {
		t.Fatalf("Remove(node) = %#v, %v", removed, err)
	}
	if machines, err := store.List(t.Context()); err != nil || len(machines) != 0 {
		t.Fatalf("List() = %#v, %v", machines, err)
	}
}

func TestStoreMachineByIDReadsOnlyAnExactCanonicalID(t *testing.T) {
	store := MustNew(t.TempDir())
	t.Cleanup(func() { closeTestResource(t, store) })
	machine := domain.Machine{
		ID: "bb000000-0000-4000-8000-000000000000", Name: "node", BoardType: domain.BlueFieldBMCBoard,
		State: domain.MachineStopped, CreatedAt: time.Now(), Env: map[string]string{"ROLE": "worker"},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	got, err := store.MachineByID(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.BoardType != machine.BoardType || got.ID != machine.ID || got.Name != machine.Name || got.Env["ROLE"] != "worker" {
		t.Fatalf("MachineByID() = %#v, want hydrated machine %#v", got, machine)
	}
	if _, err := store.MachineByID(t.Context(), machine.Name); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("MachineByID(name) error = %v, want exact-ID not found", err)
	}
	if _, err := store.MachineByID(t.Context(), machine.ID[:12]); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("MachineByID(prefix) error = %v, want exact-ID not found", err)
	}
}

func TestStoreUpdatePreservesMachineRowIdentity(t *testing.T) {
	store := MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "bb000000-0000-4000-8000-000000000000", Name: "node",
		State: domain.MachineStopped, CreatedAt: time.Now(),
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	db, err := store.database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE machine_extension (
machine_id TEXT PRIMARY KEY REFERENCES machines(id) ON DELETE RESTRICT,
value TEXT NOT NULL
)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO machine_extension (machine_id, value) VALUES (?, ?)`, machine.ID, "retained"); err != nil {
		t.Fatal(err)
	}

	updated, err := store.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
		current.State = domain.MachineRunning
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.State != domain.MachineRunning {
		t.Fatalf("updated state = %q, want %q", updated.State, domain.MachineRunning)
	}
	var extensionValue string
	if err := db.QueryRow(`SELECT value FROM machine_extension WHERE machine_id = ?`, machine.ID).Scan(&extensionValue); err != nil {
		t.Fatal(err)
	}
	if extensionValue != "retained" {
		t.Fatalf("extension value = %q, want retained", extensionValue)
	}
}

func TestStoreUpdateCommitsRestartIntentAndRuntimeTogether(t *testing.T) {
	store := MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "bb000000-0000-4000-8000-000000000000", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "original", Phase: domain.RuntimeRunning, Accelerator: acceleration.KVM,
			PIDFile: "/runtime/original/qemu.pid", QMPPath: "/runtime/original/qmp.sock",
		},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	_, err := store.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
		current.State = domain.MachineStopped
		current.Runtime = &domain.Runtime{
			Generation: "must-roll-back", Phase: domain.RuntimeLaunching, Accelerator: acceleration.KVM,
			PIDFile: "/runtime/must-roll-back/qemu.pid", QMPPath: "/runtime/must-roll-back/qmp.sock",
		}
		current.BootIntent = &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, Accelerator: acceleration.Policy("invalid")}
		return nil
	})
	if err == nil {
		t.Fatal("Update() with invalid restart intent succeeded")
	}
	unchanged, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if unchanged.State != domain.MachineRunning || unchanged.BootIntent != nil || unchanged.Runtime == nil ||
		unchanged.Runtime.Generation != "original" || unchanged.Runtime.Phase != domain.RuntimeRunning {
		t.Fatalf("failed restart transaction was partially committed: %#v", unchanged)
	}

	cleaning, err := store.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
		current.BootIntent = &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootDisk}, Force: true, Accelerator: acceleration.KVM}
		current.Runtime.Phase = domain.RuntimeCleaning
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if cleaning.BootIntent == nil || !cleaning.BootIntent.Force || cleaning.Runtime == nil || cleaning.Runtime.Phase != domain.RuntimeCleaning {
		t.Fatalf("restart shutdown transaction = %#v", cleaning)
	}

	pending, err := store.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
		current.State = domain.MachineStopped
		current.Runtime = &domain.Runtime{
			Generation: "replacement", Phase: domain.RuntimeLaunching, Accelerator: acceleration.KVM,
			PIDFile: "/runtime/replacement/qemu.pid", QMPPath: "/runtime/replacement/qmp.sock", BootID: "replacement-boot",
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if pending.BootIntent == nil || pending.State != domain.MachineStopped || pending.Runtime == nil ||
		pending.Runtime.Generation != "replacement" || pending.Runtime.Phase != domain.RuntimeLaunching {
		t.Fatalf("restart launch transaction = %#v", pending)
	}

	running, err := store.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
		current.State = domain.MachineRunning
		current.Runtime.Phase = domain.RuntimeRunning
		current.BootIntent = nil
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if running.BootIntent != nil || running.State != domain.MachineRunning || running.Runtime == nil ||
		running.Runtime.Generation != "replacement" || running.Runtime.Phase != domain.RuntimeRunning {
		t.Fatalf("restart completion transaction = %#v", running)
	}
}

func TestStoreUpdateRejectsMachineIDChange(t *testing.T) {
	store := MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "bb000000-0000-4000-8000-000000000000", Name: "node",
		State: domain.MachineStopped, CreatedAt: time.Now(),
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}

	_, err := store.Update(t.Context(), machine.ID, func(current *domain.Machine) error {
		current.ID = "cc000000-0000-4000-8000-000000000000"
		return nil
	})
	if !errors.Is(err, ErrMachineIDChanged) {
		t.Fatalf("Update() error = %v, want ErrMachineIDChanged", err)
	}
	got, resolveErr := store.Resolve(t.Context(), machine.ID)
	if resolveErr != nil {
		t.Fatal(resolveErr)
	}
	if got.ID != machine.ID {
		t.Fatalf("stored machine ID = %q, want %q", got.ID, machine.ID)
	}
}

func TestGuestEnvironmentPersists(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	machine := domain.Machine{
		ID: "aa000000-0000-4000-8000-000000000000", Name: "dhcp",
		ConfigDrivePath: "/state/machines/aa/config-drive.img",
		Env:             map[string]string{"DHCP_CIDR": "10.0.0.0/8", "EMPTY": ""},
		State:           domain.MachineStopped, CreatedAt: time.Now(),
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	got, err := MustNew(dir).Resolve(t.Context(), "dhcp")
	if err != nil {
		t.Fatal(err)
	}
	if got.ConfigDrivePath != machine.ConfigDrivePath || !reflect.DeepEqual(got.Env, machine.Env) {
		t.Fatalf("persisted guest environment = %#v, drive %q", got.Env, got.ConfigDrivePath)
	}
}

func TestPortPublicationsPersistAndReserveHostPort(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	publication := domain.PortPublication{ListenAddress: "127.0.0.1", HostPort: 8888, GuestPort: 80, Protocol: "tcp"}
	first := domain.Machine{ID: "aa000000-0000-4000-8000-000000000000", Name: "web", AllowEgress: true, Publications: []domain.PortPublication{publication}, State: domain.MachineStopped, CreatedAt: time.Now()}
	if err := store.Add(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	got, err := MustNew(dir).Resolve(t.Context(), "web")
	if err != nil || len(got.Publications) != 1 || got.Publications[0] != publication {
		t.Fatalf("persisted publications = %#v, %v", got.Publications, err)
	}
	second := domain.Machine{ID: "bb000000-0000-4000-8000-000000000000", Name: "other", AllowEgress: true, Publications: []domain.PortPublication{publication}, State: domain.MachineStopped, CreatedAt: time.Now()}
	if err := store.Add(t.Context(), second); err == nil || !strings.Contains(err.Error(), "already published") {
		t.Fatalf("duplicate host port error = %v", err)
	}
	if _, err := store.Remove(t.Context(), "web"); err == nil || !strings.Contains(err.Error(), "vm rm --force web") {
		t.Fatalf("remove published machine error = %v", err)
	}
}

// Seed the machine layout used before migration 67 added board_type.
func insertPreBoardMachine(t *testing.T, db *sql.DB, machine domain.Machine) {
	t.Helper()
	execMediaSQL(t, db, `INSERT INTO machines
(id,name,image,backing_image_hash,disk_path,arch,machine_type,cpu_model,
smbios_manufacturer,smbios_product,smbios_serial,nic_model,firmware,cpus,
memory_mib,allow_egress,boot_once_network,vsock_cid,ssh_user,state,created_at,
stack,config_drive_path)
VALUES (?,?,'','','','aarch64',?,'','','','','','',2,1024,?,0,0,'vm',?,
'2026-11-04T00:00:00Z','','')`, machine.ID, machine.Name, machine.MachineType, machine.AllowEgress, machine.State)
}

func TestUpgradePublishesUDPAlongsidePreexistingTCP(t *testing.T) {
	dir := t.TempDir()
	previous := openStoreAtMigrationVersion(t, dir, 64)
	tcp := domain.PortPublication{ListenAddress: "127.0.0.1", HostPort: 1053, GuestPort: 53, Protocol: "tcp"}
	machine := domain.Machine{ID: "dns-id", Name: "dns", AllowEgress: true, Publications: []domain.PortPublication{tcp}, State: domain.MachineStopped}
	insertPreBoardMachine(t, previous, machine)
	execMediaSQL(t, previous, `INSERT INTO machine_port_publications
(machine_id, listen_address, host_port, guest_port, protocol) VALUES (?, ?, ?, ?, ?)`,
		machine.ID, tcp.ListenAddress, tcp.HostPort, tcp.GuestPort, tcp.Protocol)
	if err := previous.Close(); err != nil {
		t.Fatal(err)
	}
	store := MustNew(dir)
	defer closeTestResource(t, store)
	udp := tcp
	udp.Protocol = "udp"
	specific := udp
	specific.ListenAddress = "127.0.0.2"
	specific.GuestPort = 5353
	v6 := udp
	v6.ListenAddress = "::1"
	_, err := store.Update(t.Context(), machine.ID, func(m *domain.Machine) error {
		m.Publications = append(m.Publications, udp, specific, v6)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.Resolve(t.Context(), machine.Name)
	if err != nil || !reflect.DeepEqual(got.Publications, []domain.PortPublication{tcp, udp, specific, v6}) {
		t.Fatalf("upgraded publications = %+v, %v", got.Publications, err)
	}
	wildcard := udp
	wildcard.ListenAddress = "0.0.0.0"
	second := domain.Machine{ID: "other-id", Name: "other", AllowEgress: true, Publications: []domain.PortPublication{wildcard}, State: domain.MachineStopped}
	const conflict = "host port is already published\n  host endpoint: 0.0.0.0:1053\n  existing machine: dns\n  existing guest port: 53\n  hint: choose another host port or remove the existing publication"
	if err := store.Add(t.Context(), second); err == nil || err.Error() != conflict {
		t.Fatalf("wildcard overlap = %v; want %q", err, conflict)
	}
}

func TestFreshStoreCreatesSecureSQLiteState(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	if machines, err := store.List(t.Context()); err != nil || len(machines) != 0 {
		t.Fatalf("List() = %#v, %v", machines, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{databaseName, lockName} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Fatalf("%s mode = %o, want owner-only", name, info.Mode().Perm())
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state.json stat error = %v, want not exist", err)
	}
}

func TestStoreRejectsSymlinkedStateFilesBeforeUsingTargets(t *testing.T) {
	for _, name := range []string{lockName, databaseName, databaseName + "-journal", databaseName + "-wal", databaseName + "-shm"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(t.TempDir(), "target")
			if err := os.WriteFile(target, []byte("not state"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(target, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
				t.Fatal(err)
			}

			_, err := MustNew(dir).List(t.Context())
			want := "state file has an unsafe type\n" +
				"  expected path: " + filepath.Join(dir, name) + "\n" +
				"  expected type: regular file\n" +
				"  found: symbolic link\n" +
				"  hint: inspect the state directory before retrying"
			if err == nil || err.Error() != want {
				t.Fatalf("List() error = %q, want %q", err, want)
			}
			info, statErr := os.Stat(target)
			if statErr != nil {
				t.Fatal(statErr)
			}
			if info.Mode().Perm() != 0o644 {
				t.Fatalf("target mode = %o, want 0644", info.Mode().Perm())
			}
		})
	}
}

func TestStoreRejectsSymlinkedStateDirectory(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "state")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	_, err := MustNew(link).List(t.Context())
	want := "state directory has an unsafe type\n" +
		"  expected path: " + link + "\n" +
		"  expected type: directory\n" +
		"  found: symbolic link\n" +
		"  hint: inspect the state directory before retrying"
	if err == nil || err.Error() != want {
		t.Fatalf("List() error = %q, want %q", err, want)
	}
	if _, statErr := os.Stat(filepath.Join(target, databaseName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("database target stat error = %v, want not exist", statErr)
	}
}

func TestDatabasePragmas(t *testing.T) {
	store := MustNew(t.TempDir())
	db, err := store.database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var journalMode string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		t.Fatal(err)
	}
	if journalMode != "delete" {
		t.Fatalf("journal_mode = %q, want delete", journalMode)
	}
	for name, want := range map[string]int{
		"busy_timeout": 5000,
		"foreign_keys": 1,
		"synchronous":  2,
	} {
		var got int
		if err := db.QueryRow(`PRAGMA ` + name).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("%s = %d, want %d", name, got, want)
		}
	}
}

func TestCompareAndSwapNetworkNamespacePID(t *testing.T) {
	store := MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmblab", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}

	identity := domain.ProcessIdentity{PID: 4242, StartTime: 77, HostBootID: "host-boot"}
	swapped, err := store.CompareAndSwapNetworkNamespacePID(t.Context(), network.ID, 0, 4242, identity)
	if err != nil || !swapped {
		t.Fatalf("initial namespace claim = %t, %v", swapped, err)
	}
	swapped, err = store.CompareAndSwapNetworkNamespacePID(t.Context(), network.ID, 0, 4343)
	if err != nil || swapped {
		t.Fatalf("stale namespace claim = %t, %v", swapped, err)
	}
	stored, err := store.ResolveNetwork(t.Context(), network.ID)
	if err != nil || stored.NamespacePID != 4242 || stored.NamespaceProcessStartTime != 77 || stored.NamespaceHostBootID != "host-boot" {
		t.Fatalf("network after stale claim = %#v, %v", stored, err)
	}
	cleared, err := store.CompareAndClearNetworkNamespaceIdentity(t.Context(), network.ID, domain.ProcessIdentity{PID: 4242, StartTime: 78, HostBootID: "host-boot"})
	if err != nil || cleared {
		t.Fatalf("reused namespace clear = %t, %v", cleared, err)
	}
	swapped, err = store.CompareAndSwapNetworkNamespacePID(t.Context(), network.ID, 4242, 4343)
	if err != nil || !swapped {
		t.Fatalf("matching namespace replacement = %t, %v", swapped, err)
	}
	if _, err := store.CompareAndSwapNetworkNamespacePID(t.Context(), "missing", 0, 1); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("missing network error = %v, want identifier.ErrNotFound", err)
	}
}

func TestCompareAndSwapMachineRuntimeIdentityRequiresSamePIDFile(t *testing.T) {
	store := MustNew(t.TempDir())
	machine := domain.Machine{ID: "machine-id", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{PIDFile: "/runtime/qemu.pid"}}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	identity := domain.ProcessIdentity{PID: 4242, StartTime: 88, HostBootID: "host-boot"}
	swapped, err := store.CompareAndSwapMachineRuntimeIdentity(t.Context(), machine.ID, machine.Runtime.Generation, "/runtime/other.pid", identity)
	if err != nil || swapped {
		t.Fatalf("stale identity update = %t, %v", swapped, err)
	}
	swapped, err = store.CompareAndSwapMachineRuntimeIdentity(t.Context(), machine.ID, machine.Runtime.Generation, machine.Runtime.PIDFile, identity)
	if err != nil || !swapped {
		t.Fatalf("matching identity update = %t, %v", swapped, err)
	}
	swapped, err = store.CompareAndSwapMachineRuntimeIdentity(t.Context(), machine.ID, machine.Runtime.Generation, machine.Runtime.PIDFile, domain.ProcessIdentity{PID: 4343, StartTime: 99, HostBootID: "new-host-boot"})
	if err != nil || swapped {
		t.Fatalf("complete identity overwrite = %t, %v", swapped, err)
	}
	stored, err := store.Resolve(t.Context(), machine.ID)
	if err != nil || stored.Runtime == nil || stored.Runtime.PID != identity.PID || stored.Runtime.ProcessStartTime != identity.StartTime || stored.Runtime.HostBootID != identity.HostBootID {
		t.Fatalf("stored runtime = %#v, %v", stored.Runtime, err)
	}
}

func TestPreparePendingRuntimeCleanupAtomicallyClaimsExactStoppedRuntime(t *testing.T) {
	store := MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineStopped,
		Runtime: &domain.Runtime{
			Generation: "runtime-generation", Phase: domain.RuntimeLaunching,
			PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock",
		},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	expected := RuntimeSnapshot{
		Generation: machine.Runtime.Generation, Phase: machine.Runtime.Phase,
		PIDFile: machine.Runtime.PIDFile,
	}
	identity := domain.ProcessIdentity{PID: 4242, StartTime: 88, HostBootID: "host-boot"}
	prepared, err := store.PreparePendingRuntimeCleanup(t.Context(), machine.ID, expected, identity)
	if err != nil || !prepared {
		t.Fatalf("prepare pending runtime cleanup = %t, %v", prepared, err)
	}
	stored, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.State != domain.MachineStopped || stored.Runtime == nil || stored.Runtime.Phase != domain.RuntimeCleaning ||
		stored.Runtime.PID != identity.PID || stored.Runtime.ProcessStartTime != identity.StartTime || stored.Runtime.HostBootID != identity.HostBootID {
		t.Fatalf("prepared pending runtime = %#v", stored)
	}
	prepared, err = store.PreparePendingRuntimeCleanup(t.Context(), machine.ID, expected, identity)
	if err != nil || prepared {
		t.Fatalf("stale pending runtime cleanup = %t, %v", prepared, err)
	}
}

func TestUpdateDebugLogsCommittedRuntimeIdentityReplacement(t *testing.T) {
	var output bytes.Buffer
	logger, err := logging.New(&output, logging.LevelDebug)
	if err != nil {
		t.Fatal(err)
	}
	ctx := logging.WithLogger(t.Context(), logger)
	store := MustNew(t.TempDir())
	t.Cleanup(func() { closeTestResource(t, store) })
	machine := domain.Machine{
		ID: "machine-id", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{PIDFile: "/runtime/qemu.pid", PID: 41, ProcessStartTime: 51, HostBootID: "host-boot"},
	}
	if err := store.Add(ctx, machine); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if _, err := store.Update(ctx, machine.ID, func(current *domain.Machine) error {
		current.Runtime.PID = 42
		current.Runtime.ProcessStartTime = 52
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"msg=\"machine runtime state committed\"", "machine_id=machine-id",
		"previous_pid=41", "previous_process_start_time=51", "current_pid=42", "current_process_start_time=52",
	} {
		if !strings.Contains(output.String(), want) {
			t.Fatalf("debug output missing %q: %s", want, output.String())
		}
	}
}

func TestSQLiteRoundTripsAllNestedState(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 8, 13, 12, 34, 56, 789, time.UTC)
	exitCode := 7
	registration := &domain.ProbeRegistration{Version: 1, Readiness: &domain.ProbeSpec{
		Provider: "ssh", User: "vm", Command: []string{"true"}, Timeout: domain.ProbeDuration(time.Second), Attempts: 2,
	}}
	override := &domain.ProbeOverride{Version: 1, HealthDisabled: true}
	wantMachine := domain.Machine{
		ID: "machine-id", Name: "node", Image: "demo/base", DiskPath: "/disk", Arch: "x86_64",
		MachineType: "q35", CPUModel: "host", SMBIOSManufacturer: "Nvidia", SMBIOSProduct: "BlueField-3 DPU", SMBIOSSerial: "MT020000010003", NICModel: "virtio-net-pci",
		Firmware: "/firmware", CPUs: 4, MemoryMiB: 2048, NICs: []domain.MachineNIC{
			{NetworkID: "network-id", NetworkName: "lab", MAC: "02:00:00:00:00:01", IP: "10.0.0.2/24"},
			{NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:02", IP: "10.1.0.2/24"},
		},
		AllowEgress: true, BootOnceNetwork: true, BootSetting: testNetworkSetting(true), VsockCID: 42, SSHUser: "vm",
		ImageProbes: registration, ProbeOverride: override, Probes: registration,
		ReadinessObservation: &domain.ProbeObservation{Kind: "readiness", Status: domain.ProbeHealthy, ObservedAt: now, BootID: "boot", ExitCode: &exitCode, Detail: "ready\nnow"},
		HealthObservation:    &domain.ProbeObservation{Kind: "health", Status: domain.ProbeUnhealthy, ObservedAt: now, BootID: "boot", Detail: "not ready"},
		State:                domain.MachineRunning,
		Runtime: &domain.Runtime{Accelerator: acceleration.TCG, PIDFile: "/pid", PID: 321, ProcessStartTime: 654, HostBootID: "host-boot", QMPPath: "/qmp", LogPath: "/log", NICs: []domain.RuntimeNIC{
			{NetworkID: "network-id", Tap: "tap0", NamespacePID: 123}, {NetworkID: "data-id", Tap: "tap1", NamespacePID: 456},
		}, BootID: "boot", GuestAgentPath: "/ga", SerialPath: "/serial", NamespacePID: 123, NetworkTopologyVersion: 1, StartedAt: now.Add(-time.Hour)},
		BootIntent: &domain.BootIntent{ID: "accepted", Lifetime: domain.BootOnce, Option: domain.BootOption{Source: domain.BootNetwork}, Force: true, Accelerator: acceleration.KVM},
		CreatedAt:  now, Stack: "demo",
	}
	wantNetwork := domain.Network{ID: "network-id", Name: "lab", Bridge: "vmbr0", MTU: 9000, NamespacePID: 123, NamespaceProcessStartTime: 456, NamespaceHostBootID: "host-boot", CreatedAt: now, Stack: "demo"}
	wantImage := domain.Image{ID: "image-id", Tag: "demo/base", DiskPath: "/base", Format: "qcow2", Arch: "x86_64", CPUModel: "max", CPUs: 2, MemoryMiB: 1024, BootOnceNetwork: true, SSHUser: "vm", Probes: registration, CreatedAt: now}
	store := MustNew(dir)
	if err := store.AddNetwork(t.Context(), wantNetwork); err != nil {
		t.Fatal(err)
	}
	if err := store.AddImage(t.Context(), wantImage); err != nil {
		t.Fatal(err)
	}
	wantImage, err := store.ResolveImage(t.Context(), wantImage.Tag)
	if err != nil {
		t.Fatal(err)
	}
	wantMachine.DesiredState = wantMachine.State
	wantMachine.BackingImageID = wantImage.ID
	wantMachine.BackingImageHash = wantImage.Hash
	if err := store.Add(t.Context(), wantMachine); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = MustNew(dir)
	gotMachine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	gotNetwork, err := store.ResolveNetwork(t.Context(), "lab")
	if err != nil {
		t.Fatal(err)
	}
	gotImage, err := store.ResolveImage(t.Context(), "demo/base")
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, gotMachine, wantMachine)
	if !reflect.DeepEqual(gotMachine.BootIntent, wantMachine.BootIntent) {
		t.Fatalf("restart intent = %#v, want %#v", gotMachine.BootIntent, wantMachine.BootIntent)
	}
	assertJSONEqual(t, gotNetwork, wantNetwork)
	assertJSONEqual(t, gotImage, wantImage)
}

func TestStoreRejectsFutureDatabaseSchema(t *testing.T) {
	dir := t.TempDir()
	store := MustNew(dir)
	if _, err := store.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	var currentVersion int
	if err := db.QueryRow(`SELECT max(version_id) FROM goose_db_version WHERE is_applied = 1`).Scan(&currentVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)`, currentVersion+1); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = MustNew(dir).List(t.Context())
	want := "state database schema is newer than this vm version\n" +
		"  source: " + filepath.Join(dir, databaseName) + "\n" +
		"  database version: " + strconv.Itoa(currentVersion+1) + "\n" +
		"  supported version: " + strconv.Itoa(currentVersion) + "\n" +
		"  hint: use a compatible newer vm version or restore the matching pre-migration backup while the daemon is stopped"
	if err == nil || err.Error() != want {
		t.Fatalf("List() error = %q, want %q", err, want)
	}
}

func TestFreshStoreRunsEmbeddedMigrations(t *testing.T) {
	store := MustNew(t.TempDir())
	db, err := store.database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRow(`SELECT max(version_id) FROM goose_db_version WHERE is_applied = 1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != latestSchemaVersion {
		t.Fatalf("migration version = %d, want %d", version, latestSchemaVersion)
	}
	for _, table := range []string{"machine_nics", "machine_runtime_nics", "machine_boot_settings", "machine_boot_intents", "network_exports", "network_links", "machine_port_publications", "machine_environment", "image_artifacts", "image_versions", "image_tags", "network_pairs", "network_pair_segments", "power_bindings", "power_operations", "stack_registrations", "volumes", "machine_volume_attachments", "media_volumes"} {
		var exists int
		if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists != 1 {
			t.Fatalf("migration did not create %s", table)
		}
	}
	var legacyDeployments int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'stack_deployments'`).Scan(&legacyDeployments); err != nil {
		t.Fatal(err)
	}
	if legacyDeployments != 0 {
		t.Fatal("fresh state retained stack deployment identity for network pairing")
	}
}

func TestMigrationReservesPendingNetworkBootForExistingRestart(t *testing.T) {
	directory := t.TempDir()
	database := openStoreAtMigrationVersion(t, directory, 31)
	machine := domain.Machine{
		ID: "machine-id", Name: "node", Arch: "x86_64", State: domain.MachineRunning, BootSetting: testNetworkSetting(true),
	}
	if _, err := database.ExecContext(t.Context(), `INSERT INTO machines (`+legacyMachineColumnsV48+`) VALUES (
?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		machine.ID, machine.Name, machine.Image, nil, machine.BackingImageHash,
		machine.DiskPath, machine.Arch, machine.MachineType, machine.CPUModel,
		machine.SMBIOSManufacturer, machine.SMBIOSProduct, machine.SMBIOSSerial,
		machine.NICModel, machine.Firmware, machine.CPUs, machine.MemoryMiB,
		boolInt(machine.AllowEgress), boolInt(machine.BootOnceNetwork), boolInt(testPendingNetwork(machine)),
		machine.VsockCID, machine.SSHUser, string(machine.State), formatTime(machine.CreatedAt), machine.Stack,
		machine.ConfigDrivePath, 8); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`INSERT INTO machine_restarts (machine_id, force, accelerator) VALUES (?, ?, ?)`,
		machine.ID, 1, acceleration.KVM); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	store := MustNew(directory)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	migrated, err := store.Resolve(t.Context(), machine.ID)
	if err != nil {
		t.Fatal(err)
	}
	if migrated.BootIntent == nil || !migrated.BootIntent.Force ||
		migrated.BootIntent.Accelerator != acceleration.KVM || migrated.BootIntent.Option.Source != domain.BootNetwork {
		t.Fatalf("migrated restart = %#v, want reserved network boot", migrated.BootIntent)
	}
	if migrated.DesiredState != domain.MachineRunning || migrated.LastReconciledAt != nil {
		t.Fatalf("migrated pending restart has desired state %q and last reconcile %v", migrated.DesiredState, migrated.LastReconciledAt)
	}
	if testPendingNetwork(migrated) {
		t.Fatal("migrated restart left its reserved network boot in the pending slot")
	}
}

func TestGooseUpgradesVersionEightAndDropsRetiredColumns(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	migrationFS, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), 8); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO image_artifacts (
hash, disk_path, format, arch, cpus, memory_mib, boot_once_network, ssh_user,
probes_json, size_bytes, content_digest, managed, identity_version
) VALUES ('sha256:artifact', '/disk', 'qcow2', 'x86_64', 2, 1024, 0, 'vm', NULL, 0, '', 0, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO image_versions (
id, name, version, hash, disk_path, format, arch, cpus, memory_mib,
boot_once_network, ssh_user, probes_json, size_bytes, content_digest, managed,
created_at, artifact_hash
) VALUES ('image-id', 'base', 1, 'image-id', '/disk', 'qcow2', 'x86_64', 2,
1024, 0, 'vm', NULL, 0, '', 0, '2026-08-15T00:00:00Z', 'sha256:artifact')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO image_tags VALUES ('base', 'image-id', '2026-08-15T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	image, err := MustNew(dir).ResolveImage(t.Context(), "base")
	if err != nil {
		t.Fatal(err)
	}
	if image.ID != "image-id" {
		t.Fatalf("upgraded image = %#v", image)
	}
	upgraded, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, upgraded)
	for _, table := range []string{"machines", "image_versions"} {
		var retiredColumns int
		if err := upgraded.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = 'profile' OR name LIKE 'profile_%'`, table).Scan(&retiredColumns); err != nil {
			t.Fatal(err)
		}
		if retiredColumns != 0 {
			t.Fatalf("%s retained %d retired columns", table, retiredColumns)
		}
	}
}

func TestNetworkPairRoundTrip(t *testing.T) {
	store := MustNew(t.TempDir())
	now := time.Now().UTC().Truncate(time.Second)
	network := domain.Network{ID: "bb000000-0000-4000-8000-000000000001", Name: "lab", Bridge: "vmbbb000000", MTU: 1300, CreatedAt: now}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	pair := domain.NetworkPair{
		ID: "bb000000-0000-4000-8000-000000000002", ProtocolVersion: 2, LocalNetworkID: network.ID,
		Role: domain.PairOfferer, PrivateKeyPath: "/secret", PublicKey: "public",
		LocalAddress: "fd00::/127", RemoteAddress: "fd00::1/127", ListenPort: 51820,
		AdvertisedEndpoint: "203.0.113.10:51820", WireGuardMTU: 1380, InterfaceName: "vmpbb000000",
		ExchangeState: domain.PairOfferPending, ApplyState: domain.PairNotApplied, OfferDigest: "digest",
		Segments:  []domain.PairSegment{{NetworkID: network.ID, NetworkName: "lab", SegmentID: "bb000000-0000-4000-8000-000000000003", VNI: 7700, Port: 4789, MTU: 1300}},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.AddNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	got, err := store.NetworkPairForNetwork(t.Context(), network.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != pair.ID || len(got.Segments) != 1 || got.Segments[0].NetworkName != "lab" {
		t.Fatalf("network pair = %#v", got)
	}
	got.RemoteNetworkID = "bb000000-0000-4000-8000-000000000004"
	got.RemoteNetworkName = "remote-lab"
	got.RemotePublicKey = "remote"
	got.ExchangeState = domain.PairConfigured
	if err := store.UpdateNetworkPair(t.Context(), got); err != nil {
		t.Fatal(err)
	}
	updated, err := store.NetworkPair(t.Context(), pair.ID[:8])
	if err != nil || updated.RemotePublicKey != "remote" || updated.ExchangeState != domain.PairConfigured {
		t.Fatalf("updated pair = %#v, %v", updated, err)
	}
	byNetworkName, err := store.NetworkPair(t.Context(), "lab")
	if err != nil || byNetworkName.ID != pair.ID {
		t.Fatalf("pair by local network name = %#v, %v", byNetworkName, err)
	}
}

func TestNetworkPairListDiagnosesInvalidSavedRow(t *testing.T) {
	store := MustNew(t.TempDir())
	now := time.Now().UTC().Truncate(time.Second)
	pair := domain.NetworkPair{
		ID: "bb000000-0000-4000-8000-000000000021", ProtocolVersion: 2,
		Role: domain.PairOfferer, PrivateKeyPath: "/secret", PublicKey: "public",
		LocalAddress: "fd00::/127", RemoteAddress: "fd00::1/127", ListenPort: 51820,
		WireGuardMTU: 1380, InterfaceName: "vmpbb0000021",
		ExchangeState: domain.PairOfferPending, ApplyState: domain.PairNotApplied,
		OfferDigest: "digest", CreatedAt: now, UpdatedAt: now,
	}
	if err := store.AddNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	db, err := store.database(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE network_pairs SET created_at = 'not-a-time' WHERE id = ?`, pair.ID); err != nil {
		t.Fatal(err)
	}
	_, err = store.ListNetworkPairs(t.Context())
	want := "saved state is invalid\n" +
		"  invalid field: database row\n" +
		"  hint: restore the state database from a valid backup"
	if err == nil || err.Error() != want {
		t.Fatalf("ListNetworkPairs() error = %q, want %q", err, want)
	}
}

func TestGooseMigratesSingleSegmentStackPairToNetworkPair(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	migrationFS, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), 9); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO networks (id, name, bridge, mtu, created_at, stack)
VALUES ('bb000000-0000-4000-8000-000000000031', 'fabric', 'vmbbb000003', 1300, '2026-08-15T00:00:00Z', 'site-a')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO stack_deployments (id, stack_name, source_identity, created_at)
VALUES ('bb000000-0000-4000-8000-000000000032', 'site-a', '/site-a/vm.yaml', '2026-08-15T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO stack_pairs (
id, local_deployment_id, role, private_key_path, public_key, local_address,
remote_address, listen_port, wireguard_mtu, interface_name, namespace_pid, state,
operation_state, offer_digest, created_at, updated_at)
VALUES ('bb000000-0000-4000-8000-000000000033',
'bb000000-0000-4000-8000-000000000032', 'offerer', '/secret', 'public',
'fd00::/127', 'fd00::1/127', 51820, 1380, 'vmpbb000003', 0, 'paired',
'ready', 'digest', '2026-08-15T00:00:00Z', '2026-08-15T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO stack_pair_segments
(pair_id, network_name, segment_id, vni, udp_port, mtu)
VALUES ('bb000000-0000-4000-8000-000000000033', 'fabric',
'bb000000-0000-4000-8000-000000000034', 7700, 4789, 1300)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	pairs, err := MustNew(dir).ListNetworkPairs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(pairs) != 1 || pairs[0].ProtocolVersion != 1 || pairs[0].LocalNetworkID != "bb000000-0000-4000-8000-000000000031" ||
		pairs[0].ExchangeState != domain.PairConfigured || pairs[0].ApplyState != domain.PairApplied ||
		len(pairs[0].Segments) != 1 || pairs[0].Segments[0].NetworkID != "bb000000-0000-4000-8000-000000000031" {
		t.Fatalf("migrated pair = %#v", pairs)
	}
}

func TestGooseRepairsDraftVersionTenNetworkPairState(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	migrationFS, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE network_pairs DROP COLUMN protocol_version`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO networks (id, name, bridge, mtu, created_at, stack)
VALUES ('bb000000-0000-4000-8000-000000000041', 'lab', 'vmbbb000004', 1300, '2026-08-17T00:00:00Z', '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO network_pairs (
id, local_network_id, remote_network_id, remote_network_name, role,
private_key_path, public_key, remote_public_key, local_address, remote_address,
listen_port, advertised_endpoint, remote_endpoint, persistent_keepalive,
wireguard_mtu, interface_name, namespace_pid, exchange_state, apply_state,
offer_digest, created_at, updated_at)
VALUES
('bb000000-0000-4000-8000-000000000042', NULL, NULL, '', 'offerer',
 '/legacy', 'legacy-public', NULL, 'fd00::/127', 'fd00::1/127', 51820, NULL,
 NULL, 0, 1380, 'vmpbb0000042', 0, 'configured', 'applied', 'legacy-digest',
 '2026-08-17T00:00:00Z', '2026-08-17T00:00:00Z'),
('bb000000-0000-4000-8000-000000000043',
 'bb000000-0000-4000-8000-000000000041',
 'bb000000-0000-4000-8000-000000000044', 'remote-lab', 'responder',
 '/network', 'network-public', 'remote-public', 'fd01::/127', 'fd01::1/127',
 0, NULL, '203.0.113.10:51820', 25, 1380, 'vmpbb0000043', 0, 'configured',
 'not-applied', 'network-digest', '2026-08-17T00:01:00Z',
 '2026-08-17T00:01:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO network_pair_segments
(pair_id, network_id, network_name, segment_id, vni, udp_port, mtu)
VALUES ('bb000000-0000-4000-8000-000000000043',
'bb000000-0000-4000-8000-000000000041', 'lab',
'bb000000-0000-4000-8000-000000000045', 7700, 4789, 1300)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	pairs, err := MustNew(dir).ListNetworkPairs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(pairs) != 2 || pairs[0].ProtocolVersion != 1 || pairs[1].ProtocolVersion != 2 {
		t.Fatalf("repaired network pair protocols = %#v", pairs)
	}
	db, err = openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, db)
	var version int
	if err := db.QueryRow(`SELECT max(version_id) FROM goose_db_version WHERE is_applied = 1`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != latestSchemaVersion {
		t.Fatalf("migration version = %d, want %d", version, latestSchemaVersion)
	}
}

func TestGooseUpgradesVersionElevenWithoutAdoptingSharedNamespace(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	defer closeTestResource(t, db)
	migrationFS, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := stateMigrationProvider(db, migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), networkPairProtocolMigrationVersion); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO networks
(id, name, bridge, mtu, created_at, stack)
VALUES ('network-id', 'lab', 'vmblab', 1500, '2026-08-17T00:00:00Z', '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := provider.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	var namespacePID int
	if err := db.QueryRow(`SELECT namespace_pid FROM networks WHERE id = 'network-id'`).Scan(&namespacePID); err != nil {
		t.Fatal(err)
	}
	if namespacePID != 0 {
		t.Fatalf("upgraded network namespace PID = %d, want unassigned", namespacePID)
	}
	var runtimeNICColumn int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('machine_runtime_nics') WHERE name = 'namespace_pid' AND dflt_value = '0'`).Scan(&runtimeNICColumn); err != nil {
		t.Fatal(err)
	}
	if runtimeNICColumn != 1 {
		t.Fatal("runtime NIC namespace column was not added with an unassigned default")
	}
}

func TestGooseUpgradesVersionTwoStateWithEmptyExports(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	migrationFS, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), 2); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO networks VALUES ('network-id', 'lab', 'vmbr0', 1500, '2026-08-14T00:00:00Z', '')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := MustNew(dir)
	exports, err := store.ListNetworkExports(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(exports) != 0 {
		t.Fatalf("exports after version 2 upgrade = %#v", exports)
	}
	if network, err := store.ResolveNetwork(t.Context(), "lab"); err != nil || network.ID != "network-id" {
		t.Fatalf("network after version 2 upgrade = %#v, %v", network, err)
	}
}

func TestGooseUpgradesVersionFourStateWithEmptyEnvironment(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	migrationFS, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), 4); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO machines VALUES (
'machine-id', 'node', '', '', 'x86_64', '', '', '', '', '', 1, 512,
'default', '', '', 0, 0, 3, 'vm', 'stopped', '2026-08-14T00:00:00Z', '')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	machine, err := MustNew(dir).Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if machine.ConfigDrivePath != "" || len(machine.Env) != 0 {
		t.Fatalf("version 4 environment = %#v, drive = %q", machine.Env, machine.ConfigDrivePath)
	}
}

func TestGooseUpgradesVersionFiveImagesAndPinsMachines(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	migrationFS, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), 5); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO images (
id, tag, disk_path, format, arch, cpus, memory_mib, boot_once_network, ssh_user, created_at
) VALUES ('legacy-image', 'base', '/legacy/base.qcow2', 'qcow2', 'x86_64', 2, 1024, 0, 'vm', '2026-08-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO machines (
id, name, image, disk_path, arch, profile, machine_type, cpu_model, nic_model,
firmware, cpus, memory_mib, network_name, mac, ip, allow_egress,
boot_once_network, vsock_cid, ssh_user, state, created_at, stack, config_drive_path
) VALUES ('legacy-machine', 'node', 'base', '/machines/node/disk.qcow2', 'x86_64',
'', '', '', '', '', 2, 1024, '', '', '', 0, 0, 3, 'vm', 'stopped',
'2026-08-14T00:00:00Z', '', '')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := MustNew(dir)
	image, err := store.ResolveImage(t.Context(), "base")
	if err != nil {
		t.Fatal(err)
	}
	machine, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if image.Version != 1 || image.Hash != "legacy-image" || image.Managed {
		t.Fatalf("migrated legacy image = %#v", image)
	}
	if machine.BackingImageID != image.ID || machine.BackingImageHash != image.Hash {
		t.Fatalf("migrated machine backing = %#v", machine)
	}
	guardErr := store.CheckImageBuild(t.Context(), "base")
	const wantGuard = "image cannot be built while a machine uses a legacy image\n  requested image: base\n  dependent machine: node\n  legacy image: base\n  legacy version: 1\n  legacy artifact: /legacy/base.qcow2\n  hint: destroy the machine before building the image"
	if guardErr == nil || guardErr.Error() != wantGuard {
		t.Fatalf("legacy rebuild guard error = %q, want %q", guardErr, wantGuard)
	}
}

func TestGooseUpgradesVersionSevenImagesToArtifacts(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	migrationFS, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, db, migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), 7); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO image_versions (
id, name, version, hash, disk_path, format, arch, cpus, memory_mib,
boot_once_network, ssh_user, size_bytes, content_digest, managed, created_at
) VALUES ('version-id', 'base', 1, 'sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
'/state/images/aa/disk.qcow2', 'qcow2', 'x86_64', 2, 1024, 0, 'vm', 4,
'sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb', 1,
'2026-08-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO image_tags VALUES ('base', 'version-id', '2026-08-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	image, err := MustNew(dir).ResolveImage(t.Context(), "base")
	if err != nil {
		t.Fatal(err)
	}
	if image.IdentityVersion != 1 || image.Hash != "sha256:"+strings.Repeat("a", 64) || image.DiskPath != "/state/images/aa/disk.qcow2" {
		t.Fatalf("migrated artifact = %#v", image)
	}
}

func TestGooseUpgradesVersionNineteenImageArtifactsForLayers(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	migrationFS, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := stateMigrationProvider(db, migrationFS)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provider.UpTo(t.Context(), 19); err != nil {
		t.Fatal(err)
	}
	hash := "sha256:" + strings.Repeat("a", 64)
	digest := "sha256:" + strings.Repeat("b", 64)
	if _, err := db.Exec(`INSERT INTO image_artifacts (
hash, disk_path, format, arch, cpus, memory_mib, boot_once_network, ssh_user,
probes_json, size_bytes, content_digest, managed, identity_version
) VALUES (?, '/state/images/a/disk.qcow2', 'qcow2', 'x86_64', 2, 1024, 0, 'vm', NULL, 4, ?, 1, 2)`, hash, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO image_versions (
id, name, version, hash, disk_path, format, arch, cpus, memory_mib,
boot_once_network, ssh_user, probes_json, size_bytes, content_digest, managed,
created_at, artifact_hash
) VALUES ('version-id', 'base', 1, 'version-id', '/state/images/a/disk.qcow2',
'qcow2', 'x86_64', 2, 1024, 0, 'vm', NULL, 4, ?, 1,
'2026-08-14T00:00:00Z', ?)`, digest, hash); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO image_tags VALUES ('base', 'version-id', '2026-08-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store := MustNew(dir)
	image, err := store.ResolveImage(t.Context(), "base")
	if err != nil {
		t.Fatal(err)
	}
	if image.Hash != hash || image.IdentityVersion != 2 || image.ParentHash != "" || image.VirtualSizeBytes != 0 {
		t.Fatalf("upgraded image = %#v", image)
	}
}

func TestNetworkExportLifecycleAndPersistence(t *testing.T) {
	store := MustNew(t.TempDir())
	now := time.Date(2026, 8, 14, 12, 0, 0, 0, time.UTC)
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500, CreatedAt: now}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	want := domain.NetworkExport{
		ID: "export-id", NetworkID: network.ID, HostInterface: "vmxexportid",
		NetworkInterface: "vmeexportid", HostMAC: "02:76:6d:00:00:01", MTU: 1500,
		DesiredState: domain.ExportHidden, OperationState: domain.ExportApplying,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.AddNetworkExport(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	want.DesiredState = domain.ExportVisible
	want.OperationState = domain.ExportReady
	want.UpdatedAt = now.Add(time.Second)
	if err := store.UpdateNetworkExport(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	got, err := store.NetworkExport(t.Context(), network.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, got, want)
	if err := store.RemoveNetworkExport(t.Context(), want.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.NetworkExport(t.Context(), network.ID); !errors.Is(err, identifier.ErrNotFound) {
		t.Fatalf("NetworkExport after removal error = %v, want not found", err)
	}
}

func TestNetworkExportIsUniquePerNetworkAndCascadesOnDestroy(t *testing.T) {
	store := MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	first := domain.NetworkExport{ID: "one", NetworkID: network.ID, HostInterface: "vmxone", NetworkInterface: "vmeone", HostMAC: "02:00:00:00:00:01", MTU: 1500, DesiredState: domain.ExportHidden, OperationState: domain.ExportReady}
	if err := store.AddNetworkExport(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	second := first
	second.ID, second.HostInterface, second.NetworkInterface, second.HostMAC = "two", "vmxtwo", "vmetwo", "02:00:00:00:00:02"
	if err := store.AddNetworkExport(t.Context(), second); err == nil {
		t.Fatal("second export for one network succeeded")
	}
	if _, err := store.RemoveNetwork(t.Context(), network.Name); err != nil {
		t.Fatal(err)
	}
	if exports, err := store.ListNetworkExports(t.Context()); err != nil || len(exports) != 0 {
		t.Fatalf("exports after network destroy = %#v, %v", exports, err)
	}
}

func TestNetworkLinkLifecycleUniquenessAndCascade(t *testing.T) {
	store := MustNew(t.TempDir())
	now := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500, CreatedAt: now}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	want := domain.NetworkLink{ID: "link-id", NetworkID: network.ID, ExternalInterface: "admin0", Bridge: "vmllink", MTU: 1500, DesiredState: domain.NetworkLinkPresent, OperationState: domain.NetworkLinkApplying, CreatedAt: now, UpdatedAt: now}
	if err := store.AddNetworkLink(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	want.OperationState = domain.NetworkLinkReady
	want.UpdatedAt = now.Add(time.Second)
	if err := store.UpdateNetworkLink(t.Context(), want); err != nil {
		t.Fatal(err)
	}
	got, err := store.NetworkLink(t.Context(), network.ID)
	if err != nil {
		t.Fatal(err)
	}
	assertJSONEqual(t, got, want)
	duplicate := want
	duplicate.ID, duplicate.Bridge = "other-id", "vmlother"
	if err := store.AddNetworkLink(t.Context(), duplicate); err == nil {
		t.Fatal("second link for one network succeeded")
	}
	if _, err := store.RemoveNetwork(t.Context(), network.ID); !errors.Is(err, ErrNetworkInUse) || !strings.Contains(err.Error(), "network link remove provisioning") {
		t.Fatalf("RemoveNetwork() error = %v", err)
	}
	if err := store.RemoveNetworkLink(t.Context(), want.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RemoveNetwork(t.Context(), network.ID); err != nil {
		t.Fatal(err)
	}
	if links, err := store.ListNetworkLinks(t.Context()); err != nil || len(links) != 0 {
		t.Fatalf("links after network destroy = %#v, %v", links, err)
	}
}

func TestVisibleNetworkExportBlocksNetworkDestroy(t *testing.T) {
	store := MustNew(t.TempDir())
	network := domain.Network{ID: "network-id", Name: "provisioning", Bridge: "vmbnetwork", MTU: 1500}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	export := domain.NetworkExport{ID: "export-id", NetworkID: network.ID, HostInterface: "vmxexport", NetworkInterface: "vmeexport", HostMAC: "02:00:00:00:00:01", MTU: 1500, DesiredState: domain.ExportVisible, OperationState: domain.ExportReady}
	if err := store.AddNetworkExport(t.Context(), export); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RemoveNetwork(t.Context(), network.Name); !errors.Is(err, ErrNetworkInUse) ||
		!strings.Contains(err.Error(), "sudo vm --state-dir") ||
		!strings.Contains(err.Error(), "network unexport provisioning") ||
		!strings.Contains(err.Error(), "then retry destruction") {
		t.Fatalf("RemoveNetwork error = %v, want visible export guidance", err)
	}
}

func TestGooseAdoptsLegacyVersionOneState(t *testing.T) {
	dir := t.TempDir()
	db, err := openDatabase(t.Context(), filepath.Join(dir, databaseName))
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := migrationFiles.ReadFile("migrations/00001_initial.sql")
	if err != nil {
		t.Fatal(err)
	}
	up := strings.Split(string(baseline), "-- +goose Down")[0]
	up = strings.Replace(up, "DROP TABLE IF EXISTS schema_migrations;", "", 1)
	if _, err := db.Exec(up); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO schema_migrations VALUES (1, '2026-08-14T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO networks VALUES ('network-id', 'lab', 'vmbr0', 1500, '2026-08-14T00:00:00Z', '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO machines VALUES (
'machine-id', 'node', '', '', 'x86_64', '', '', '', '', '', 1, 512,
'lab', '02:00:00:00:00:01', '10.0.0.2/24', 0, 0, 3, 'vm', 'stopped',
'2026-08-14T00:00:00Z', '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO machines VALUES (
'default-machine', 'default-node', '', '', 'x86_64', '', '', '', '', '', 1, 512,
'default', '02:00:00:00:00:02', '', 0, 0, 4, 'vm', 'stopped',
'2026-08-14T00:00:00Z', '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO machine_runtimes VALUES (
'machine-id', '/pid', '/qmp', '/log', 'tap0', 'boot', '', '', 123)`); err != nil {
		t.Fatal(err)
	}
	if err := initializeSchema(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	var networkID, mac, attachmentID string
	var slot int
	if err := db.QueryRow(`SELECT network_id, mac, attachment_id, slot FROM machine_nics WHERE machine_id = 'machine-id'`).Scan(&networkID, &mac, &attachmentID, &slot); err != nil {
		t.Fatal(err)
	}
	if networkID != "network-id" || mac != "02:00:00:00:00:01" || attachmentID != "network-id" || slot != 0 {
		t.Fatalf("migrated NIC = network %q MAC %q attachment %q slot %d", networkID, mac, attachmentID, slot)
	}
	var tap, accelerator, generation, runtimePhase string
	var runtimeNamespacePID int
	if err := db.QueryRow(`SELECT tap, namespace_pid FROM machine_runtime_nics WHERE machine_id = 'machine-id'`).Scan(&tap, &runtimeNamespacePID); err != nil {
		t.Fatal(err)
	}
	if tap != "tap0" || runtimeNamespacePID != 0 {
		t.Fatalf("migrated runtime NIC = tap %q namespace %d", tap, runtimeNamespacePID)
	}
	var topologyVersion int
	if err := db.QueryRow(`SELECT network_topology_version, accelerator, generation, phase FROM machine_runtimes WHERE machine_id = 'machine-id'`).Scan(&topologyVersion, &accelerator, &generation, &runtimePhase); err != nil {
		t.Fatal(err)
	}
	if topologyVersion != 0 || accelerator != "auto" || generation != domain.LegacyRuntimeGeneration || runtimePhase != string(domain.RuntimeLaunching) {
		t.Fatal("legacy runtime changed")
	}
	var defaultNetworkID string
	if err := db.QueryRow(`SELECT network_id FROM machine_nics WHERE machine_id = 'default-machine'`).Scan(&defaultNetworkID); err != nil {
		t.Fatal(err)
	}
	if defaultNetworkID == "" {
		t.Fatal("legacy default NIC did not receive a canonical network ID")
	}
	networks, err := listNetworks(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if len(networks) != 2 || networks[1].Name != "default" && networks[0].Name != "default" {
		t.Fatalf("migrated networks = %#v", networks)
	}
	for _, network := range networks {
		if network.NamespacePID != 0 {
			t.Fatalf("legacy network %q adopted shared namespace PID %d", network.Name, network.NamespacePID)
		}
	}
	var legacy int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&legacy); err != nil {
		t.Fatal(err)
	}
	if legacy != 0 {
		t.Fatal("legacy migration table remains after Goose adoption")
	}
}

func TestMachineConstraintsRetainSentinelErrors(t *testing.T) {
	store := MustNew(t.TempDir())
	first := domain.Machine{ID: "one", Name: "one", NICs: []domain.MachineNIC{{NetworkName: "lab", MAC: "02:00:00:00:00:01"}}, VsockCID: 42, State: domain.MachineStopped}
	if err := store.Add(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		machine domain.Machine
		want    error
	}{
		{name: "name", machine: domain.Machine{ID: "two", Name: "one"}, want: ErrNameExists},
		{name: "cid", machine: domain.Machine{ID: "two", Name: "two", VsockCID: 42}, want: ErrCIDExists},
		{name: "mac", machine: domain.Machine{ID: "two", Name: "two", NICs: []domain.MachineNIC{{NetworkName: "lab", MAC: first.NICs[0].MAC}}}, want: ErrMACExists},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := store.Add(t.Context(), test.machine); !errors.Is(err, test.want) {
				t.Fatalf("Add() error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestConcurrentStoresSerializeDuplicateMachineNames(t *testing.T) {
	dir := t.TempDir()
	const count = 8
	// Initialize the schema and open each independent connection before racing
	// Add calls. Migration time under -race must not consume the lock timeout.
	stores := make([]*Store, count)
	for index := range stores {
		store := MustNew(dir)
		t.Cleanup(func() { closeTestResource(t, store) })
		if _, err := store.List(t.Context()); err != nil {
			t.Fatal(err)
		}
		stores[index] = store
	}
	errorsByWriter := make(chan error, count)
	var ready sync.WaitGroup
	ready.Add(count)
	start := make(chan struct{})
	for index := 0; index < count; index++ {
		go func(index int) {
			ready.Done()
			<-start
			errorsByWriter <- stores[index].Add(t.Context(), domain.Machine{ID: string(rune('a' + index)), Name: "node", State: domain.MachineStopped})
		}(index)
	}
	ready.Wait()
	close(start)
	var succeeded, duplicates int
	for index := 0; index < count; index++ {
		err := <-errorsByWriter
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrNameExists):
			duplicates++
		default:
			t.Errorf("concurrent Add error = %v", err)
		}
	}
	if succeeded != 1 || duplicates != count-1 {
		t.Fatalf("succeeded = %d, duplicates = %d", succeeded, duplicates)
	}
}

func TestConcurrentStoresSerializeReadsBehindWriteTransactions(t *testing.T) {
	dir := t.TempDir()
	writer := MustNew(dir)
	reader := MustNew(dir)
	t.Cleanup(func() { closeTestResource(t, reader) })
	t.Cleanup(func() { closeTestResource(t, writer) })
	for _, store := range []*Store{writer, reader} {
		if _, err := store.List(t.Context()); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	writeStarted := make(chan struct{})
	releaseWrite := make(chan struct{})
	writeDone := make(chan error, 1)
	go func() {
		writeDone <- writer.write(ctx, "hold test write transaction", func(*sql.Conn) error {
			close(writeStarted)
			select {
			case <-releaseWrite:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()

	select {
	case <-writeStarted:
	case <-ctx.Done():
		t.Fatalf("write transaction did not start: %v", ctx.Err())
	}
	readDone := make(chan error, 1)
	go func() {
		_, err := reader.List(ctx)
		readDone <- err
	}()
	select {
	case err := <-readDone:
		t.Fatalf("read completed while another store held the state lock: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(releaseWrite)
	if err := <-writeDone; err != nil {
		t.Fatalf("write transaction failed: %v", err)
	}
	if err := <-readDone; err != nil {
		t.Fatalf("read after write transaction failed: %v", err)
	}
}

func assertJSONEqual(t *testing.T, got, want any) {
	t.Helper()
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("round trip mismatch:\n got %s\nwant %s", gotJSON, wantJSON)
	}
}

func TestLoadInvalidatesObservationFromPriorBoot(t *testing.T) {
	store := MustNew(t.TempDir())
	observation := &domain.ProbeObservation{Kind: "health", Status: domain.ProbeHealthy, BootID: "old"}
	machine := domain.Machine{ID: "id", Name: "node", State: domain.MachineRunning, Runtime: &domain.Runtime{BootID: "new"}, HealthObservation: observation}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Resolve(t.Context(), "node")
	if err != nil {
		t.Fatal(err)
	}
	if loaded.HealthObservation != nil {
		t.Fatalf("stale observation survived: %#v", loaded.HealthObservation)
	}
}

func TestRegisterMachineAssignsAvailableNameAtCommit(t *testing.T) {
	store := MustNew(t.TempDir())
	defer closeTestResource(t, store)
	machine := domain.Machine{ID: "new-id", State: domain.MachineStopped}
	if err := store.ValidateMachineRegistration(t.Context(), machine); err != nil {
		t.Fatal(err)
	}

	// An explicit registration can take the candidate after preflight. Also
	// occupy the first suffix to exercise more than a single collision.
	base := identifier.AvailableMachineName(machine.ID, nil)
	for _, name := range []string{base, base + "2"} {
		if err := store.Add(t.Context(), domain.Machine{ID: "owner-" + name, Name: name, State: domain.MachineStopped}); err != nil {
			t.Fatal(err)
		}
	}
	created, err := store.RegisterMachine(t.Context(), machine)
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != base+"3" || !strings.Contains(base, "_") {
		t.Fatalf("assigned name %q, base %q", created.Name, base)
	}
	saved, err := store.Resolve(t.Context(), created.Name)
	if err != nil || saved.ID != machine.ID || saved.Name != created.Name {
		t.Fatalf("resolve(%q) = %q, %q, %v", created.Name, saved.ID, saved.Name, err)
	}
}

func TestStoreRejectsDuplicateNames(t *testing.T) {
	store := MustNew(t.TempDir())
	if err := store.Add(t.Context(), domain.Machine{ID: "1", Name: "node"}); err != nil {
		t.Fatal(err)
	}
	err := store.Add(t.Context(), domain.Machine{ID: "2", Name: "node"})
	if !errors.Is(err, ErrNameExists) {
		t.Fatalf("Add duplicate error = %v", err)
	}
}

func TestStorePreservesAmbiguousMatches(t *testing.T) {
	store := MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "aa000000-0000-4000-8000-000000000000", Name: "one"},
		{ID: "ab000000-0000-4000-8000-000000000000", Name: "two"},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	_, err := store.Resolve(t.Context(), "a")
	var ambiguous *identifier.AmbiguousError
	if !errors.As(err, &ambiguous) || len(ambiguous.Matches) != 2 {
		t.Fatalf("Resolve(a) error = %#v", err)
	}
}

func TestCloneCopiesDefinitionWithNewIdentity(t *testing.T) {
	last := time.Now()
	store := MustNew(t.TempDir())
	source := domain.Machine{
		ID: "aa000000-0000-4000-8000-000000000000", Name: "source", Image: "ubuntu", CPUs: 4, State: domain.MachineStopped, DesiredState: domain.MachineRunning, LastReconciledAt: &last,
		ConfigDrivePath: "/machines/source/config-drive.img", Env: map[string]string{"ROLE": "worker"}, BootOnceNetwork: true, BootSetting: testNetworkSetting(true),
		NICs: []domain.MachineNIC{
			{NetworkID: "admin-id", NetworkName: "admin", MAC: "02:00:00:00:00:11", IP: "10.0.0.2/24"},
			{NetworkID: "data-id", NetworkName: "data", MAC: "02:00:00:00:00:12", IP: "10.1.0.2/24"},
		},
	}
	if err := store.Add(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	clone, err := store.Clone(t.Context(), "aa", domain.Machine{
		ID: "bb000000-0000-4000-8000-000000000000", Name: "copy",
		ConfigDrivePath: "/machines/copy/config-drive.img", CreatedAt: time.Now(),
	})

	if err != nil {
		t.Fatal(err)
	}
	saved, err := store.Resolve(t.Context(), clone.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []domain.Machine{clone, saved} {
		if m.DesiredState != domain.MachineStopped || m.LastReconciledAt != nil {
			t.Fatalf("clone inherited reconcile state: %#v", m)
		}
	}
	if clone.Image != "ubuntu" || clone.CPUs != 4 || clone.State != domain.MachineStopped || clone.Name != "copy" {
		t.Fatalf("unexpected clone: %#v", clone)
	}
	if len(clone.NICs) != 2 || clone.NICs[0].IP != source.NICs[0].IP || clone.NICs[0].MAC == source.NICs[0].MAC || clone.NICs[1].MAC == source.NICs[1].MAC {
		t.Fatalf("clone NIC identities = %#v", clone.NICs)
	}
	if clone.ConfigDrivePath != "/machines/copy/config-drive.img" || clone.Env["ROLE"] != "worker" {
		t.Fatalf("clone guest environment = %#v, drive = %q", clone.Env, clone.ConfigDrivePath)
	}
	if testPendingNetwork(clone) {
		t.Fatal("clone inherited the source machine's pending BMC network boot")
	}
	if !clone.BootOnceNetwork {
		t.Fatal("cloning changed the source image's immutable boot preference")
	}
}

func TestCloneClearsSourceConfigDriveWhenGuestEnvironmentIsEmpty(t *testing.T) {
	store := MustNew(t.TempDir())
	source := domain.Machine{
		ID: "aa000000-0000-4000-8000-000000000000", Name: "source",
		ConfigDrivePath: "/machines/source/config-drive.img", State: domain.MachineStopped,
	}
	if err := store.Add(t.Context(), source); err != nil {
		t.Fatal(err)
	}
	clone, err := store.Clone(t.Context(), source.ID, domain.Machine{
		ID: "bb000000-0000-4000-8000-000000000000", Name: "copy", CreatedAt: time.Now(),
	})

	if err != nil {
		t.Fatal(err)
	}
	if clone.ConfigDrivePath != "" {
		t.Fatalf("clone config drive = %q, want empty", clone.ConfigDrivePath)
	}
}

func TestNetworkCannotBeRemovedWhileReferenced(t *testing.T) {
	store := MustNew(t.TempDir())
	network := domain.Network{ID: "aa000000-0000-4000-8000-000000000000", Name: "cluster", Bridge: "vmbaa", MTU: 9000}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{ID: "machine", Name: "node", NICs: []domain.MachineNIC{{NetworkID: network.ID, NetworkName: "cluster"}}, State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RemoveNetwork(t.Context(), "aa"); !errors.Is(err, ErrNetworkInUse) {
		t.Fatalf("RemoveNetwork error = %v, want ErrNetworkInUse", err)
	}
}

func TestNetworkCannotBeRemovedWhileOnlyRuntimeAttachmentReferencesIt(t *testing.T) {
	store := MustNew(t.TempDir())
	network := domain.Network{ID: "aa000000-0000-4000-8000-000000000000", Name: "cluster", Bridge: "vmbaa", MTU: 9000}
	if err := store.AddNetwork(t.Context(), network); err != nil {
		t.Fatal(err)
	}
	if err := store.Add(t.Context(), domain.Machine{
		ID: "machine", Name: "node", State: domain.MachineRunning,
		Runtime: &domain.Runtime{QMPPath: "/qmp", NICs: []domain.RuntimeNIC{{AttachmentID: "orphan", NetworkID: network.ID, Tap: "tap-orphan", Phase: domain.RuntimeNICPrepared}}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RemoveNetwork(t.Context(), network.ID); !errors.Is(err, ErrNetworkInUse) {
		t.Fatalf("RemoveNetwork error = %v, want runtime ErrNetworkInUse", err)
	}
}

func TestReconcileRuntimesOnlyClearsMatchingSnapshot(t *testing.T) {
	store := MustNew(t.TempDir())
	for _, machine := range []domain.Machine{
		{ID: "stale", Name: "stale", State: domain.MachineRunning, Runtime: &domain.Runtime{Phase: domain.RuntimeRunning, PIDFile: "/run/stale.pid", PID: 41, ProcessStartTime: 51, HostBootID: "host-boot"}},
		{ID: "restarted", Name: "restarted", State: domain.MachineRunning, Runtime: &domain.Runtime{Phase: domain.RuntimeRunning, PIDFile: "/run/new.pid", PID: 42, ProcessStartTime: 52, HostBootID: "host-boot"}},
		{ID: "reused", Name: "reused", State: domain.MachineRunning, Runtime: &domain.Runtime{Phase: domain.RuntimeRunning, PIDFile: "/run/reused.pid", PID: 43, ProcessStartTime: 53, HostBootID: "host-boot"}},
	} {
		if err := store.Add(t.Context(), machine); err != nil {
			t.Fatal(err)
		}
	}
	reconciled, err := store.ReconcileRuntimes(t.Context(), map[string]RuntimeSnapshot{
		"stale":     {Generation: domain.LegacyRuntimeGeneration, Phase: domain.RuntimeRunning, PIDFile: "/run/stale.pid", PID: 41, ProcessStartTime: 51, HostBootID: "host-boot"},
		"restarted": {Generation: domain.LegacyRuntimeGeneration, Phase: domain.RuntimeRunning, PIDFile: "/run/old.pid", PID: 42, ProcessStartTime: 52, HostBootID: "host-boot"},
		"reused":    {Generation: domain.LegacyRuntimeGeneration, Phase: domain.RuntimeRunning, PIDFile: "/run/reused.pid", PID: 43, ProcessStartTime: 52, HostBootID: "host-boot"},
	})

	if err != nil {
		t.Fatal(err)
	}
	if len(reconciled) != 1 || reconciled[0].ID != "stale" {
		t.Fatalf("reconciled = %#v", reconciled)
	}
	stale, err := store.Resolve(t.Context(), "stale")
	if err != nil || stale.State != domain.MachineStopped || stale.Runtime != nil {
		t.Fatalf("stale machine = %#v, %v", stale, err)
	}
	restarted, err := store.Resolve(t.Context(), "restarted")
	if err != nil || restarted.State != domain.MachineRunning || restarted.Runtime == nil {
		t.Fatalf("restarted machine = %#v, %v", restarted, err)
	}
	reused, err := store.Resolve(t.Context(), "reused")
	if err != nil || reused.State != domain.MachineRunning || reused.Runtime == nil || reused.Runtime.ProcessStartTime != 53 {
		t.Fatalf("reused machine = %#v, %v", reused, err)
	}
}

func TestReconcileRuntimesClearsMatchingPendingRuntime(t *testing.T) {
	store := MustNew(t.TempDir())
	machine := domain.Machine{
		ID: "pending", Name: "node", State: domain.MachineStopped,
		Runtime: &domain.Runtime{Phase: domain.RuntimeCleaning, PIDFile: "/run/pending.pid", QMPPath: "/run/pending.qmp"},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(err)
	}
	reconciled, err := store.ReconcileRuntimes(t.Context(), map[string]RuntimeSnapshot{
		machine.ID: {Generation: domain.LegacyRuntimeGeneration, Phase: domain.RuntimeCleaning, PIDFile: machine.Runtime.PIDFile},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(reconciled) != 1 || reconciled[0].ID != machine.ID {
		t.Fatalf("reconciled = %#v", reconciled)
	}
	current, err := store.Resolve(t.Context(), machine.ID)
	if err != nil || current.State != domain.MachineStopped || current.Runtime != nil {
		t.Fatalf("pending machine = %#v, %v", current, err)
	}
}

func TestUpgradeRecoversPreviouslyAcceptedForceOff(t *testing.T) {
	for _, version := range []int64{69, 70, 71, 72} {
		t.Run(fmt.Sprintf("from_%d", version), func(t *testing.T) {
			dir := t.TempDir()
			db := openStoreAtMigrationVersion(t, dir, version)
			for _, id := range []string{"host", "bmc"} {
				insertPreBoardMachine(t, db, domain.Machine{ID: id, Name: id, State: domain.MachineRunning})
			}
			execMediaSQL(t, db, `INSERT INTO power_operations (id,source_bmc_machine_id,target_machine_id,action,status,created_at,updated_at)
 VALUES ('pending','bmc','host','ForceOff','running','2026-12-04T00:00:00Z','2026-12-04T00:00:00Z')`)
			execMediaSQL(t, db, `INSERT INTO machine_boot_intents(machine_id,intent_id,selection_id,lifetime,option_json,force,accelerator) VALUES ('host','old','','once','{"source":"disk"}',1,'auto')`)
			execMediaSQL(t, db, `INSERT INTO machine_boot_intents(machine_id,intent_id,selection_id,lifetime,option_json,force,accelerator) VALUES ('bmc','keep','','once','{"source":"disk"}',1,'auto')`)
			if version >= 70 {
				// Reproduce the rows left by the original migration 70.
				execMediaSQL(t, db, `UPDATE machines SET desired_state='running'`)
				execMediaSQL(t, db, `UPDATE machines SET desired_state='stopped',force_stop_id='pending' WHERE id='host'`)
			}
			closeTestResource(t, db)
			store := MustNew(dir)
			defer closeTestResource(t, store)
			for _, id := range []string{"host", "bmc"} {
				m, err := store.MachineByID(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if id == "host" && (m.DesiredState != domain.MachineStopped || m.BootIntent != nil || m.ForceStopID != "pending" || m.State != domain.MachineRunning || m.LastReconciledAt != nil) {
					t.Fatalf("recovered force stop: %+v", m)
				}
				if id == "bmc" && (m.BootIntent == nil || m.ForceStopID != "" || m.DesiredState != domain.MachineRunning) {
					t.Fatalf("unrelated BMC changed: %+v", m)
				}
			}
		})
	}
}

func TestReconcileWakeAfterCommitAndStaleAck(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store := MustNew(dir)
	defer closeTestResource(t, store)
	var wakes []int64
	store.requestReconcile = func(id string) {
		revision, err := store.MachineDesiredRevision(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		wakes = append(wakes, revision)
	}
	if err := store.Add(ctx, domain.Machine{ID: "node", Name: "node", State: domain.MachineStopped}); err != nil {
		t.Fatal(err)
	}
	if len(wakes) != 1 {
		t.Fatalf("creation wakes = %v", wakes)
	}
	stale := wakes[0]
	rejected := errors.New("reject test transaction")
	err := store.write(ctx, "test rollback", func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(ctx, "UPDATE machines SET desired_state='running' WHERE id='node'"); err != nil {
			return err
		}
		return rejected
	})
	if !errors.Is(err, rejected) || len(wakes) != 1 {
		t.Fatalf("rollback: err=%v wakes=%v", err, wakes)
	}
	_, err = store.Update(ctx, "node", func(m *domain.Machine) error { m.DesiredState = domain.MachineRunning; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if len(wakes) != 2 || wakes[1] <= stale {
		t.Fatalf("committed revisions = %v", wakes)
	}
	wantConflict := fmt.Sprintf("machine observation was superseded before completion\n  machine: node\n  observed revision: %d\n  desired revision: %d\n  pending power intent: false", stale, wakes[1])
	if err := store.RecordMachineReconciled(ctx, "node", stale); err == nil || err.Error() != wantConflict {
		t.Fatalf("stale ACK = %v; want %s", err, wantConflict)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store = MustNew(dir)
	defer closeTestResource(t, store)
	check := func(wantAck int64, completed bool) {
		t.Helper()
		row, err := readStore(ctx, store, func(r sqlRunner) (int64, error) {
			var ack int64
			err := r.QueryRowContext(ctx, "SELECT reconciled_revision FROM machines WHERE id='node'").Scan(&ack)
			return ack, err
		})
		if err != nil {
			t.Fatal(err)
		}
		m, err := store.MachineByID(ctx, "node")
		if err != nil {
			t.Fatal(err)
		}
		if row != wantAck || (m.LastReconciledAt != nil) != completed {
			t.Fatalf("ack=%d completion=%v", row, m.LastReconciledAt)
		}
	}
	check(0, false)
	if err := store.RecordMachineReconciled(ctx, "node", wakes[1]); err != nil {
		t.Fatal(err)
	}
	check(wakes[1], true)
	if _, err := store.Update(ctx, "node", func(m *domain.Machine) error {
		m.State = domain.MachineRunning
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	m, err := store.MachineByID(ctx, "node")
	if err != nil {
		t.Fatal(err)
	}
	if m.LastObservedState != domain.MachineStopped || m.State != domain.MachineRunning {
		t.Fatalf("partial update overwrote completed observation: %+v", m)
	}
}
