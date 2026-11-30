// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package identifier

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

var (
	ErrNotFound  = errors.New("target not found")
	ErrAmbiguous = errors.New("target is ambiguous")
)

type Candidate struct {
	ID   string
	Name string
}

type AmbiguousError struct {
	Target  string
	Matches []Candidate
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%s: %q matches %d targets", ErrAmbiguous, e.Target, len(e.Matches))
}

func (e *AmbiguousError) Unwrap() error { return ErrAmbiguous }

func New() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate UUID: %w", err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

// NewCompact returns a path-safe 128-bit identifier without UUID punctuation
// or base64 padding. It is intended for internal identities that appear in
// length-constrained filesystem paths rather than as user-facing resource IDs.
func NewCompact() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("generate compact identifier: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func Resolve(target string, candidates []Candidate) (Candidate, error) {
	if target == "" {
		return Candidate{}, ErrNotFound
	}

	for _, candidate := range candidates {
		if candidate.Name == target || strings.EqualFold(candidate.ID, target) {
			return candidate, nil
		}
	}

	prefix := strings.ToLower(target)
	var matches []Candidate
	for _, candidate := range candidates {
		if strings.HasPrefix(strings.ToLower(candidate.ID), prefix) {
			matches = append(matches, candidate)
		}
	}

	switch len(matches) {
	case 0:
		return Candidate{}, fmt.Errorf("%w: %q", ErrNotFound, target)
	case 1:
		return matches[0], nil
	default:
		return Candidate{}, &AmbiguousError{Target: target, Matches: matches}
	}
}
