// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackregistry

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/NVIDIA/vmctl/internal/stackbundle"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/static"
	"github.com/google/go-containerregistry/pkg/v1/types"
)

type rangeTestKeychain struct{}

func (rangeTestKeychain) Resolve(authn.Resource) (authn.Authenticator, error) {
	return &authn.Basic{Username: "registry-user", Password: "registry-password"}, nil
}

func TestPullProtectedBlobRanges(t *testing.T) {
	// The registry treats protected bytes as opaque. Keep the v1 layer small
	// and exercise two full eight-byte ranges followed by three final bytes.
	const payload = "0123456789abcdefXYZ"
	file := stackbundle.File{Path: "snapshot.tar.zst.age", Size: int64(len(payload)), SHA256: digest([]byte(payload)).Hex}
	source := t.TempDir()
	if err := os.WriteFile(filepath.Join(source, file.Path), []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	writeTestBundle(t, source, stackbundle.Bundle{Version: stackbundle.Version, Protection: &stackbundle.Protection{
		Format: "tar+zstd+age-v1", Payload: file,
	}})

	type response struct {
		status int
		header http.Header
		body   string
	}
	partial := func(body string, ranges ...string) response {
		return response{206, http.Header{"Content-Range": ranges}, body}
	}
	valid := partial(payload[8:16], "bytes 8-15/19")
	badLength := partial(payload[8:15], "bytes 8-15/19")
	badLength.header.Set("Content-Length", "7")
	const pullError = "stack bundle pull failed\n  reference: %[1]s\n  system error: "
	const invalidRange = pullError + "protected snapshot range response has invalid Content-Range: expected \"bytes 8-15/19\", received "
	const ignored = "stack bundle range download failed\n  reference: %[2]s\n  byte range: 8-15\n  expected HTTP status: 206\n  received HTTP status: 200\n  hint: check registry connectivity and retry"
	const forbidden = "stack bundle pull failed\n  reference: %[1]s\n  hint: run 'vm image login' for this registry and check repository permissions"
	corrupt := pullError + "bundle chunk checksum does not match for " + file.Path + ": expected " + file.SHA256 + ", received " + digest([]byte(payload[:8]+"XXXXXXXX"+payload[16:])).Hex
	for _, tc := range []struct {
		name         string
		fullStatus   int
		second       response
		wantRequests int32
		wantError    string
	}{
		{"full GET accepted", 200, valid, 1, ""},
		{"full GET forbidden", 403, valid, 1, forbidden},
		{"valid ranges", 400, valid, 4, ""},
		{"range ignored", 400, response{200, nil, payload}, 3, ignored},
		{"missing content range", 400, partial(payload[8:16]), 3, invalidRange + "no header"},
		{"duplicate content range", 400, partial(payload[8:16], "bytes 8-15/19", "bytes 8-15/19"), 3, invalidRange + "2 headers"},
		{"malformed content range", 400, partial(payload[8:16], "https://cdn.example/blob?signature=private"), 3, invalidRange + "a malformed header"},
		{"wrong interval", 400, partial(payload[8:16], "bytes 7-14/19"), 3, invalidRange + "\"bytes 7-14/19\""},
		{"wrong total", 400, partial(payload[8:16], "bytes 8-15/20"), 3, invalidRange + "\"bytes 8-15/20\""},
		{"wrong declared length", 400, badLength, 3, pullError + "protected snapshot range 8-15 has incorrect Content-Length: expected 8 bytes, received 7"},
		{"short body", 400, partial(payload[8:15], "bytes 8-15/19"), 3, pullError + "protected snapshot range 8-15 truncated: expected 8 bytes, received 7: unexpected EOF"},
		{"long body", 400, partial(payload[8:17], "bytes 8-15/19"), 3, pullError + "protected snapshot range 8-15 exceeds 8 bytes"},
		{"wrong checksum", 400, partial("XXXXXXXX", "bytes 8-15/19"), 4, corrupt},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("registry credentials reached CDN")
				}
				if r.URL.Query().Get("signature") != "test-signature" {
					t.Error("signed CDN URL changed")
				}
				index := int(requests.Add(1) - 1)
				ranges := []string{"", "bytes=0-7", "bytes=8-15", "bytes=16-18"}
				if index >= len(ranges) || r.Method != http.MethodGet || r.Header.Get("Range") != ranges[index] {
					t.Errorf("unexpected CDN request %d: %s range %q", index, r.Method, r.Header.Get("Range"))
					w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
					return
				}
				replies := []response{
					{tc.fullStatus, nil, payload},
					partial(payload[:8], "bytes 0-7/19"),
					tc.second,
					partial(payload[16:], "bytes 16-18/19"),
				}
				reply := replies[index]
				for key, values := range reply.header {
					for _, value := range values {
						w.Header().Add(key, value)
					}
				}
				w.WriteHeader(reply.status)
				// Exercise body-length validation when the CDN streams a range
				// without an HTTP Content-Length header.
				w.(http.Flusher).Flush()
				if _, err := io.WriteString(w, reply.body); err != nil {
					t.Error(err)
				}
			}))
			t.Cleanup(cdn.Close)

			handler := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/v2/stacks/kube/blobs/sha256:"+file.SHA256 {
					if user, pass, ok := r.BasicAuth(); !ok || user != "registry-user" || pass != "registry-password" {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					cdnURL := strings.Replace(cdn.URL, "127.0.0.1", "localhost", 1)
					http.Redirect(w, r, cdnURL+"/blob?signature=test-signature", http.StatusTemporaryRedirect)
					return
				}
				handler.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			ref, err := name.ParseReference(strings.TrimPrefix(server.URL, "http://")+"/stacks/kube:test", name.Insecure)
			if err != nil {
				t.Fatal(err)
			}
			client := Client{Keychain: rangeTestKeychain{}, rangeSize: 8}
			manifest, err := client.Push(t.Context(), ref, source, false)
			if err != nil {
				t.Fatal(err)
			}
			parent := t.TempDir()
			dest := filepath.Join(parent, "pulled")
			pinned := ref.Context().Digest(manifest)
			got, err := client.Pull(t.Context(), pinned, dest)
			if got := requests.Load(); got != tc.wantRequests {
				t.Fatalf("CDN saw %d requests, want %d (pull error: %v)", got, tc.wantRequests, err)
			}
			if tc.wantError == "" {
				if err != nil || got != manifest {
					t.Fatalf("pull digest %s, want %s: %v", got, manifest, err)
				}
				data, err := os.ReadFile(filepath.Join(dest, file.Path))
				if err != nil || string(data) != payload {
					t.Fatalf("restored payload %q, want %q: %v", data, payload, err)
				}
				return
			}
			wantError := fmt.Sprintf(tc.wantError, pinned.Name(), ref.Context().Digest("sha256:"+file.SHA256).Name())
			if err == nil || err.Error() != wantError {
				t.Fatalf("pull error: %v\nwant: %s", err, wantError)
			}
			entries, err := os.ReadDir(parent)
			if err != nil || len(entries) != 0 {
				t.Fatalf("partial output after failed pull: %v, %v", entries, err)
			}
		})
	}
}

