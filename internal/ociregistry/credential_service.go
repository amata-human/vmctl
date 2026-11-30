// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/NVIDIA/vmctl/internal/clients/registryauth"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const maximumRegistrySecretSize = 64 << 10

type CredentialWriter interface {
	Save(context.Context, string, Credential) error
	Delete(context.Context, string) (bool, error)
}

type LoginRequest struct {
	Registry string
	Username string
	Secret   io.Reader
}

type CredentialService struct {
	newStore func() (CredentialWriter, error)
}

func NewCredentialService() CredentialService {
	return CredentialService{newStore: func() (CredentialWriter, error) {
		store, err := DefaultCredentialStore()
		if err != nil {
			return nil, err
		}
		return store, nil
	}}
}

func (s CredentialService) Login(ctx context.Context, request LoginRequest) (string, error) {
	if request.Registry == "" || request.Username == "" || request.Secret == nil {
		return "", invalidCredentialService("registry login request is incomplete")
	}
	if s.newStore == nil {
		return "", invalidCredentialService("credential store is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	secret, err := readSecret(request.Secret)
	if err != nil {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "registry secret could not be read",
			Fields: []diagnostic.Field{{Label: "registry", Value: request.Registry}},
			Hint:   "provide one non-empty token or password through standard input", Cause: err,
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := registryauth.Verify(ctx, request.Registry, request.Username, secret); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	store, err := s.newStore()
	if err != nil {
		return "", credentialError("registry credentials could not be stored", request.Registry, err)
	}
	if err := store.Save(ctx, request.Registry, Credential{Username: request.Username, Secret: secret}); err != nil {
		return "", credentialError("registry credentials could not be stored", request.Registry, err)
	}
	return request.Registry, nil
}

func (s CredentialService) Logout(ctx context.Context, registry string) (string, error) {
	if registry == "" {
		return "", invalidCredentialService("registry logout target is empty")
	}
	if s.newStore == nil {
		return "", invalidCredentialService("credential store is unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	store, err := s.newStore()
	if err != nil {
		return "", credentialError("registry credentials could not be removed", registry, err)
	}
	removed, err := store.Delete(ctx, registry)
	if err != nil {
		return "", credentialError("registry credentials could not be removed", registry, err)
	}
	if !removed {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeNotFound, Summary: "registry login was not found",
			Fields: []diagnostic.Field{{Label: "registry", Value: registry}},
			Hint:   "run 'vm image login' before accessing a private registry",
		}
	}
	return registry, nil
}

func readSecret(reader io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(reader, maximumRegistrySecretSize+1))
	if err != nil {
		return "", err
	}
	if len(data) > maximumRegistrySecretSize {
		return "", fmt.Errorf("registry secret exceeds %d bytes", maximumRegistrySecretSize)
	}
	data = bytes.TrimSuffix(data, []byte("\n"))
	data = bytes.TrimSuffix(data, []byte("\r"))
	if len(data) == 0 || bytes.IndexByte(data, 0) >= 0 || bytes.ContainsAny(data, "\r\n") {
		return "", fmt.Errorf("registry secret must be one non-empty line")
	}
	return string(data), nil
}

func invalidCredentialService(problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "registry credential service is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: problem}},
	}
}

func credentialError(summary, registry string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: summary,
		Fields: []diagnostic.Field{{Label: "registry", Value: registry}},
		Hint:   "inspect the owner-only vm registry credential file and retry", Cause: cause,
	}
}
