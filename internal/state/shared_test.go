// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

func TestSharedStoresReuseStoreUntilLastRelease(t *testing.T) {
	stores := NewSharedStores()
	directory := t.TempDir()
	config := vmdconfig.Default()
	first, releaseFirst, err := stores.Open(directory, config)
	if err != nil {
		t.Fatal(err)
	}
	second, releaseSecond, err := stores.Open(directory, config)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("concurrent leases opened different Store instances")
	}
	if err := releaseFirst(); err != nil {
		t.Fatal(err)
	}
	if _, err := second.List(t.Context()); err != nil {
		t.Fatalf("remaining lease could not use Store: %v", err)
	}
	if err := releaseSecond(); err != nil {
		t.Fatal(err)
	}
	if second.directory == nil || second.db == nil {
		t.Fatal("last release closed daemon-owned Store")
	}
	if err := releaseSecond(); err != nil {
		t.Fatalf("release was not idempotent: %v", err)
	}
	if err := stores.Remove(directory); err != nil {
		t.Fatal(err)
	}
	if second.directory != nil || second.db != nil {
		t.Fatal("eviction did not close shared Store")
	}
}

func TestSharedStoresCloseRetainedStores(t *testing.T) {
	stores := NewSharedStores()
	first, releaseFirst, err := stores.Open(t.TempDir(), vmdconfig.Default())
	if err != nil {
		t.Fatal(err)
	}
	second, releaseSecond, err := stores.Open(t.TempDir(), vmdconfig.Default())
	if err != nil {
		t.Fatal(err)
	}
	if err := releaseFirst(); err != nil {
		t.Fatal(err)
	}
	if err := releaseSecond(); err != nil {
		t.Fatal(err)
	}
	if err := stores.Close(); err != nil {
		t.Fatal(err)
	}
	if first.directory != nil || second.directory != nil {
		t.Fatal("pool shutdown did not close retained Stores")
	}
}

func TestSharedStoresRejectConfigurationChangeWhileActive(t *testing.T) {
	stores := NewSharedStores()
	directory := t.TempDir()
	config := vmdconfig.Default()
	_, release, err := stores.Open(directory, config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := release(); err != nil {
			t.Error(err)
		}
	}()
	changed := config
	changed.DatabaseLockTimeout = 47 * time.Second
	if _, unexpectedRelease, err := stores.Open(directory, changed); err == nil {
		if unexpectedRelease != nil {
			if releaseErr := unexpectedRelease(); releaseErr != nil {
				t.Errorf("release unexpected store: %v", releaseErr)
			}
		}
		t.Fatal("Open() error = nil, want active configuration conflict")
	}
}
