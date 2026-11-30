// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package godownload

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDownloadVerifiesSizeAndChecksum(t *testing.T) {
	payload := []byte("go toolchain archive")
	digest := sha256.Sum256(payload)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/go.tar.gz" {
			http.NotFound(w, r)
			return
		}
		if _, err := w.Write(payload); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	client := Client{HTTP: server.Client(), BaseURL: server.URL + "/"}
	var out bytes.Buffer
	if err := client.Download(t.Context(), "go.tar.gz", hex.EncodeToString(digest[:]), int64(len(payload)), &out); err != nil || !bytes.Equal(out.Bytes(), payload) {
		t.Fatalf("download = %q, %v", out.Bytes(), err)
	}
	wrong := "sha256:" + server.URL
	want := "downloaded Go toolchain does not match its pinned checksum\n  URL: " + server.URL + "/go.tar.gz\n  expected SHA-256: " + wrong + "\n  hint: retry host setup; report the mismatch if it persists"
	if err := client.Download(t.Context(), "go.tar.gz", wrong, int64(len(payload)), &bytes.Buffer{}); err == nil || err.Error() != want {
		t.Fatalf("mismatch error = %v\nwant %s", err, want)
	}
	if err := client.Download(t.Context(), "go.tar.gz", hex.EncodeToString(digest[:]), int64(len(payload))-1, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted an archive larger than its pinned size")
	}
	if err := client.Download(t.Context(), "missing.tar.gz", hex.EncodeToString(digest[:]), int64(len(payload)), &bytes.Buffer{}); err == nil {
		t.Fatal("accepted an HTTP error")
	}
}
