// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

//go:build recoverytest

package state

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
)

const (
	databaseAccessPathDirectory = "VM_RECOVERY_TEST_DATABASE_ACCESS_PATH_DIRECTORY"
	databaseAccessPathRole      = "VM_RECOVERY_TEST_DATABASE_ACCESS_PATH_ROLE"
)

// TestPowerCycledDatabaseReaderDoesNotCrashActiveWriter verifies that abruptly
// stopping a reader opened through a different process-local /proc/self/fd
// path cannot invalidate an active writer. The outer process
// contains the expected pre-fix SQLite crash so recovery test runs report a
// normal test failure instead of losing the whole runner.
func TestPowerCycledDatabaseReaderDoesNotCrashActiveWriter(t *testing.T) {
	if directory := os.Getenv(databaseAccessPathDirectory); directory != "" {
		switch role := os.Getenv(databaseAccessPathRole); role {
		case "victim":
			runDatabaseAccessPathVictim(t, directory)
		case "probe":
			runDatabaseAccessPathProbe(t, directory)
		default:
			t.Fatalf("database access-path helper role = %q, want victim or probe", role)
		}
		return
	}

	directory := t.TempDir()
	output, err, timedOut := runDatabaseAccessPathProcess(t, directory, "victim", 10*time.Second)
	if timedOut {
		t.Fatalf("active database writer did not finish after peer power cycle\n%s", summarizeDatabaseAccessPathOutput(output))
	}
	if err != nil {
		t.Fatalf("active database writer did not survive peer power cycle: %v\n%s", err, summarizeDatabaseAccessPathOutput(output))
	}
	assertDatabaseAccessPathIntegrity(t, directory)
}

func runDatabaseAccessPathVictim(t *testing.T, directory string) {
	t.Helper()
	store := MustNew(directory)
	machine := domain.Machine{
		ID: "9aadccef-936d-41a0-8f70-1200c0eece17", Name: "nico-local-dpu-2", State: domain.MachineRunning,
		Runtime: &domain.Runtime{
			Generation: "J32YLYGDxRXfSy4sPx3idw", Phase: domain.RuntimeRunning,
			PIDFile: "/run/user/1000/vm/9aadccef-936d-41a0-8f70-1200c0eece17/J32YLYGDxRXfSy4sPx3idw/qemu.pid",
			QMPPath: "/run/user/1000/vm/9aadccef-936d-41a0-8f70-1200c0eece17/J32YLYGDxRXfSy4sPx3idw/qmp.sock",
			LogPath: "/run/user/1000/vm/9aadccef-936d-41a0-8f70-1200c0eece17/J32YLYGDxRXfSy4sPx3idw/qemu.log",
			PID:     1623529, ProcessStartTime: 128118872, HostBootID: "b5601c4b-6f06-4eee-89fa-2fcc8274a894",
		},
	}
	if err := store.Add(t.Context(), machine); err != nil {
		t.Fatal(errors.Join(err, store.Close()))
	}

	transactionEntered := make(chan struct{})
	releaseTransaction := make(chan struct{})
	writeFinished := make(chan error, 1)
	go func() {
		_, err := store.Update(context.WithoutCancel(t.Context()), machine.ID, func(current *domain.Machine) error {
			close(transactionEntered)
			<-releaseTransaction
			current.Runtime.Phase = domain.RuntimeCleaning
			return nil
		})
		writeFinished <- err
	}()

	<-transactionEntered
	// The reader blocks against the active transaction. Its deadline simulates
	// power loss by killing the process without running SQLite cleanup.
	probeOutput, probeErr, probeTimedOut := runDatabaseAccessPathProcess(t, directory, "probe", 2*time.Second)
	close(releaseTransaction)
	writeErr := <-writeFinished
	if probeErr != nil && !probeTimedOut {
		t.Fatal(errors.Join(fmt.Errorf("run blocked database peer: %w; output: %s", probeErr, probeOutput), writeErr, store.Close()))
	}
	if !probeTimedOut && !strings.Contains(probeOutput, "database-read-complete") {
		t.Fatal(errors.Join(fmt.Errorf("database peer output = %q, want database-read-complete", probeOutput), writeErr, store.Close()))
	}
	if err := errors.Join(writeErr, store.Close()); err != nil {
		t.Fatal(err)
	}
}

func runDatabaseAccessPathProbe(t *testing.T, directory string) {
	t.Helper()
	padding := make([]*os.File, 0, 32)
	for range 32 {
		file, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		padding = append(padding, file)
	}
	directoryFile, err := os.Open(directory)
	if err != nil {
		t.Fatal(err)
	}
	accessPath := stateDatabaseAccessPath(directoryFile)
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(accessPath)+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM machines`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("peer worker machine count = %d, want 1", count)
	}
	if _, err := fmt.Fprintln(os.Stdout, "database-read-complete"); err != nil {
		t.Fatal(err)
	}
	// If the read does not block, still disappear without running SQLite
	// cleanup. Normally the parent kills this process while the read is blocked.
	os.Exit(0)
}

func runDatabaseAccessPathProcess(t *testing.T, directory, role string, timeout time.Duration) (string, error, bool) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		return "", err, false
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	command := exec.CommandContext(ctx, executable, "-test.run=^TestPowerCycledDatabaseReaderDoesNotCrashActiveWriter$") // #nosec G204 -- launches the current recovery-test binary as an independent SQLite worker
	directoryPrefix := databaseAccessPathDirectory + "="
	rolePrefix := databaseAccessPathRole + "="
	command.Env = make([]string, 0, len(os.Environ())+2)
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, directoryPrefix) && !strings.HasPrefix(entry, rolePrefix) {
			command.Env = append(command.Env, entry)
		}
	}
	command.Env = append(command.Env, directoryPrefix+directory, rolePrefix+role)
	output, err := command.CombinedOutput()
	return string(output), err, errors.Is(ctx.Err(), context.DeadlineExceeded)
}

func summarizeDatabaseAccessPathOutput(output string) string {
	const limit = 4 << 10
	if len(output) <= limit {
		return output
	}
	return output[:limit] + "\n... child crash output truncated"
}

func assertDatabaseAccessPathIntegrity(t *testing.T, directory string) {
	t.Helper()
	databasePath := filepath.Join(directory, databaseName)
	db, err := openDatabase(t.Context(), databasePath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Errorf("close integrity-check database: %v", err)
		}
	}()
	if err := verifyDatabaseIntegrity(t.Context(), db, databasePath); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(t.Context(), `PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Errorf("close foreign-key check: %v", err)
		}
	}()
	if rows.Next() {
		t.Fatal("foreign_key_check reported a violation")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
