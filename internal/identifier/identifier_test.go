// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package identifier

import (
	"encoding/base64"
	"errors"
	"regexp"
	"strconv"
	"testing"
)

func TestAvailableMachineName(t *testing.T) {
	words := regexp.MustCompile(`^[a-z]+_[a-z]+$`)
	var machines []Candidate
	distinct := make(map[string]bool)
	for i := range 16 {
		id := strconv.Itoa(i)
		name := AvailableMachineName(id, nil)
		if !words.MatchString(name) {
			t.Fatalf("generated name %q is not a pair of words", name)
		}
		distinct[name] = true
		machines = append(machines, Candidate{ID: id, Name: name})
	}
	if len(distinct) == 1 {
		t.Fatalf("all machine IDs produced the same name")
	}
	base := machines[0].Name
	machines = append(machines, Candidate{ID: "explicit", Name: base + "2"})
	if got := AvailableMachineName(machines[0].ID, machines); got != base+"3" {
		t.Fatalf("generated name %q, want %q", got, base+"3")
	}
}

func TestResolveDockerStylePrefix(t *testing.T) {
	candidates := []Candidate{
		{ID: "aa000000-0000-4000-8000-000000000000", Name: "one"},
		{ID: "ab000000-0000-4000-8000-000000000000", Name: "two"},
		{ID: "bb000000-0000-4000-8000-000000000000", Name: "three"},
		{ID: "cc000000-0000-4000-8000-000000000000", Name: "four"},
	}

	got, err := Resolve("b", candidates)
	if err != nil || got.Name != "three" {
		t.Fatalf("Resolve(b) = %#v, %v", got, err)
	}

	_, err = Resolve("a", candidates)
	var ambiguous *AmbiguousError
	if !errors.As(err, &ambiguous) {
		t.Fatalf("Resolve(a) error = %v, want AmbiguousError", err)
	}
	if len(ambiguous.Matches) != 2 {
		t.Fatalf("ambiguous matches = %d, want 2", len(ambiguous.Matches))
	}
}

func TestResolveExactNamePrecedesPrefix(t *testing.T) {
	candidates := []Candidate{
		{ID: "deadbeef-0000-4000-8000-000000000000", Name: "db"},
		{ID: "db000000-0000-4000-8000-000000000000", Name: "other"},
	}
	got, err := Resolve("db", candidates)
	if err != nil || got.Name != "db" {
		t.Fatalf("Resolve(db) = %#v, %v", got, err)
	}
}

func TestNewProducesDistinctUUIDs(t *testing.T) {
	a, err := New()
	if err != nil {
		t.Fatal(err)
	}
	b, err := New()
	if err != nil {
		t.Fatal(err)
	}
	if a == b || len(a) != 36 || len(b) != 36 {
		t.Fatalf("unexpected UUIDs %q and %q", a, b)
	}
}

func TestNewCompactProducesDistinctPathSafeIdentifiers(t *testing.T) {
	a, err := NewCompact()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewCompact()
	if err != nil {
		t.Fatal(err)
	}
	if a == b || len(a) != 22 || len(b) != 22 {
		t.Fatalf("unexpected compact identifiers %q and %q", a, b)
	}
	for _, value := range []string{a, b} {
		decoded, err := base64.RawURLEncoding.DecodeString(value)
		if err != nil || len(decoded) != 16 {
			t.Fatalf("compact identifier %q decoded to %d bytes with error %v", value, len(decoded), err)
		}
	}
}
