// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package runtimearchive opens configured runtime archives without extracting them.
package runtimearchive

import (
	"context"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
)

func Open(ctx context.Context, source string) (io.ReadCloser, error) {
	parsed, err := url.Parse(source)
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "QEMU archive URL is invalid", Cause: err}
	}
	if parsed.Scheme == "file" && parsed.Host == "" && filepath.IsAbs(parsed.Path) {
		file, err := os.Open(parsed.Path)
		if err != nil {
			return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU archive cannot be opened", Fields: []diagnostic.Field{{Label: "expected path", Value: parsed.Path}}, Cause: err}
		}
		return file, nil
	}
	if parsed.Scheme != "https" && parsed.Scheme != "http" {
		return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "QEMU archive URL must use HTTPS, HTTP, or an absolute file URL"}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "QEMU archive request cannot be prepared", Cause: err}
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU archive download cannot be started", Cause: err}
	}
	if response.StatusCode != http.StatusOK {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU archive server rejected the download", Fields: []diagnostic.Field{{Label: "HTTP status", Value: strconv.Itoa(response.StatusCode)}}, Cause: response.Body.Close()}
	}
	return response.Body, nil
}
