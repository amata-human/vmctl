// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package process observes durable process identities used during runtime
// reconciliation. A Linux PID is never treated as identity without the
// process start time and the host boot that allocated it.
package process

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
)

const hostBootIDPath = "/proc/sys/kernel/random/boot_id"

// Identity distinguishes one allocation of a PID on one host boot.
type Identity struct {
	PID        int
	StartTime  uint64
	HostBootID string
	State      byte
}

func (i Identity) Complete() bool {
	return i.PID > 0 && i.StartTime > 0 && strings.TrimSpace(i.HostBootID) != ""
}

// Inspector reads process identity from procfs. ReadFile is injectable for
// deterministic tests; a nil reader uses os.ReadFile.
type Inspector struct {
	ReadFile func(string) ([]byte, error)
}

func Live() Inspector { return Inspector{ReadFile: os.ReadFile} }

func (i Inspector) Identity(pid int) (Identity, error) {
	if pid < 1 {
		return Identity{}, fmt.Errorf("invalid process PID %d", pid)
	}
	readFile := i.ReadFile
	if readFile == nil {
		readFile = os.ReadFile
	}
	boot, err := readFile(hostBootIDPath)
	if err != nil {
		return Identity{}, fmt.Errorf("read host boot identity: %w", err)
	}
	hostBootID := strings.TrimSpace(string(boot))
	if hostBootID == "" {
		return Identity{}, errors.New("host boot identity is empty")
	}
	statPath := fmt.Sprintf("/proc/%d/stat", pid)
	stat, err := readFile(statPath)
	if err != nil {
		return Identity{}, fmt.Errorf("read process %d start time: %w", pid, err)
	}
	startTime, state, err := parseStat(stat)
	if err != nil {
		return Identity{}, fmt.Errorf("read process %d start time: %w", pid, err)
	}
	return Identity{PID: pid, StartTime: startTime, HostBootID: hostBootID, State: state}, nil
}

// Match reports whether expected still identifies the same process. Missing
// processes and identity mismatches are ordinary negative observations.
func (i Inspector) Match(expected Identity) (bool, Identity, error) {
	if !expected.Complete() {
		return false, Identity{}, errors.New("saved process identity is incomplete")
	}
	observed, err := i.Identity(expected.PID)
	if err != nil {
		// A process can exit after procfs opens its stat file but before the
		// read completes. Linux reports ESRCH in that case rather than ENOENT.
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
			return false, Identity{}, nil
		}
		return false, Identity{}, err
	}
	if observed.State == 'Z' || observed.State == 'X' || observed.State == 'x' {
		return false, observed, nil
	}
	return observed.StartTime == expected.StartTime && observed.HostBootID == expected.HostBootID, observed, nil
}

func parseStat(stat []byte) (uint64, byte, error) {
	// /proc/<pid>/stat field 2 is parenthesized and may itself contain spaces
	// or closing parentheses. The last ") " terminates it; field 3 follows.
	end := strings.LastIndex(string(stat), ") ")
	if end < 0 {
		return 0, 0, errors.New("process stat has no command terminator")
	}
	fields := strings.Fields(string(stat[end+2:]))
	// starttime is field 22, therefore index 19 in the field-3 suffix.
	if len(fields) <= 19 {
		return 0, 0, errors.New("process stat omits start time")
	}
	if len(fields[0]) != 1 {
		return 0, 0, errors.New("process stat has invalid state")
	}
	startTime, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || startTime == 0 {
		if err == nil {
			err = errors.New("process start time is zero")
		}
		return 0, 0, err
	}
	return startTime, fields[0][0], nil
}
