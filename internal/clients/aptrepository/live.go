// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package aptrepository

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
)

const maximumSigningKeyBytes = 1 << 20

type httpDoer interface {
	Do(*http.Request) (*http.Response, error)
}

type Live struct {
	Root string
	http httpDoer
}

var _ Client = (*Live)(nil)

func NewLive(root string) *Live {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// Keep this bootstrap request compatible with nested QEMU user-mode
	// network paths that reset Go TLS 1.3 handshakes. Certificate and hostname
	// verification retain the standard library defaults.
	transport.TLSClientConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		MaxVersion: tls.VersionTLS12, // #nosec G402 -- nested QEMU user-mode networking requires the documented TLS 1.2 compatibility mode
	}
	return &Live{Root: root, http: &http.Client{Transport: transport, Timeout: 30 * time.Second}}
}

func (c *Live) Configure(ctx context.Context, repository Repository) error {
	if err := repository.Validate(); err != nil {
		return &Error{Operation: OperationInstallSource, Sentinel: ErrInvalidConfiguration, Cause: err}
	}
	key, err := action.DoValue(ctx, "download "+repository.Name+" APT repository signing key", func() ([]byte, error) {
		return c.download(ctx, repository.KeyURL)
	})
	if err != nil {
		return c.classify(OperationDownloadKey, err)
	}
	if err := action.Do(ctx, "install "+repository.Name+" APT repository signing key", func() error {
		return c.install(repository.KeyPath, key, 0o644)
	}); err != nil {
		return c.classify(OperationInstallKey, err)
	}
	for _, path := range repository.ObsoleteSourcePaths {
		if err := action.Do(ctx, "remove obsolete "+repository.Name+" APT repository source", func() error {
			err := os.Remove(c.target(path))
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}); err != nil {
			return c.classify(OperationRemoveSource, err)
		}
	}
	source, err := repository.SourceDocument()
	if err != nil {
		return &Error{Operation: OperationInstallSource, Sentinel: ErrInvalidConfiguration, Cause: err}
	}
	if err := action.Do(ctx, "install "+repository.Name+" APT repository source", func() error {
		return c.install(repository.SourcePath, []byte(source), 0o644)
	}); err != nil {
		return c.classify(OperationInstallSource, err)
	}
	return nil
}

func (c *Live) download(ctx context.Context, rawURL string) (_ []byte, returnErr error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", "vm-host-setup")
	client := c.http
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	response, err := client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() {
		if closeErr := response.Body.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, closeErr)
		}
	}()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("repository key endpoint returned HTTP %d", response.StatusCode)
	}
	key, err := io.ReadAll(io.LimitReader(response.Body, maximumSigningKeyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(key) > maximumSigningKeyBytes || !bytes.Contains(key, []byte("-----BEGIN PGP PUBLIC KEY BLOCK-----")) ||
		!bytes.Contains(key, []byte("-----END PGP PUBLIC KEY BLOCK-----")) {
		return nil, ErrInvalidSigningKey
	}
	return key, nil
}

func (c *Live) install(path string, data []byte, mode os.FileMode) (returnErr error) {
	target := c.target(path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil { // #nosec G301 -- APT repository paths are intentionally publicly traversable
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(target), ".vm-apt-repository-*")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer func() {
		if cleanupErr := os.Remove(temporary); cleanupErr != nil && !errors.Is(cleanupErr, os.ErrNotExist) {
			returnErr = errors.Join(returnErr, cleanupErr)
		}
	}()
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := os.Chmod(temporary, mode); err != nil {
		return err
	}
	return os.Rename(temporary, target)
}

func (c *Live) target(path string) string {
	if c.Root == "" || c.Root == "/" {
		return path
	}
	return filepath.Join(c.Root, strings.TrimPrefix(path, "/"))
}

func (c *Live) classify(operation Operation, cause error) error {
	if cause == nil {
		return nil
	}
	sentinel := ErrFailure
	switch {
	case errors.Is(cause, context.Canceled), errors.Is(cause, context.DeadlineExceeded):
		sentinel = ErrContextCanceled
	case errors.Is(cause, ErrInvalidConfiguration):
		sentinel = ErrInvalidConfiguration
	case errors.Is(cause, ErrInvalidSigningKey):
		sentinel = ErrInvalidSigningKey
	case errors.Is(cause, os.ErrPermission), errors.Is(cause, syscall.EPERM):
		sentinel = ErrPermissionDenied
	case errors.Is(cause, syscall.ENOSPC), errors.Is(cause, syscall.EDQUOT), errors.Is(cause, syscall.ENOMEM):
		sentinel = ErrResourceExhausted
	case errors.Is(cause, syscall.EIO), errors.Is(cause, syscall.ESTALE):
		sentinel = ErrLocalResource
	default:
		var networkError net.Error
		if errors.As(cause, &networkError) || operation == OperationDownloadKey {
			sentinel = ErrNetworkUnavailable
		}
	}
	return &Error{Operation: operation, Started: true, Sentinel: sentinel, Cause: cause}
}
