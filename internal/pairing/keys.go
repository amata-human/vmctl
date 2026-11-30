// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"fmt"
)

type KeyPair struct {
	Private string
	Public  string
}

type KeyGenerator interface {
	Generate() (KeyPair, error)
}

type X25519KeyGenerator struct{}

func (X25519KeyGenerator) Generate() (KeyPair, error) {
	privateBytes := make([]byte, 32)
	if _, err := rand.Read(privateBytes); err != nil {
		return KeyPair{}, fmt.Errorf("generate WireGuard private key: %w", err)
	}
	privateBytes[0] &= 248
	privateBytes[31] &= 127
	privateBytes[31] |= 64
	private, err := ecdh.X25519().NewPrivateKey(privateBytes)
	if err != nil {
		return KeyPair{}, fmt.Errorf("construct WireGuard private key: %w", err)
	}
	return KeyPair{
		Private: base64.StdEncoding.EncodeToString(privateBytes),
		Public:  base64.StdEncoding.EncodeToString(private.PublicKey().Bytes()),
	}, nil
}
