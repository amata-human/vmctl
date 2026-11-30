// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"golang.org/x/sys/unix"
)

// interruptibleRequestOutputs gives received pipes independent, pollable file
// descriptions. Changing flags on the SCM_RIGHTS descriptors themselves would
// also change the client's descriptors. A dead client must not leave a daemon
// goroutine blocked writing to a pipe held open by the client's wrapper.
func interruptibleRequestOutputs(ctx context.Context, files []*os.File) (func() error, error) {
	var outputs []*os.File
	for index := 1; index < len(files); index++ {
		info, err := files[index].Stat()
		if err != nil {
			return nil, requestStreamError("inspect", err)
		}
		if info.Mode()&os.ModeNamedPipe == 0 {
			continue
		}
		output, err := os.OpenFile(fmt.Sprintf("/proc/self/fd/%d", files[index].Fd()), os.O_WRONLY|unix.O_NONBLOCK, 0)
		if err != nil {
			return nil, requestStreamError("open cancellable pipe", err)
		}
		original := files[index]
		files[index] = output
		if err := original.Close(); err != nil {
			return nil, requestStreamError("close received pipe", err)
		}
		outputs = append(outputs, output)
	}
	var interruptErr error
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		defer close(done)
		for _, output := range outputs {
			if err := output.SetWriteDeadline(time.Now()); err != nil && !errors.Is(err, os.ErrClosed) {
				interruptErr = errors.Join(interruptErr, requestStreamError("interrupt output", err))
			}
		}
	})
	return func() error {
		if !stop() {
			<-done
		}
		return interruptErr
	}, nil
}

func requestStreamError(operation string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "vm daemon request output could not be prepared", Fields: []diagnostic.Field{{Label: "operation", Value: operation}}, Cause: cause}
}
