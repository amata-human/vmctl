// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func quotaStore(t *testing.T) *Store {
	t.Helper()
	s := MustNew(t.TempDir())
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	for i := 0; i < 9; i++ {
		for _, prefix := range []string{"bmc", "target"} {
			id := fmt.Sprintf("%s-%d", prefix, i)
			if err := s.Add(t.Context(), domain.Machine{ID: id, Name: id, State: domain.MachineStopped}); err != nil {
				t.Fatal(err)
			}
		}
	}
	for i := 0; i < 9; i++ {
		if err := s.ConfigurePowerBinding(t.Context(), fmt.Sprintf("bmc-%d", i), fmt.Sprintf("target-%d", i), time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
	}
	return s
}
func quotaVolume(id string, owner int, size int64) domain.Volume {
	return domain.Volume{
		ID: id, Name: id, Type: domain.VolumeTypeMedia, Path: "/unused/" + id, SizeBytes: size, Phase: domain.VolumeCreating,
		OwnerBMCMachineID: fmt.Sprintf("bmc-%d", owner), OwnerTargetID: fmt.Sprintf("target-%d", owner), ContentSHA256: strings.Repeat("a", 64), CreatedAt: time.Unix(1, 0),
	}
}
func TestMediaQuotaRejectsUnboundedReservations(t *testing.T) {
	for _, tc := range []struct {
		name   string
		count  int
		size   int64
		owners int
	}{
		{"owner bytes", 2, 4 << 30, 1}, {"owner objects", 8, 1, 1}, {"state bytes", 8, 4 << 30, 4}, {"state objects", 64, 1, 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := quotaStore(t)
			for i := 0; i < tc.count; i++ {
				v := quotaVolume(fmt.Sprintf("existing-%d", i), i%tc.owners, tc.size)
				if i%2 == 0 {
					v.Phase = domain.VolumeDeleting
				}
				if err := s.AddVolume(t.Context(), v); err != nil {
					t.Fatal(err)
				}
			}
			owner := 0
			if tc.owners > 1 {
				owner = 8
			}
			err := s.AddVolume(t.Context(), quotaVolume("excess", owner, 1))
			if err == nil || !diagnostic.IsCode(err, diagnostic.CodeConflict) {
				t.Fatalf("quota did not reject excess reservation: %v", err)
			}
			volumes, listErr := s.ListVolumes(t.Context())
			if listErr != nil || len(volumes) != tc.count {
				t.Fatalf("reservations = %d, %v", len(volumes), listErr)
			}
		})
	}
}
func TestMediaQuotaSerializesLastByte(t *testing.T) {
	s := quotaStore(t)
	if err := s.AddVolume(t.Context(), quotaVolume("existing", 0, (8<<30)-1)); err != nil {
		t.Fatal(err)
	}
	other, err := New(s.Dir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := other.Close(); err != nil {
			t.Error(err)
		}
	})
	start := make(chan struct{})
	results := make(chan error, 2)
	var workers sync.WaitGroup
	for i, store := range []*Store{s, other} {
		workers.Add(1)
		go func() {
			defer workers.Done()
			<-start
			results <- store.AddVolume(t.Context(), quotaVolume(fmt.Sprintf("concurrent-%d", i), 0, 1))
		}()
	}
	close(start)
	workers.Wait()
	close(results)
	accepted := 0
	for err := range results {
		if err == nil {
			accepted++
		} else if !diagnostic.IsCode(err, diagnostic.CodeConflict) {
			t.Fatal(err)
		}
	}
	if accepted != 1 {
		t.Fatalf("accepted %d concurrent last-byte reservations, want 1", accepted)
	}
}
func TestMediaQuotaReleasesAbortedReservation(t *testing.T) {
	s := quotaStore(t)
	v := quotaVolume("reserved", 0, 8<<30)
	if err := s.AddVolume(t.Context(), v); err != nil {
		t.Fatal(err)
	}
	if err := s.AbortMediaVolumeCreation(t.Context(), v.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddVolume(t.Context(), quotaVolume("replacement", 0, 8<<30)); err != nil {
		t.Fatal(err)
	}
}

func TestMediaQuotaDiagnostics(t *testing.T) {
	requested := quotaVolume("new", 0, 1)
	existing := quotaVolume("full", 0, 8<<30)
	err := validateMediaQuota("/state", requested, []domain.Volume{existing})
	const want = "virtual media quota would be exceeded\n  quota scope: BMC\n  state directory: /state\n  BMC machine: bmc-0\n  reserved bytes: 8589934592\n  requested bytes: 1\n  maximum bytes: 8589934592\n  hint: delete unused virtual media and retry the upload"
	if err == nil || err.Error() != want {
		t.Fatalf("quota error = %v, want %s", err, want)
	}
	requested.SizeBytes = 0
	err = validateMediaQuota("/state", requested, nil)
	const invalid = "virtual media size must be positive\n  requested bytes: 0"
	if err == nil || err.Error() != invalid {
		t.Fatalf("invalid size = %v, want %s", err, invalid)
	}
	requested.SizeBytes = 1
	existing.SizeBytes = -1
	err = validateMediaQuota("/state", requested, []domain.Volume{existing})
	const corrupt = "saved virtual media size is invalid\n  volume: full\n  saved bytes: -1"
	if err == nil || err.Error() != corrupt {
		t.Fatalf("corrupt size = %v, want %s", err, corrupt)
	}
}

func TestMediaQuotaPreservesOtherOwnersAndDataVolumes(t *testing.T) {
	s := quotaStore(t)
	if err := s.AddVolume(t.Context(), quotaVolume("full-owner", 0, 8<<30)); err != nil {
		t.Fatal(err)
	}
	if err := s.AddVolume(t.Context(), quotaVolume("other-owner", 1, 1)); err != nil {
		t.Fatal(err)
	}
	if err := s.AddVolume(t.Context(), domain.Volume{ID: "data", Name: "data", SizeBytes: 64 << 30, Phase: domain.VolumeCreating, CreatedAt: time.Unix(1, 0)}); err != nil {
		t.Fatal(err)
	}
	if err := s.AddVolume(t.Context(), quotaVolume("media-after-data", 1, 1)); err != nil {
		t.Fatal(err)
	}
}
