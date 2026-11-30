// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"bytes"
	"context"
	"database/sql"
	"errors"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/identity"
)

func (s *Store) Key(ctx context.Context, id string) (identity.Key, error) {
	return readStore(ctx, s, func(r sqlRunner) (identity.Key, error) {
		key := identity.Key{ID: id}
		err := r.QueryRowContext(ctx, "SELECT seed FROM keys WHERE id = ?", id).Scan(&key.Seed)
		if errors.Is(err, sql.ErrNoRows) {
			return key, identifier.ErrNotFound
		}
		if err != nil {
			return key, err
		}
		return key, key.Validate()
	})
}

func (s *Store) PutKey(ctx context.Context, key identity.Key) error {
	if err := key.Validate(); err != nil {
		return err
	}
	return s.write(ctx, "save SSH key", func(r *sql.Conn) error {
		if _, err := r.ExecContext(ctx, "INSERT INTO keys(id,seed) VALUES(?,?) ON CONFLICT(id) DO NOTHING", key.ID, key.Seed); err != nil {
			return err
		}
		var seed []byte
		if err := r.QueryRowContext(ctx, "SELECT seed FROM keys WHERE id = ?", key.ID).Scan(&seed); err != nil {
			return err
		}
		if !bytes.Equal(seed, key.Seed) {
			return stateDecodeError(errors.New("SSH key ID already contains different material"))
		}
		return nil
	})
}

// PrepareStackKey persists key material before planning guest configuration.
// Stack registration binds its ID only after normal stack-up validation.
func (s *Store) PrepareStackKey(ctx context.Context, stack string) (identity.Key, error) {
	registration, err := s.StackRegistration(ctx, stack)
	if err != nil && !errors.Is(err, identifier.ErrNotFound) {
		return identity.Key{}, err
	}
	if registration.SSHKeyID != "" {
		return s.Key(ctx, registration.SSHKeyID)
	}
	machines, err := s.List(ctx)
	if err != nil {
		return identity.Key{}, err
	}
	for _, machine := range machines {
		if machine.Stack == stack {
			return identity.Key{}, nil
		}
	}
	key, err := identity.NewKey()
	if err != nil {
		return key, err
	}
	return key, s.PutKey(ctx, key)
}

// StackSSHIdentity materializes the guest SSH identity of a registered stack:
// its own key when it has one, otherwise the default key its guests use.
func (s *Store) StackSSHIdentity(ctx context.Context, stack string) (identity.Identity, error) {
	registration, err := s.StackRegistration(ctx, stack)
	if err != nil {
		return identity.Identity{}, err
	}
	key, err := s.DefaultKey(ctx)
	if registration.SSHKeyID != "" {
		key, err = s.Key(ctx, registration.SSHKeyID)
	}
	if err != nil {
		return identity.Identity{}, err
	}
	// Only the client key is reported, so strict host key checking's managed
	// known_hosts file is neither needed nor checked here.
	return key.Materialize(ctx, s.Dir(), false)
}

func (s *Store) GuestSSHIdentity(ctx context.Context, machine domain.Machine) (identity.Identity, error) {
	if machine.Stack != "" {
		registration, err := s.StackRegistration(ctx, machine.Stack)
		if err != nil && !errors.Is(err, identifier.ErrNotFound) {
			return identity.Identity{}, err
		}
		if registration.SSHKeyID != "" {
			key, err := s.Key(ctx, registration.SSHKeyID)
			if err != nil {
				return identity.Identity{}, err
			}
			return key.Materialize(ctx, s.Dir(), s.StrictHostKeyChecking())
		}
	}
	key, err := s.DefaultKey(ctx)
	if err != nil {
		return identity.Identity{}, err
	}
	return key.Materialize(ctx, s.Dir(), s.StrictHostKeyChecking())
}

// DefaultKey resolves the database key marked as default used by standalone machines.
func (s *Store) DefaultKey(ctx context.Context) (identity.Key, error) {
	return readStore(ctx, s, func(r sqlRunner) (identity.Key, error) {
		var key identity.Key
		if err := r.QueryRowContext(ctx, `SELECT id,seed FROM keys WHERE "default"=TRUE`).Scan(&key.ID, &key.Seed); err != nil {
			return key, stateDecodeError(err)
		}
		return key, key.Validate()
	})
}
