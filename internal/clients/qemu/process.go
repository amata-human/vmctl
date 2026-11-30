// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
)

type osProcess struct{}

func WaitForExit(ctx context.Context, pidFile string) error {
	return osProcess{}.Wait(ctx, pidFile)
}

func ProcessAlive(pidFile string) (bool, error) { return osProcess{}.Alive(pidFile) }

// FindLaunchProcess reports whether an owner-matching QEMU process still
// names every saved runtime locator. It is an ambiguity fence for the window
// before QEMU publishes its final PID file; callers must not adopt or signal a
// PID found through this scan.
func FindLaunchProcess(ctx context.Context, target Target) (bool, error) {
	return findLaunchProcess(ctx, "/proc", os.Geteuid(), target)
}

func findLaunchProcess(ctx context.Context, procRoot string, uid int, target Target) (bool, error) {
	if target.Runtime.PIDFile == "" || target.Runtime.QMPPath == "" {
		return false, errors.New("QEMU launch locator is incomplete")
	}
	if uid < 0 || uint64(uid) > math.MaxUint32 {
		return false, fmt.Errorf("inspect process inventory: effective user ID %d is outside the supported range", uid)
	}
	expectedUID := uint32(uid)
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return false, fmt.Errorf("read process inventory: %w", err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid < 1 || !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return false, fmt.Errorf("inspect process %d owner: %w", pid, err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return false, fmt.Errorf("inspect process %d owner: filesystem identity is unavailable", pid)
		}
		if stat.Uid != expectedUID {
			continue
		}
		commandLine, err := os.ReadFile(filepath.Join(procRoot, entry.Name(), "cmdline")) // #nosec G304 -- procRoot is fixed to procfs outside package-local tests
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return false, fmt.Errorf("inspect process %d command line: %w", pid, err)
		}
		arguments := bytes.Split(bytes.TrimSuffix(commandLine, []byte{0}), []byte{0})
		if launchArgumentsMatch(arguments, target) {
			return true, nil
		}
	}
	return false, nil
}

func launchArgumentsMatch(arguments [][]byte, target Target) bool {
	if len(arguments) == 0 || !strings.HasPrefix(filepath.Base(string(arguments[0])), "qemu-system-") {
		return false
	}
	if !hasExactArgument(arguments, "-pidfile", target.Runtime.PIDFile) ||
		!hasQMPArgument(arguments, target.Runtime.QMPPath) {
		return false
	}
	if target.Runtime.LogPath != "" && !hasExactArgument(arguments, "-D", target.Runtime.LogPath) {
		return false
	}
	return target.Name == "" || hasExactArgument(arguments, "-name", target.Name)
}

func hasExactArgument(arguments [][]byte, option, expected string) bool {
	for index := 0; index+1 < len(arguments); index++ {
		if string(arguments[index]) == option && string(arguments[index+1]) == expected {
			return true
		}
	}
	return false
}

func hasQMPArgument(arguments [][]byte, expectedPath string) bool {
	prefix := "unix:" + expectedPath
	for index := 0; index+1 < len(arguments); index++ {
		if string(arguments[index]) != "-qmp" {
			continue
		}
		value := string(arguments[index+1])
		return value == prefix || strings.HasPrefix(value, prefix+",")
	}
	return false
}

// InspectProcess returns the identity of the exact QEMU process named by an
// owner-controlled PID file. A PID occupied by another command is not alive
// for this runtime.
func InspectProcess(pidFile string) (runtimeprocess.Identity, bool, error) {
	pid, err := readPID(pidFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return runtimeprocess.Identity{}, false, nil
		}
		return runtimeprocess.Identity{}, false, err
	}
	matches, err := processMatches(pid, pidFile)
	if err != nil || !matches {
		return runtimeprocess.Identity{}, matches, err
	}
	identity, err := runtimeprocess.Live().Identity(pid)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return runtimeprocess.Identity{}, false, nil
		}
		return runtimeprocess.Identity{}, false, err
	}
	if identity.State == 'Z' || identity.State == 'X' || identity.State == 'x' {
		return identity, false, nil
	}
	return identity, true, nil
}

func (osProcess) Alive(pidFile string) (bool, error) {
	pid, err := readPID(pidFile)
	if err != nil {
		// QEMU removes its PID file when it exits. A missing file therefore
		// describes a stopped runtime and must remain reconcilable; malformed
		// or unreadable PID files still surface as errors.
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	return processMatches(pid, pidFile)
}

func (osProcess) Wait(ctx context.Context, pidFile string) error {
	pid, err := readPID(pidFile)
	if err != nil {
		return err
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		matches, err := processMatches(pid, pidFile)
		if err != nil {
			return err
		}
		if !matches {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for QEMU process %d: %w", pid, ctx.Err())
		case <-ticker.C:
		}
	}
}

func readPID(pidFile string) (int, error) {
	data, err := os.ReadFile(pidFile) // #nosec G304 -- pidFile is fixed beneath the validated owner-only QEMU runtime directory
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid < 1 {
		return 0, fmt.Errorf("%w: %s", ErrInvalidPIDFile, pidFile)
	}
	return pid, nil
}

func processMatches(pid int, pidFile string) (bool, error) {
	if err := syscall.Kill(pid, 0); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return false, nil
		}
		if !errors.Is(err, syscall.EPERM) {
			return false, err
		}
	}
	commandLine, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	arguments := bytes.Split(bytes.TrimSuffix(commandLine, []byte{0}), []byte{0})
	if len(arguments) == 0 || !strings.Contains(string(arguments[0]), "qemu-system-") {
		return false, nil
	}
	for index := 0; index+1 < len(arguments); index++ {
		if string(arguments[index]) == "-pidfile" && string(arguments[index+1]) == pidFile {
			return true, nil
		}
	}
	return false, nil
}
