// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package host

import (
	"github.com/NVIDIA/vmctl/internal/nativeqemu"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDoctorVerifiesSelectedRuntimeInsteadOfPATH(t *testing.T) {
	dir := t.TempDir()
	id := strings.Repeat("a", 64)
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0755); err != nil {
		t.Fatal(err)
	}
	for _, isa := range []string{"x86_64", "aarch64"} {
		if err := os.WriteFile(filepath.Join(dir, "bin", "qemu-system-"+isa), []byte("fixture"), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := nativeqemu.WriteManifest(t.Context(), dir, id, "11.1.0"); err != nil {
		t.Fatal(err)
	}
	inspect := QEMUInspector(dir, id)
	path, err := inspect(t.Context(), "qemu-system-x86_64")
	if err != nil || path != filepath.Join(dir, "bin", "qemu-system-x86_64") {
		t.Fatalf("selected runtime = %q: %v", path, err)
	}
	if err := os.WriteFile(path, []byte("changed"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := inspect(t.Context(), "qemu-system-x86_64"); err == nil {
		t.Fatal("doctor accepted changed runtime")
	}
}
