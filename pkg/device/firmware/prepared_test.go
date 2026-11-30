// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package firmware

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"
)

func TestPreparedUploadOwnershipAndLifetime(t *testing.T) {
	temp := t.TempDir()
	t.Setenv("TMPDIR", temp)
	data := []byte("verified payload")
	m := image(data)
	p, err := Prepare(t.Context(), m, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	files, err := os.ReadDir(temp)
	if err != nil || len(files) != 0 {
		t.Fatal("upload file remains linked", files, err)
	}
	info, err := p.file.Stat()
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	m.Components[0].SHA256 = digest([]byte("changed"))
	s, closeStore := openStore(t, t.TempDir())
	defer closeStore()
	pending, err := s.StagePrepared(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if pending.Pending.Components[0].SHA256 != digest(data) {
		t.Fatal("caller changed verified manifest")
	}
	pending.Pending.Components[0].SHA256 = "changed returned snapshot"
	if _, err := s.StagePrepared(t.Context(), p); err != nil {
		t.Fatal("returned snapshot aliased prepared metadata", err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.StagePrepared(t.Context(), p); err == nil || err.Error() != "modeled firmware prepared upload is closed" {
		t.Fatal(err)
	}
	if _, err := s.StagePrepared(t.Context(), nil); err == nil || err.Error() != "modeled firmware stage requires a prepared upload" {
		t.Fatal(err)
	}
}
func TestPreparedUploadValidationAndBoardIdentity(t *testing.T) {
	data := []byte("verified payload")
	m := image(data)
	for _, payload := range [][]byte{data[:2], bytes.Repeat([]byte("x"), len(data))} {
		if p, err := Prepare(t.Context(), m, bytes.NewReader(payload)); err == nil {
			if closeErr := p.Close(); closeErr != nil {
				t.Fatal(closeErr)
			}
			t.Fatal("invalid upload accepted")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Prepare(ctx, m, bytes.NewReader(data)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := Prepare(t.Context(), m, bytes.NewReader(data[:2])); !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	p, err := Prepare(t.Context(), m, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	}()
	s, closeStore := openStore(t, t.TempDir())
	defer closeStore()
	s.PSID = "other-board"
	if _, err := s.StagePrepared(t.Context(), p); err == nil || err.Error() != "modeled firmware package PSID does not match the board" {
		t.Fatal(err)
	}
}
