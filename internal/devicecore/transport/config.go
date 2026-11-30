// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package transport

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// Config is private launch material produced by vmctl, never by a device model.
// Certificate and PeerCertificate contain DER; PrivateKey contains PKCS8 DER.
type Config struct {
	Version         int    `json:"version"`
	BindingID       string `json:"binding_id"`
	Port            string `json:"port"`
	PeerID          string `json:"peer_id"`
	Certificate     []byte `json:"certificate"`
	PrivateKey      []byte `json:"private_key"`
	PeerCertificate []byte `json:"peer_certificate"`
	Network         string `json:"network"`
	Address         string `json:"address"`
	Server          bool   `json:"server"`
}

func (c Config) TLS() (_ *tls.Config, returnErr error) {
	defer func() {
		if returnErr != nil {
			returnErr = &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device peer configuration is invalid", Cause: returnErr}
		}
	}()
	if c.Version != 1 || c.BindingID == "" || c.Port == "" || c.PeerID == "" || c.Address == "" || (c.Network != "unix" && c.Network != "tcp") {
		return nil, errors.New("invalid device transport configuration")
	}
	key, err := x509.ParsePKCS8PrivateKey(c.PrivateKey)
	if err != nil {
		return nil, fmt.Errorf("parse device identity key: %w", err)
	}
	cert, err := x509.ParseCertificate(c.Certificate)
	if err != nil {
		return nil, fmt.Errorf("parse device identity: %w", err)
	}
	if cert.Subject.CommonName != c.BindingID {
		return nil, errors.New("device identity does not match binding")
	}
	peer, err := x509.ParseCertificate(c.PeerCertificate)
	if err != nil {
		return nil, fmt.Errorf("parse authorized device peer: %w", err)
	}
	if peer.Subject.CommonName != c.PeerID {
		return nil, errors.New("authorized peer identity does not match binding")
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{c.Certificate}, PrivateKey: key}},
		ClientAuth:   tls.RequireAnyClientCert,
		// Explicit certificate pinning replaces public-PKI hostname validation.
		InsecureSkipVerify: true, // #nosec G402 -- VerifyConnection enforces an exact vmctl-authorized certificate.
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) != 1 || !bytes.Equal(cs.PeerCertificates[0].Raw, c.PeerCertificate) {
				return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device peer is not authorized for this binding"}
			}
			now := time.Now()
			if now.Before(peer.NotBefore) || now.After(peer.NotAfter) {
				return errors.New("authorized device peer certificate is expired or not yet valid")
			}
			return nil
		},
	}, nil
}
