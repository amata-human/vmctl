// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestStoreUsesConfiguredDatabaseLockTimeout(t *testing.T) {
	directory := t.TempDir()
	initialized := MustNew(directory)
	if _, err := initialized.List(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := initialized.Close(); err != nil {
			t.Errorf("close initialized store: %v", err)
		}
	}()

	lock, err := os.OpenFile(filepath.Join(directory, lockName), os.O_RDWR, 0) // #nosec G304 -- test owns the temporary state directory
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := lock.Close(); err != nil {
			t.Errorf("close held lock: %v", err)
		}
	}()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
			t.Errorf("release held lock: %v", err)
		}
	}()

	config := vmdconfig.Default()
	config.DatabaseLockTimeout = 20 * time.Millisecond
	contender := MustNew(directory, config)
	defer func() {
		if err := contender.Close(); err != nil {
			t.Errorf("close contender store: %v", err)
		}
	}()
	_, err = contender.List(t.Context())
	want := "state database is busy\n" +
		"  expected path: " + filepath.Join(directory, lockName) + "\n" +
		"  configured timeout: 20ms\n" +
		"  hint: wait for the other vm operation to finish and retry"
	if err == nil || err.Error() != want {
		t.Fatalf("List() error = %q, want %q", err, want)
	}
}

func TestStoreReportsConfiguredStrictHostKeyChecking(t *testing.T) {
	if MustNew(t.TempDir()).StrictHostKeyChecking() {
		t.Fatal("default store enables strict host key checking")
	}
	config := vmdconfig.Default()
	config.StrictHostKeyChecking = true
	if !MustNew(t.TempDir(), config).StrictHostKeyChecking() {
		t.Fatal("store ignores the configured strict host key checking")
	}
}
