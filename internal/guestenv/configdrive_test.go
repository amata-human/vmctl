// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package guestenv

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"

	"gopkg.in/yaml.v3"

	filebackend "github.com/diskfs/go-diskfs/backend/file"
	"github.com/diskfs/go-diskfs/filesystem/fat12"
)

func TestRenderEnvironmentIsSortedAndShellQuoted(t *testing.T) {
	values := map[string]string{"Z_LAST": "$HOME", "A_FIRST": "it's ready", "EMPTY": ""}
	got, err := RenderEnvironment(values)
	if err != nil {
		t.Fatal(err)
	}
	want := "A_FIRST='it'\\''s ready'\nEMPTY=''\nZ_LAST='$HOME'\n"
	if got != want {
		t.Fatalf("environment = %q, want %q", got, want)
	}
}

func TestValidateRejectsUnsafeEnvironment(t *testing.T) {
	for name, values := range map[string]map[string]string{
		"empty name":      {"": "value"},
		"digit":           {"1PORT": "53"},
		"punctuation":     {"NOT-VALID": "value"},
		"carriage return": {"VALUE": "one\rtwo"},
		"nul":             {"VALUE": "one\x00two"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Validate(values); err == nil {
				t.Fatal("Validate succeeded, want error")
			}
		})
	}
}

func TestValidateRejectsOversizedEnvironment(t *testing.T) {
	values := map[string]string{"VALUE": strings.Repeat("x", maxEncodedSize)}
	if err := Validate(values); err == nil {
		t.Fatal("Validate accepted oversized environment")
	}
}

func TestValidateEncodedEnvironmentBoundary(t *testing.T) {
	quotedLimit := strings.Repeat("'", 16382) + "xxx"
	for _, test := range []struct {
		name   string
		values map[string]string
		size   int
	}{
		{"plain limit", map[string]string{"A": strings.Repeat("x", 65531)}, 65536},
		{"quoted limit", map[string]string{"A": quotedLimit}, 65536},
		{"quoted overflow", map[string]string{"A": quotedLimit + "x"}, 65537},
		{"combined overflow", map[string]string{"A": quotedLimit, "B": ""}, 65541},
		{"UTF8 limit", map[string]string{"A": strings.Repeat("é", 32765) + "x"}, 65536},
	} {
		t.Run(test.name, func(t *testing.T) {
			rendered, err := RenderEnvironment(test.values)
			if err != nil {
				t.Fatal(err)
			}
			if len(rendered) != test.size {
				t.Fatalf("rendered bytes = %d, want %d", len(rendered), test.size)
			}
			err = Validate(test.values)
			if test.size <= 65536 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			var detail *diagnostic.Error
			if !errors.As(err, &detail) || detail.Code != diagnostic.CodeInvalidInput || err.Error() != "guest environment is too large\n  maximum encoded size: 65536 bytes" {
				t.Fatalf("oversized environment error = %v", err)
			}
		})
	}
}

func TestRenderUserDataWritesEnvironmentBeforeHook(t *testing.T) {
	got, err := RenderUserData(map[string]string{"DHCP_CIDR": "10.0.0.0/8"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"path: /etc/vm/environment", "permissions: '0600'",
		"DHCP_CIDR='10.0.0.0/8'", "exec /usr/local/libexec/vm-first-boot",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("user-data missing %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "DHCP_CIDR") > strings.Index(got, "runcmd:") {
		t.Fatal("environment is rendered after the first-boot hook")
	}
}

func TestCreateConfigDrive(t *testing.T) {
	path, err := CreateConfigDrive(t.Context(), t.TempDir(), "machine-id", map[string]string{"DHCP_CIDR": "10.0.0.0/8", "MULTILINE": "first\nsecond"})
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() != configDriveSize || info.Mode().Perm() != 0o600 {
		t.Fatalf("config drive size/mode = %d/%o", info.Size(), info.Mode().Perm())
	}
	storage, err := filebackend.OpenFromPath(path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := storage.Close(); err != nil {
			t.Error(err)
		}
	}()
	fs, err := fat12.Read(storage, configDriveSize, 0, 512)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(fs.Label()); got != "CIDATA" {
		t.Fatalf("config drive label = %q", got)
	}
	for name, want := range map[string]string{
		"/meta-data": "instance-id: vm-machine-id",
		"/user-data": "MULTILINE='first\n      second'",
	} {
		file, openErr := fs.OpenFile(name, os.O_RDONLY)
		if openErr != nil {
			t.Fatalf("open %s: %v", name, openErr)
		}
		content, readErr := io.ReadAll(file)
		closeErr := file.Close()
		if err := errors.Join(readErr, closeErr); err != nil || !strings.Contains(string(content), want) {
			t.Fatalf("%s = %q, %v", name, content, err)
		}
	}
}

func TestMultilineEnvironmentRoundTrip(t *testing.T) {
	for name, value := range map[string]string{
		"license":              "-----BEGIN LICENSE-----\nexample-license-data\n-----END LICENSE-----",
		"whitespace":           "\n  indented\n\nlast\n\n",
		"shell metacharacters": "one'\n$(exit 99)\n`exit 99`\n$HOME\\n",
	} {
		t.Run(name, func(t *testing.T) {
			values := map[string]string{"VALUE": value}
			if err := Validate(values); err != nil {
				t.Fatal(err)
			}
			rendered, err := RenderUserData(values)
			if err != nil {
				t.Fatal(err)
			}
			var cloud struct {
				Files []struct {
					Content string `yaml:"content"`
				} `yaml:"write_files"`
			}
			if err := yaml.Unmarshal([]byte(rendered), &cloud); err != nil {
				t.Fatal(err)
			}
			if len(cloud.Files) != 1 {
				t.Fatalf("files = %d", len(cloud.Files))
			}
			path := filepath.Join(t.TempDir(), "environment")
			if err := os.WriteFile(path, []byte(cloud.Files[0].Content), 0600); err != nil {
				t.Fatal(err)
			}
			command := exec.Command("sh", "-c", `. "$1"; export VALUE; sh -c 'printf %s "$VALUE"'`, "test", path)
			got, err := command.CombinedOutput()
			if err != nil {
				t.Fatalf("load environment: %v: %s", err, got)
			}
			if string(got) != value {
				t.Fatalf("round trip = %q, want %q", got, value)
			}
		})
	}
}

func TestInvalidEnvironmentCharactersDiagnostic(t *testing.T) {
	for _, value := range []string{"one\x00two", "one\rtwo"} {
		err := Validate(map[string]string{"VALUE": value})
		want := "guest environment value contains unsupported characters\n  variable: VALUE\n  unsupported characters: NUL or carriage return"
		if err == nil || err.Error() != want {
			t.Fatalf("error = %v, want %q", err, want)
		}
	}
}
