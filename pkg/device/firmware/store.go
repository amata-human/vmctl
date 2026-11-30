// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package firmware models persistent board flash selection. Payloads are opaque
// data: this package never loads or executes vendor code.
package firmware

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

const MaxBytes int64 = 512 << 20
const maxState = 32 << 10

type Component struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Offset  int64  `json:"offset"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
}
type Manifest struct {
	SHA256     string      `json:"sha256"`
	Size       int64       `json:"size"`
	PSID       string      `json:"psid"`
	Version    string      `json:"version"`
	Components []Component `json:"components"`
}
type Snapshot struct {
	Schema  int       `json:"schema"`
	PSID    string    `json:"psid"`
	Phase   string    `json:"phase"`
	Active  *Manifest `json:"active"`
	Pending *Manifest `json:"pending"`
	Failure string    `json:"failure,omitempty"`
}

// Store uses one logical device's granted filesystem. Every process, including
// frontends and the BMC broker, coordinates through the same durable lock file.
type Store struct {
	FS   device.LockedFileSystem
	PSID string
}

func failure(summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "modeled firmware " + summary, Cause: cause}
}
func invalid(summary string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "modeled firmware " + summary}
}
func validDigest(value string) bool {
	return len(value) == 64 && strings.IndexFunc(value, func(r rune) bool { return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') }) < 0
}
func text(value string, max int) bool {
	return len(value) > 0 && len(value) <= max && strings.IndexFunc(value, func(r rune) bool { return r < 32 || r > 126 }) < 0
}
func (m Manifest) Validate() error {
	if !validDigest(m.SHA256) || m.Size < 1 || m.Size > MaxBytes || !text(m.PSID, 64) || !text(m.Version, 128) || len(m.Components) == 0 || len(m.Components) > 16 {
		return invalid("manifest has invalid digest, size, identity or component count")
	}
	names := map[string]bool{}
	for i, c := range m.Components {
		if !text(c.Name, 32) || !text(c.Version, 128) || !validDigest(c.SHA256) || names[c.Name] || c.Offset < 0 || c.Size <= 0 || c.Offset > m.Size || c.Size > m.Size-c.Offset {
			return invalid(fmt.Sprintf("component %d has invalid identity, digest or range", i))
		}
		names[c.Name] = true
		for _, other := range m.Components[:i] {
			if c.Offset < other.Offset+other.Size && other.Offset < c.Offset+c.Size {
				return invalid(fmt.Sprintf("component %s overlaps %s", c.Name, other.Name))
			}
		}
	}
	return nil
}

// Validate checks the bounded durable/wire snapshot without accessing payloads.
func (state Snapshot) Validate() error {
	if state.Schema != 1 || !text(state.PSID, 64) || len(state.Failure) > 256 {
		return invalid("snapshot schema, identity or failure size is invalid")
	}
	switch state.Phase {
	case "idle":
		if state.Active != nil || state.Pending != nil {
			return invalid("idle snapshot contains image selections")
		}
	case "pending":
		if state.Pending == nil {
			return invalid("pending snapshot has no image")
		}
	case "active":
		if state.Active == nil || state.Pending != nil {
			return invalid("active snapshot selection is invalid")
		}
	case "staging", "failed":
	default:
		return invalid("snapshot phase is unknown")
	}
	for _, m := range []*Manifest{state.Active, state.Pending} {
		if m == nil {
			continue
		}
		if err := m.Validate(); err != nil {
			return err
		}
		if !strings.EqualFold(m.PSID, state.PSID) {
			return invalid("snapshot component board identity does not match")
		}
	}
	return nil
}

func (s Store) lock(ctx context.Context, action func() error) error {
	if s.FS == nil || !text(s.PSID, 64) {
		return invalid("store requires a granted filesystem and board PSID")
	}
	return s.FS.WithLock(ctx, "firmware.lock", action)
}
func (s Store) load() (Snapshot, error) {
	f, err := s.FS.Open("firmware/state.json")
	if errors.Is(err, fs.ErrNotExist) {
		if _, statErr := fs.Stat(s.FS, "firmware"); !errors.Is(statErr, fs.ErrNotExist) {
			return Snapshot{}, failure("state is missing from initialized storage", errors.Join(err, statErr))
		}
		// Publish the directory only after its initial state is durable. A
		// failed attempt leaves only firmware.init, which is safe to rebuild
		// while holding firmware.lock. An established firmware directory
		// with missing state still fails closed above.
		const staging = "firmware.init"
		if err := s.FS.MkdirAll(staging, 0700); err != nil {
			return Snapshot{}, failure("storage cannot be initialized", err)
		}
		state := Snapshot{Schema: 1, PSID: s.PSID, Phase: "idle"}
		if err := s.saveAt(staging, state); err != nil {
			return Snapshot{}, err
		}
		if err := s.FS.Rename(staging, "firmware"); err != nil {
			return Snapshot{}, failure("storage cannot be published", err)
		}
		if err := s.FS.Sync("."); err != nil {
			return Snapshot{}, failure("storage directory cannot be persisted", err)
		}
		return state, nil
	}
	if err != nil {
		return Snapshot{}, failure("state cannot be opened", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(f, maxState+1))
	err = errors.Join(readErr, f.Close())
	if err != nil {
		return Snapshot{}, failure("state cannot be read", err)
	}
	if len(data) > maxState {
		return Snapshot{}, invalid("state exceeds its size bound")
	}
	var state Snapshot
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&state); err != nil {
		return Snapshot{}, failure("state is invalid", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return Snapshot{}, failure("state has trailing data", err)
	}
	if state.Schema != 1 || !strings.EqualFold(state.PSID, s.PSID) {
		return Snapshot{}, invalid("state schema or board identity does not match")
	}
	switch state.Phase {
	case "idle", "pending", "active", "failed", "staging":
	default:
		return Snapshot{}, invalid("state phase is unknown")
	}
	for _, m := range []*Manifest{state.Active, state.Pending} {
		if m == nil {
			continue
		}
		if err := m.Validate(); err != nil {
			return Snapshot{}, err
		}
		if !strings.EqualFold(m.PSID, s.PSID) {
			return Snapshot{}, invalid("component board identity does not match")
		}
	}
	if err := state.Validate(); err != nil {
		return Snapshot{}, err
	}
	// A previous initialization may have published the directory but failed
	// to sync its parent. Confirm durability before acknowledging a retry.
	if err := s.FS.Sync("."); err != nil {
		return Snapshot{}, failure("storage directory cannot be persisted", err)
	}
	return state, nil
}
func (s Store) save(state Snapshot) error {
	return s.saveAt("firmware", state)
}
func (s Store) saveAt(directory string, state Snapshot) (result error) {
	bytes, err := json.Marshal(state)
	if err != nil {
		return failure("state cannot be encoded", err)
	}
	file, err := s.FS.OpenFile(directory+"/state.next", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return failure("state cannot be staged", err)
	}
	n, writeErr := file.Write(bytes)
	if writeErr == nil && n != len(bytes) {
		writeErr = io.ErrShortWrite
	}
	err = errors.Join(writeErr, file.Sync(), file.Close())
	if err != nil {
		return failure("state cannot be saved", err)
	}
	if err := s.FS.Rename(directory+"/state.next", directory+"/state.json"); err != nil {
		return failure("state cannot be committed", err)
	}
	if err := s.FS.Sync(directory); err != nil {
		return failure("state commit durability is uncertain", err)
	}
	return nil
}
func (s Store) recover(state Snapshot) (Snapshot, error) {
	if state.Phase != "staging" {
		return state, nil
	}
	state.Phase = "failed"
	state.Failure = "interrupted package transfer; retry staging"
	if err := s.save(state); err != nil {
		return Snapshot{}, err
	}
	if err := s.remove("firmware/incoming"); err != nil {
		return Snapshot{}, err
	}
	return state, nil
}
func (s Store) collect(state Snapshot) error {
	entries, err := fs.ReadDir(s.FS, "firmware")
	if err != nil {
		return failure("retained payloads cannot be listed", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if len(name) != 68 || !strings.HasSuffix(name, ".pkg") || !validDigest(name[:64]) {
			continue
		}
		if state.Active != nil && name == state.Active.SHA256+".pkg" || state.Pending != nil && name == state.Pending.SHA256+".pkg" {
			continue
		}
		if err := s.remove("firmware/" + name); err != nil {
			return err
		}
	}
	return nil
}

func (s Store) remove(path string) error {
	if err := s.FS.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return failure("retired payload cannot be removed", err)
	}
	return nil
}
func blob(m *Manifest) string { return "firmware/" + m.SHA256 + ".pkg" }
func (s Store) verify(m *Manifest) (result error) {
	f, err := s.FS.OpenFile(blob(m), os.O_RDONLY, 0600)
	if err != nil {
		return failure("payload cannot be opened", err)
	}
	defer func() { result = errors.Join(result, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return failure("payload cannot be inspected", err)
	}
	if info.Size() != m.Size {
		return invalid("retained payload size does not match its manifest")
	}
	if err := verifyReader(f, m); err != nil {
		return err
	}
	return nil
}
func verifyReader(f io.ReaderAt, m *Manifest) error {
	hash := sha256.New()
	if _, err := io.Copy(hash, io.NewSectionReader(f, 0, m.Size)); err != nil {
		return failure("payload cannot be hashed", err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != m.SHA256 {
		return invalid("package SHA256 does not match retained bytes")
	}
	for _, c := range m.Components {
		hash.Reset()
		if _, err := io.Copy(hash, io.NewSectionReader(f, c.Offset, c.Size)); err != nil {
			return failure("component cannot be hashed", err)
		}
		if hex.EncodeToString(hash.Sum(nil)) != c.SHA256 {
			return invalid("component " + c.Name + " SHA256 does not match retained bytes")
		}
	}
	return nil
}

// Read recovers an interrupted transfer as failed. Verify checks active/pending
// payload hashes too; frontends use it at attach, not in register callbacks.
func (s Store) Read(ctx context.Context, verify bool) (state Snapshot, err error) {
	err = s.lock(ctx, func() error {
		var err error
		state, err = s.load()
		if err != nil {
			return err
		}
		state, err = s.recover(state)
		if err != nil {
			return err
		}
		if verify {
			for _, m := range []*Manifest{state.Active, state.Pending} {
				if m != nil {
					if err := s.verify(m); err != nil {
						return err
					}
				}
			}
		}
		return nil
	})
	return
}

// Stage acknowledges only a durable complete package and verified component
// bytes. Its journal retains the last active/pending selection on failure.
func (s Store) Stage(ctx context.Context, m Manifest, payload io.Reader) (Snapshot, error) {
	return s.stage(ctx, m, payload, false)
}

func (s Store) stage(ctx context.Context, m Manifest, payload io.Reader, verified bool) (state Snapshot, err error) {
	if err = m.Validate(); err != nil {
		return
	}
	if !strings.EqualFold(m.PSID, s.PSID) {
		return state, invalid("package PSID does not match the board")
	}
	err = s.lock(ctx, func() (result error) {
		var err error
		state, err = s.load()
		if err != nil {
			return err
		}
		state, err = s.recover(state)
		if err != nil {
			return err
		}
		if err := s.collect(state); err != nil {
			return err
		}
		previous := state.Pending
		state.Phase = "staging"
		state.Failure = ""
		if err = s.save(state); err != nil {
			return err
		}
		defer func() {
			if result != nil {
				// A failed directory fsync may already have committed the pending state.
				// Do not overwrite that selection with an older in-memory snapshot.
				current, readErr := s.load()
				if readErr != nil {
					result = errors.Join(result, readErr)
					return
				}
				if current.Phase == "staging" {
					current.Phase = "failed"
					current.Failure = "package transfer failed; retry staging"
					result = errors.Join(result, s.save(current))
				}
				result = errors.Join(result, s.remove("firmware/incoming"))
			}
		}()
		f, err := s.FS.OpenFile("firmware/incoming", os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0600)
		if err != nil {
			return failure("incoming payload cannot be created", err)
		}
		n, copyErr := io.CopyN(f, &contextReader{ctx: ctx, reader: payload}, m.Size)
		if copyErr != nil || n != m.Size {
			return errors.Join(failure("incoming payload is truncated or interrupted", copyErr), f.Close())
		}
		var verifyErr error
		if !verified {
			verifyErr = verifyReader(f, &m)
		}
		err = errors.Join(verifyErr, f.Sync(), f.Close())
		if err != nil {
			return err
		}
		if err := s.FS.Rename("firmware/incoming", blob(&m)); err != nil {
			return failure("payload cannot be committed", err)
		}
		if err := s.FS.Sync("firmware"); err != nil {
			return failure("payload commit durability is uncertain", err)
		}
		state.Pending = &m
		state.Phase = "pending"
		state.Failure = ""
		if err := s.save(state); err != nil {
			return err
		}
		if previous != nil && previous.SHA256 != m.SHA256 && (state.Active == nil || previous.SHA256 != state.Active.SHA256) {
			if err := s.remove(blob(previous)); err != nil {
				return err
			}
		}
		return nil
	})
	return
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// Activate selects the pending image atomically. The caller must hold the
// machine lifecycle claim and verify the attached chip is stopped. The digest
// binds activation to the intended upload; repeated activation is idempotent.
func (s Store) Activate(ctx context.Context, digest string) (state Snapshot, err error) {
	if !validDigest(digest) {
		return state, invalid("activation digest is invalid")
	}
	err = s.lock(ctx, func() error {
		var err error
		state, err = s.load()
		if err != nil {
			return err
		}
		state, err = s.recover(state)
		if err != nil {
			return err
		}
		if state.Pending == nil {
			if state.Active != nil && state.Active.SHA256 == digest {
				return s.verify(state.Active)
			}
			return invalid("activation has no matching pending image")
		}
		if state.Pending.SHA256 != digest {
			return invalid("activation digest does not match the pending image")
		}
		if err := s.verify(state.Pending); err != nil {
			return err
		}
		previous := state.Active
		state.Active = state.Pending
		state.Pending = nil
		state.Phase = "active"
		state.Failure = ""
		if err := s.save(state); err != nil {
			return err
		}
		if previous != nil && previous.SHA256 != digest {
			if err := s.remove(blob(previous)); err != nil {
				return err
			}
		}
		return nil
	})
	return
}
