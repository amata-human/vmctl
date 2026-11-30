// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package godownload fetches official Go release archives.
package godownload

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

// Client downloads from the Go project's release server.
type Client struct {
	HTTP    *http.Client
	BaseURL string
}

// Download writes the named archive to w and verifies its size and SHA-256.
// A verification failure means w received untrusted bytes.
func (c Client) Download(ctx context.Context, name, sha256Hex string, size int64, w io.Writer) error {
	base := c.BaseURL
	if base == "" {
		base = "https://go.dev/dl/"
	}
	url := base + name
	failure := func(summary string, cause error) error {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Fields: []diagnostic.Field{{Label: "URL", Value: url}},
			Hint: "check network access to go.dev, then retry host setup", Cause: cause}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return failure("Go toolchain download could not be prepared", err)
	}
	client := c.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(request)
	if err != nil {
		return failure("Go toolchain could not be downloaded", err)
	}
	body := response.Body
	if response.StatusCode != http.StatusOK {
		return failure("Go toolchain could not be downloaded", errors.Join(fmt.Errorf("HTTP status %s", response.Status), body.Close()))
	}
	hash := sha256.New()
	copied, err := io.Copy(io.MultiWriter(w, hash), io.LimitReader(body, size+1))
	if err := errors.Join(err, body.Close()); err != nil {
		return failure("Go toolchain could not be downloaded", err)
	}
	if copied != size || hex.EncodeToString(hash.Sum(nil)) != sha256Hex {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "downloaded Go toolchain does not match its pinned checksum",
			Fields: []diagnostic.Field{{Label: "URL", Value: url}, {Label: "expected SHA-256", Value: sha256Hex}}, Hint: "retry host setup; report the mismatch if it persists"}
	}
	return nil
}
