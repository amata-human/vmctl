// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package installermedia owns the example's bootable installer media, not VM
// boot selection or DPF lifecycle state. The template is built once; a copy
// receives the exact provisioning request before insertion through Redfish.
package installermedia

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const (
	MaxRequestBytes = 256 * 1024
	maxConfigBytes  = 128 * 1024
	dpfRegistry     = "192.168.50.250:30085"
)

// Request identifies an installation operation, not an OS version. The caller
// must retain ID when retrying that operation and choose a new ID for an
// intentional reinstall. Carrying ID does not itself implement replay handling.
type Request struct {
	Version int    `json:"version"`
	ID      string `json:"request_id"`
	BFBURL  string `json:"bfb_url"`
	BFCfg   string `json:"bf_cfg"`
}

func (r Request) Validate() error {
	if r.Version != 1 {
		return invalid("installer request version is not supported")
	}
	if err := validateID(r.ID); err != nil {
		return err
	}
	u, err := url.Parse(r.BFBURL)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "installer BFB URL is invalid", Cause: err, CauseSensitive: true}
	}
	imageName := strings.TrimPrefix(u.Path, "/bfb/")
	if u.Scheme != "http" || u.Host != dpfRegistry || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" ||
		!strings.HasPrefix(u.Path, "/bfb/") || !strings.HasSuffix(imageName, ".bfb") ||
		strings.Contains(imageName, "/") || strings.ContainsAny(r.BFBURL, "\r\n\x00") {
		return invalid("installer BFB URL must select one image in the DPF registry")
	}
	for _, character := range imageName {
		if !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' ||
			character >= '0' && character <= '9' || strings.ContainsRune("._-", character)) {
			return invalid("installer BFB image name contains unsupported characters")
		}
	}
	if len(r.BFCfg) == 0 || len(r.BFCfg) > maxConfigBytes || !utf8.ValidString(r.BFCfg) || strings.ContainsRune(r.BFCfg, 0) {
		return invalid("installer bf.cfg must be nonempty UTF-8 text of at most 128 KiB without NUL bytes")
	}
	for _, header := range []string{
		`cat << \EOF > /mnt/etc/cloud/cloud.cfg.d/dpf.cfg`,
		`cat << \EOF > /mnt/var/lib/cloud/seed/nocloud-net/user-data`,
	} {
		if !strings.Contains(r.BFCfg, header+"\n") {
			return invalid("installer bf.cfg is missing a required configuration heredoc")
		}
	}
	return nil
}

func validateID(id string) error {
	if len(id) != 32 || strings.ToLower(id) != id {
		return invalid("installer request ID must contain 32 lowercase hexadecimal characters")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "installer request ID is not hexadecimal", Cause: err}
	}
	return nil
}

func EncodeRequest(r Request) ([]byte, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return nil, failure("installer request cannot be encoded", err)
	}
	if len(raw)+1 > MaxRequestBytes {
		return nil, invalid("encoded installer request exceeds 256 KiB")
	}
	return append(raw, '\n'), nil
}

func DecodeRequest(raw []byte) (Request, error) {
	if len(raw) == 0 || len(raw) > MaxRequestBytes {
		return Request{}, invalid("installer request is empty or exceeds 256 KiB")
	}
	var request Request
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return Request{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "installer request JSON is invalid", Cause: err}
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return Request{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "installer request must contain exactly one JSON object", Cause: err}
	}
	if err := request.Validate(); err != nil {
		return Request{}, err
	}
	return request, nil
}

func invalid(summary string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary}
}

func failure(summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Cause: cause}
}
