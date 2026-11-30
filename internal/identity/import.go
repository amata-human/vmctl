// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package identity

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/crypto/ssh"
)

// ImportKey reads an existing managed identity without generating or changing it.
func ImportKey(path string) (Key, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return Key{}, keyFailure(err)
	}
	data, readErr := root.ReadFile(filepath.Base(path))
	err = errors.Join(readErr, root.Close())
	if err != nil {
		return Key{}, keyFailure(err)
	}
	raw, err := ssh.ParseRawPrivateKey(data)
	if err != nil {
		return Key{}, keyFailure(errors.New("managed private key is not a valid unencrypted SSH key"))
	}
	private, ok := raw.(*ed25519.PrivateKey)
	if !ok {
		return Key{}, keyFailure(errors.New("managed private key is not Ed25519"))
	}
	return KeyFromSeed(private.Seed())
}

// SamePublicKey compares key material, ignoring authorized-key comments.
func SamePublicKey(a, b string) error {
	equal, err := PublicKeysEqual(a, b)
	if err != nil {
		return err
	}
	if !equal {
		return keyFailure(errors.New("managed public key does not match private key"))
	}
	return nil
}

// PublicKeysEqual distinguishes malformed keys from different valid identities.
func PublicKeysEqual(a, b string) (bool, error) {
	left, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(a))
	if err != nil || len(options) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return false, keyFailure(errors.New("invalid managed public key"))
	}
	right, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(b))
	if err != nil || len(options) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return false, keyFailure(errors.New("invalid managed public key"))
	}
	return bytes.Equal(left.Marshal(), right.Marshal()), nil
}
