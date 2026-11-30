// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package identity

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// Key is persisted separately from stack metadata. Never serialize its seed in
// ordinary API responses; only protected snapshot payloads may carry it.
type Key struct {
	ID   string `json:"id"`
	Seed []byte `json:"-"`
}

func NewKey() (Key, error) {
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return Key{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "stack SSH key could not be generated", Cause: err}
	}
	return KeyFromSeed(seed)
}

func KeyFromSeed(seed []byte) (Key, error) {
	if len(seed) != ed25519.SeedSize {
		return Key{}, keyFailure(errors.New("expected a 32-byte Ed25519 seed"))
	}
	private := ed25519.NewKeyFromSeed(seed)
	hash := sha256.Sum256(private.Public().(ed25519.PublicKey))
	return Key{ID: hex.EncodeToString(hash[:]), Seed: append([]byte(nil), seed...)}, nil
}

func (k Key) Validate() error {
	actual, err := KeyFromSeed(k.Seed)
	if err != nil {
		return err
	}
	if k.ID != actual.ID {
		return keyFailure(errors.New("key ID does not match its public key"))
	}
	return nil
}

func (k Key) PublicKey() (string, error) {
	if err := k.Validate(); err != nil {
		return "", err
	}
	return marshalPublic(ed25519.NewKeyFromSeed(k.Seed).Public().(ed25519.PublicKey)) + " vm-stack\n", nil
}

// Materialize creates an owner-only SSH-client cache from the catalog key.
// Known hosts remain host-local policy, never imported from a snapshot.
func (k Key) Materialize(ctx context.Context, stateDir string, strict bool) (Identity, error) {
	if err := ctx.Err(); err != nil {
		return Identity{}, err
	}
	public, err := k.PublicKey()
	if err != nil {
		return Identity{}, err
	}
	dir := filepath.Join(stateDir, "ssh", "keys", k.ID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Identity{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "stack SSH key directory cannot be written", Fields: []diagnostic.Field{{Label: "expected path", Value: dir}}, Cause: err}
	}
	private := ed25519.NewKeyFromSeed(k.Seed)
	encoded, err := marshalPrivate(private.Public().(ed25519.PublicKey), private)
	if err != nil {
		return Identity{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "stack SSH key could not be encoded", Cause: err}
	}
	path := filepath.Join(dir, "identity")
	if err := writeAtomic(path, pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: encoded}), 0600); err != nil {
		return Identity{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "stack SSH key cannot be written", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	id := Identity{PrivateKeyPath: path, PublicKey: public}
	if strict {
		id.KnownHostsPath, err = knownHostsPath(filepath.Join(stateDir, "ssh"))
		if err != nil {
			return Identity{}, err
		}
	}
	return id, nil
}

func keyFailure(err error) error {
	return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "stack SSH identity is unavailable", Cause: err}
}
