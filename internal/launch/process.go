// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package launch

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	process "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"golang.org/x/sys/unix"
)

const stopTimeout = 5 * time.Second

var errUnpublishedPID = errors.New("process has not published its PID")

// Running checks the durable identity; a reused PID is not the managed process.
func Running(ctx context.Context, path string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, failure("inspect process", path, err)
	}
	return running(path)
}
func running(path string) (bool, error) {
	identity, found, err := load(path)
	if err != nil || !found {
		return false, err
	}
	match, _, err := process.Live().Match(identity)
	if err != nil {
		return false, failure("inspect process", path, err)
	}
	return match, nil
}

// Stop sends signals through a pidfd only after verifying its process identity.
// It never signals a PID read from a bare PID file. The record is retained so a
// stale PID file cannot be mistaken for an unrecorded legacy process.
func Stop(ctx context.Context, path string) (returnErr error) {
	unlock, err := lock(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, unlock()) }()
	identity, found, err := load(path)
	if err != nil || !found {
		return err
	}
	return stopIdentity(ctx, identity, path)
}
func stopIdentity(ctx context.Context, identity process.Identity, path string) (returnErr error) {
	ctx, cancel := context.WithTimeout(ctx, 2*stopTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return failure("stop process", path, err)
	}
	fd, err := unix.PidfdOpen(identity.PID, 0)
	if errors.Is(err, unix.ESRCH) {
		return nil
	}
	if err != nil {
		return failure("open process handle", path, err)
	}
	defer func() {
		if err := unix.Close(fd); err != nil {
			returnErr = errors.Join(returnErr, failure("close process handle", path, err))
		}
	}()
	if fd < 0 || fd > math.MaxInt32 {
		return failure("open process handle", path, errors.New("process handle exceeds poll descriptor range"))
	}
	match, _, err := process.Live().Match(identity)
	if err != nil {
		return failure("verify process identity", path, err)
	}
	if !match {
		return nil
	}
	if err := unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
		return failure("terminate process", path, err)
	}
	deadline := time.NewTimer(stopTimeout)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		if _, err := unix.Poll(fds, 0); err != nil && !errors.Is(err, unix.EINTR) {
			return failure("wait for process", path, err)
		}
		if fds[0].Revents&unix.POLLIN != 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return failure("wait for process", path, ctx.Err())
		case <-deadline.C:
			if err := unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
				return failure("kill process", path, err)
			}
			// Continue waiting for confirmed exit; the caller's context bounds this.
		case <-ticker.C:
		}
	}
}
func readPID(path string) (process.Identity, error) {
	data, err := read(path)
	if err != nil {
		return process.Identity{}, err
	}
	if len(data) == 0 {
		return process.Identity{}, errUnpublishedPID
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return process.Identity{}, err
	}
	return process.Live().Identity(pid)
}

// ValidateExisting refuses to take ownership from an unverified PID file.
func ValidateExisting(path, pidFile string) error {
	_, found, err := load(path)
	if err != nil || found {
		return err
	}
	identity, err := readPID(pidFile)
	if errors.Is(err, errUnpublishedPID) {
		// A failed launcher can leave an empty file before publishing its
		// identity. Fence off any in-flight process before allowing cleanup;
		// never adopt or signal a process discovered through this scan.
		return validateUnpublishedPID(pidFile, "/proc")
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return failure("inspect existing process", pidFile, err)
	}
	if identity.State == 'Z' || identity.State == 'X' {
		return nil
	}
	return unrecordedProcess(pidFile)
}

func unrecordedProcess(pidFile string) error {
	return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "existing process has no durable identity", Fields: []diagnostic.Field{{Label: "PID file", Value: pidFile}}, Hint: "stop the VM using the version that launched it before starting it with this version"}
}

func validateUnpublishedPID(pidFile, procRoot string) error {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return failure("inspect unpublished process", pidFile, err)
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid < 1 || !entry.IsDir() {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return failure("inspect unpublished process", pidFile, err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			return failure("inspect unpublished process", pidFile, errors.New("process owner is unavailable"))
		}
		if int64(stat.Uid) != int64(os.Geteuid()) {
			continue
		}
		data, err := os.ReadFile(filepath.Join(procRoot, entry.Name(), "cmdline")) // #nosec G304 -- procRoot is /proc outside package tests
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return failure("inspect unpublished process", pidFile, err)
		}
		for _, argument := range bytes.Split(data, []byte{0}) {
			value := string(argument)
			if value == pidFile || strings.HasSuffix(value, "="+pidFile) {
				return unrecordedProcess(pidFile)
			}
		}
	}
	return nil
}
func read(path string) (data []byte, returnErr error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { returnErr = errors.Join(returnErr, root.Close()) }()
	info, err := root.Lstat(filepath.Base(path))
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected regular file, got %s", info.Mode())
	}
	return root.ReadFile(filepath.Base(path))
}
func load(path string) (process.Identity, bool, error) {
	data, err := read(path)
	if errors.Is(err, os.ErrNotExist) {
		return process.Identity{}, false, nil
	}
	if err != nil {
		return process.Identity{}, false, failure("read process identity", path, err)
	}
	var identity process.Identity
	if err := json.Unmarshal(data, &identity); err != nil {
		return identity, false, failure("decode process identity", path, err)
	}
	if !identity.Complete() {
		return identity, false, failure("validate process identity", path, errors.New("saved identity is incomplete"))
	}
	return identity, true, nil
}
func save(path string, identity process.Identity) (returnErr error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return failure("open identity directory", path, err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			returnErr = errors.Join(returnErr, failure("close identity directory", path, err))
		}
	}()
	data, err := json.Marshal(identity)
	if err != nil {
		return failure("encode process identity", path, err)
	}
	name := ".launch-" + rand.Text()
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return failure("create process identity", path, err)
	}
	defer func() {
		if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			returnErr = errors.Join(returnErr, failure("remove temporary identity", path, err))
		}
	}()
	_, err = file.Write(data)
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err != nil {
		return failure("write process identity", path, err)
	}
	if err := root.Rename(name, filepath.Base(path)); err != nil {
		return failure("publish process identity", path, err)
	}
	directory, err := root.Open(".")
	if err != nil {
		return failure("open identity directory", path, err)
	}
	if err := errors.Join(directory.Sync(), directory.Close()); err != nil {
		return failure("synchronize process identity", path, err)
	}
	return nil
}
func lock(path string) (func() error, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, failure("open process directory", path, err)
	}
	file, err := root.OpenFile(filepath.Base(path)+".lock", os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	closeErr := root.Close()
	if err != nil {
		return nil, failure("open process lock", path, errors.Join(err, closeErr))
	}
	if closeErr != nil {
		return nil, failure("close process directory", path, errors.Join(closeErr, file.Close()))
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, failure("claim process", path, errors.Join(err, file.Close()))
	}
	return func() error {
		if err := errors.Join(unix.Flock(int(file.Fd()), unix.LOCK_UN), file.Close()); err != nil {
			return failure("release process", path, err)
		}
		return nil
	}, nil
}

func removePID(path string) (returnErr error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return failure("open process directory", path, err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			returnErr = errors.Join(returnErr, failure("close process directory", path, err))
		}
	}()
	if err := root.Remove(filepath.Base(path)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return failure("remove stale PID file", path, err)
	}
	return nil
}
