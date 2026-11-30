// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package aptrepository isolates signed APT repository configuration behind a
// semantic interface.
package aptrepository

import (
	"context"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Client interface {
	Configure(context.Context, Repository) error
}

type Repository struct {
	Name                string
	KeyURL              string
	KeyPath             string
	SourcePath          string
	ObsoleteSourcePaths []string
	URI                 string
	Suite               string
	Component           string
	Architecture        string
}

type Operation string

const (
	OperationDownloadKey   Operation = "apt-repository.download-key"
	OperationInstallKey    Operation = "apt-repository.install-key"
	OperationRemoveSource  Operation = "apt-repository.remove-obsolete-source"
	OperationInstallSource Operation = "apt-repository.install-source"
)

type Action struct {
	Sequence   int
	Operation  Operation
	Repository string
	At         time.Time
}

type Error struct {
	Operation Operation
	Started   bool
	Sentinel  error
	Cause     error
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %v", e.Operation, e.Cause) }
func (e *Error) Unwrap() []error {
	if e == nil {
		return nil
	}
	result := make([]error, 0, 2)
	if e.Sentinel != nil {
		result = append(result, e.Sentinel)
	}
	if e.Cause != nil {
		result = append(result, e.Cause)
	}
	return result
}

var tokenPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.+-]*$`)

func (r Repository) Validate() error {
	if !tokenPattern.MatchString(r.Name) || !tokenPattern.MatchString(r.Suite) ||
		!tokenPattern.MatchString(r.Component) || !tokenPattern.MatchString(r.Architecture) {
		return fmt.Errorf("repository name, suite, component, and architecture must be safe APT tokens: %w", ErrInvalidConfiguration)
	}
	if !safeHTTPSURL(r.KeyURL) {
		return fmt.Errorf("key URL must be an HTTPS URL without user information: %w", ErrInvalidConfiguration)
	}
	if !safeHTTPSURL(r.URI) {
		return fmt.Errorf("repository URI must be an HTTPS URL without user information: %w", ErrInvalidConfiguration)
	}
	if !safeAbsolutePath(r.KeyPath, ".asc") || !safeAbsolutePath(r.SourcePath, ".sources") {
		return fmt.Errorf("repository paths must be absolute .asc and .sources paths: %w", ErrInvalidConfiguration)
	}
	for _, path := range r.ObsoleteSourcePaths {
		if (!safeAbsolutePath(path, ".list") && !safeAbsolutePath(path, ".sources")) || path == r.SourcePath {
			return fmt.Errorf("replaced repository sources must be distinct absolute .list or .sources paths: %w", ErrInvalidConfiguration)
		}
	}
	return nil
}

func safeHTTPSURL(raw string) bool {
	parsed, err := url.Parse(raw)
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil
}

func safeAbsolutePath(path, extension string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && filepath.Ext(path) == extension &&
		!strings.ContainsAny(path, " \t\r\n")
}

func (r Repository) SourceDocument() (string, error) {
	if err := r.Validate(); err != nil {
		return "", err
	}
	return strings.Join([]string{
		"Types: deb",
		"URIs: " + r.URI,
		"Suites: " + r.Suite,
		"Components: " + r.Component,
		"Architectures: " + r.Architecture,
		"Signed-By: " + r.KeyPath,
		"",
	}, "\n"), nil
}
