// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestProcessAliveTreatsMissingPIDFileAsStopped(t *testing.T) {
	alive, err := ProcessAlive(filepath.Join(t.TempDir(), "qemu.pid"))
	if err != nil || alive {
		t.Fatalf("ProcessAlive() = %t, %v; want stopped runtime", alive, err)
	}
}

func TestProcessAliveStillRejectsInvalidPIDFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qemu.pid")
	if err := os.WriteFile(path, []byte("not-a-pid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ProcessAlive(path); !errors.Is(err, ErrInvalidPIDFile) {
		t.Fatalf("ProcessAlive() error = %v, want ErrInvalidPIDFile", err)
	}
}

func TestFindLaunchProcessMatchesExactOwnedRuntime(t *testing.T) {
	procRoot := t.TempDir()
	target := Target{Name: "node", Runtime: Runtime{
		PIDFile: "/run/user/1000/vm/machine/qemu.pid",
		QMPPath: "/run/user/1000/vm/machine/qmp.sock",
		LogPath: "/run/user/1000/vm/machine/qemu.log",
	}}
	writeProcessCommandLine(t, procRoot, 4242, []string{
		"qemu-system-x86_64", "-name", target.Name,
		"-pidfile", target.Runtime.PIDFile,
		"-qmp", "unix:" + target.Runtime.QMPPath + ",server=on,wait=off",
		"-D", target.Runtime.LogPath,
	})

	present, err := findLaunchProcess(t.Context(), procRoot, os.Geteuid(), target)
	if err != nil || !present {
		t.Fatalf("findLaunchProcess() = %t, %v; want exact owned QEMU candidate", present, err)
	}

	wrongQMP := target
	wrongQMP.Runtime.QMPPath = "/run/user/1000/vm/other/qmp.sock"
	present, err = findLaunchProcess(t.Context(), procRoot, os.Geteuid(), wrongQMP)
	if err != nil || present {
		t.Fatalf("findLaunchProcess() with another QMP path = %t, %v; want no candidate", present, err)
	}
}

func TestFindLaunchProcessRejectsUnrelatedExecutable(t *testing.T) {
	procRoot := t.TempDir()
	target := Target{Name: "node", Runtime: Runtime{PIDFile: "/runtime/qemu.pid", QMPPath: "/runtime/qmp.sock"}}
	writeProcessCommandLine(t, procRoot, 4242, []string{
		"unrelated-command", "-name", target.Name,
		"-pidfile", target.Runtime.PIDFile, "-qmp", "unix:" + target.Runtime.QMPPath,
	})
	present, err := findLaunchProcess(t.Context(), procRoot, os.Geteuid(), target)
	if err != nil || present {
		t.Fatalf("findLaunchProcess() = %t, %v; want unrelated command rejected", present, err)
	}
}

func writeProcessCommandLine(t *testing.T, procRoot string, pid int, arguments []string) {
	t.Helper()
	directory := filepath.Join(procRoot, strconv.Itoa(pid))
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	encoded := make([][]byte, 0, len(arguments))
	for _, argument := range arguments {
		encoded = append(encoded, []byte(argument))
	}
	commandLine := append(bytes.Join(encoded, []byte{0}), 0)
	if err := os.WriteFile(filepath.Join(directory, "cmdline"), commandLine, 0o600); err != nil {
		t.Fatal(err)
	}
}
