// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/guestenv"
	"github.com/NVIDIA/vmctl/internal/identity"
)

// Resolve only from evidence of the identity authorized by legacy machines.
// An arbitrary catalog key (including a dedicated stack key) is not a fallback.
func legacyMigrationKey(ctx context.Context, tx *sql.Tx, required bool) (identity.Key, error) {
	rows, err := tx.QueryContext(ctx, `SELECT coalesce(e.value,'') FROM machines m
 LEFT JOIN stack_registrations s ON s.name=m.stack
 LEFT JOIN machine_environment e ON e.machine_id=m.id AND e.name=?
 WHERE m.stack='' OR s.ssh_key_id IS NULL`, guestenv.SSHAuthorizedKeyEnvironment)
	if err != nil {
		return identity.Key{}, err
	}
	var expected string
	for rows.Next() {
		var public string
		if err := rows.Scan(&public); err != nil {
			return identity.Key{}, errors.Join(err, rows.Close())
		}
		if public == "" {
			continue
		}
		required = true
		if expected != "" {
			if err := identity.SamePublicKey(expected, public); err != nil {
				return identity.Key{}, errors.Join(err, rows.Close())
			}
		}
		expected = public
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return identity.Key{}, err
	}
	if expected != "" {
		candidates, err := tx.QueryContext(ctx, "SELECT id,seed FROM keys")
		if err != nil {
			return identity.Key{}, err
		}
		for candidates.Next() {
			var key identity.Key
			if err := candidates.Scan(&key.ID, &key.Seed); err != nil {
				return identity.Key{}, errors.Join(err, candidates.Close())
			}
			public, err := key.PublicKey()
			if err != nil {
				return identity.Key{}, errors.Join(err, candidates.Close())
			}
			if identity.SamePublicKey(expected, public) == nil {
				return key, candidates.Close()
			}
		}
		if err := errors.Join(candidates.Err(), candidates.Close()); err != nil {
			return identity.Key{}, err
		}
	}
	var dbPath string
	if err := tx.QueryRowContext(ctx, "SELECT file FROM pragma_database_list WHERE name='main'").Scan(&dbPath); err != nil {
		return identity.Key{}, err
	}
	path := filepath.Join(filepath.Dir(dbPath), "ssh", "identity")
	key, err := identity.ImportKey(path)
	if err == nil && expected != "" {
		var public string
		public, err = key.PublicKey()
		if err == nil {
			err = identity.SamePublicKey(expected, public)
		}
	}
	if err == nil {
		return key, nil
	}
	if !required && errors.Is(err, os.ErrNotExist) {
		return identity.NewKey()
	}
	return identity.Key{}, &diagnostic.Error{
		Code: diagnostic.CodeCorrupt, Summary: "legacy SSH private key is required to preserve guest access",
		Fields: []diagnostic.Field{{Label: "expected path", Value: path}},
		Hint:   "restore the original ssh/identity from the same state backup and retry; after key import, the database contains the private key", Cause: err,
	}
}
