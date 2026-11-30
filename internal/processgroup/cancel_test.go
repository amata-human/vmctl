// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package processgroup

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCancellationTerminatesCompleteProcessGroup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	command := exec.CommandContext(ctx, "sh", "-c", "sleep 60 & printf '%s\\n' $!; wait")
	ConfigureCancellation(command)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatal(errors.Join(err, command.Process.Kill(), command.Wait()))
	}
	childPID, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(errors.Join(err, command.Process.Kill(), command.Wait()))
	}
	cancel()
	if err := command.Wait(); err == nil {
		t.Fatal("canceled process group exited successfully")
	}
	deadline := time.Now().Add(5 * time.Second)
	for processExists(childPID) {
		if time.Now().After(deadline) {
			t.Fatalf("child process %d survived request cancellation", childPID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func processExists(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		return !errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
	}
	fields := strings.Fields(string(data))
	return len(fields) < 3 || fields[2] != "Z"
}
