// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package installermedia

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixtureEFI(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/installer.efi.hex")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := hex.DecodeString(strings.Join(strings.Fields(string(raw)), ""))
	if err != nil {
		t.Fatal(err)
	}
	return decoded // Synthetic PE metadata, never executed as a boot test.
}

func fixtureRequest() Request {
	return Request{Version: 1, ID: strings.Repeat("a", 32),
		BFBURL: "http://192.168.50.250:30085/bfb/selected.bfb",
		BFCfg:  "# exact input\ncat << \\EOF > /mnt/etc/cloud/cloud.cfg.d/dpf.cfg\nnetwork:\n  config: disabled\nEOF\ncat << \\EOF > /mnt/var/lib/cloud/seed/nocloud-net/user-data\n#cloud-config\nwrite_files: []\nEOF\n",
	}
}

func TestTemplateAndRequestKeepInstallerUnchanged(t *testing.T) {
	root := t.TempDir()
	efiPath, templatePath, preparedPath := filepath.Join(root, "installer.efi"), filepath.Join(root, "template.img"), filepath.Join(root, "request.img")
	efi := fixtureEFI(t)
	if err := os.WriteFile(efiPath, efi, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CreateTemplate(efiPath, templatePath); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ReadRequest(templatePath); !found || err == nil {
		t.Fatalf("unprepared template = found %t, error %v; must reject missing request", found, err)
	}
	want := fixtureRequest()
	if err := Prepare(templatePath, preparedPath, want); err != nil {
		t.Fatal(err)
	}
	got, found, err := ReadRequest(preparedPath)
	if err != nil || !found || got != want {
		t.Fatalf("request round trip = %#v, %t, %v", got, found, err)
	}
	if _, found, err := ReadRequest(templatePath); !found || err == nil {
		t.Fatal("preparing a request modified the source template")
	}
	file, err := os.Open(preparedPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	fs, found, err := openFilesystem(file, true)
	if err != nil || !found {
		t.Fatalf("open EFI partition = %t, %v", found, err)
	}
	boot, err := readFile(fs, BootPath, len(efi))
	if err != nil || !bytes.Equal(boot, efi) {
		t.Fatalf("ARM removable-media loader changed: %v", err)
	}
	if err := Prepare(templatePath, preparedPath, want); !errors.Is(err, os.ErrExist) {
		t.Fatalf("overwriting existing output = %v; want file-exists error", err)
	}
}

func TestTemplateRejectsWrongOrIncompleteEFI(t *testing.T) {
	for _, name := range []string{"wrong architecture", "missing initrd", "ordinary data"} {
		t.Run(name, func(t *testing.T) {
			efi := fixtureEFI(t)
			switch name {
			case "wrong architecture":
				efi[68], efi[69] = 0x64, 0x86
			case "missing initrd":
				copy(efi[368:376], []byte(".other\x00\x00"))
			case "ordinary data":
				efi = []byte("not a bootloader")
			}
			root := t.TempDir()
			input, output := filepath.Join(root, "input"), filepath.Join(root, "output")
			if err := os.WriteFile(input, efi, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := CreateTemplate(input, output); err == nil {
				t.Fatal("invalid installer was packaged")
			}
			if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid installer left output: %v", err)
			}
		})
	}
}

func TestRequestValidationAndUnrelatedMedia(t *testing.T) {
	want := fixtureRequest()
	raw, err := EncodeRequest(want)
	if err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string][]byte{
		"unknown version": bytes.Replace(raw, []byte(`"version":1`), []byte(`"version":2`), 1),
		"missing ID":      bytes.Replace(raw, []byte(want.ID), nil, 1),
		"other registry":  bytes.Replace(raw, []byte(dpfRegistry), []byte("other.test"), 1),
		"trailing JSON":   append(bytes.Clone(raw), []byte("{}")...),
		"oversized":       bytes.Repeat([]byte(" "), MaxRequestBytes+1),
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := DecodeRequest(bad); err == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
	path := filepath.Join(t.TempDir(), "ordinary.img")
	if err := os.WriteFile(path, []byte("ordinary config drive"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ReadRequest(path); err != nil || found {
		t.Fatalf("unrelated medium = %t, %v", found, err)
	}
	output := path + ".prepared"
	if err := Prepare(path, output, want); err == nil {
		t.Fatal("ordinary file was accepted as an installer template")
	}
	if _, err := os.Stat(output); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed preparation left partial output: %v", err)
	}
}

func TestRequestDiagnostics(t *testing.T) {
	for _, testCase := range []struct {
		name   string
		change func(*Request)
		want   string
	}{
		{"version", func(r *Request) { r.Version = 2 }, "installer request version is not supported"},
		{"ID", func(r *Request) { r.ID = "" }, "installer request ID must contain 32 lowercase hexadecimal characters"},
		{"registry", func(r *Request) { r.BFBURL = "http://other.test/os.bfb" }, "installer BFB URL must select one image in the DPF registry"},
		{"configuration", func(r *Request) { r.BFCfg = "" }, "installer bf.cfg must be nonempty UTF-8 text of at most 128 KiB without NUL bytes"},
		{"heredocs", func(r *Request) { r.BFCfg = "# missing configuration" }, "installer bf.cfg is missing a required configuration heredoc"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			request := fixtureRequest()
			testCase.change(&request)
			err := request.Validate()
			if err == nil || err.Error() != testCase.want {
				t.Fatalf("diagnostic = %v; want %q", err, testCase.want)
			}
		})
	}
}