func TestPullProtectedDescriptorMismatch(t *testing.T) {
	ciphertext := []byte("protected")
	hash := digest(ciphertext)
	size := int64(len(ciphertext))
	image, err := mutate.AppendLayers(empty.Image, static.NewLayer(ciphertext, protectedLayerType))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		sha256 string
		size   int64
	}{
		{"digest", strings.Repeat("0", 64), size},
		{"size", hash.Hex, size + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := stackbundle.File{Path: "snapshot.tar.zst.age", SHA256: tc.sha256, Size: tc.size}
			config, err := json.Marshal(stackbundle.Bundle{Version: stackbundle.Version, Protection: &stackbundle.Protection{
				Format: "tar+zstd+age-v1", Payload: file,
			}})
			if err != nil {
				t.Fatal(err)
			}
			ref := localRegistry(t)
			if err := remote.Write(ref, checkpointImage{Image: mutate.MediaType(image, types.OCIManifestSchema1), config: config}); err != nil {
				t.Fatal(err)
			}
			parent := t.TempDir()
			_, err = (Client{}).Pull(t.Context(), ref, filepath.Join(parent, "bundle"))
			want := fmt.Sprintf("stack bundle pull failed\n  reference: %s\n  system error: protected snapshot descriptor does not match %s: expected sha256:%s (%d bytes), received %s (%d bytes)", ref.Name(), file.Path, tc.sha256, tc.size, hash, size)
			if err == nil || err.Error() != want {
				t.Fatalf("pull error: %v\nwant: %s", err, want)
			}
			entries, err := os.ReadDir(parent)
			if err != nil || len(entries) != 0 {
				t.Fatalf("partial output after failed pull: %v, %v", entries, err)
			}
		})
	}
}

func TestProtectedBlobRedirect(t *testing.T) {
	origin := httptest.NewRequest(http.MethodGet, "https://registry.example/blob", nil)
	for _, tc := range []struct {
		destination string
		keepAuth    bool
		wantError   string
	}{
		{"https://registry.example/signed", true, ""},
		{"https://registry.example:8443/signed", false, ""},
		{"https://cdn.example/signed", false, ""},
		{"http://registry.example/signed", false, "unsafe protected snapshot redirect"},
		{"https://user@cdn.example/signed", false, "unsafe protected snapshot redirect"},
		{"https://127.0.0.1/signed", false, "protected snapshot redirect points to a private address"},
	} {
		t.Run(tc.destination, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, tc.destination, nil)
			req.Header.Set("Authorization", "Basic registry-credentials")
			req.Header.Set("Cookie", "session=registry-cookie")
			req.Header.Set("Referer", "https://registry.example/blob?signature=private")
			err := checkBlobRedirect(req, []*http.Request{origin})
			if tc.wantError != "" {
				if err == nil || err.Error() != tc.wantError {
					t.Fatalf("redirect error: %v, want %q", err, tc.wantError)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if req.Header.Get("Referer") != "" {
				t.Error("redirect retained the signed referrer")
			}
			for _, header := range []string{"Authorization", "Cookie"} {
				if present := req.Header.Get(header) != ""; present != tc.keepAuth {
					t.Errorf("%s present: %t, want %t", header, present, tc.keepAuth)
				}
			}
		})
	}
}
