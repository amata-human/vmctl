// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"sync"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"golang.org/x/sys/unix"
)

var errConsoleDetach = errors.New("detach from machine console")

const consoleEscapeHelp = "\r\nSupported escape sequences:\r\n  ~.  disconnect\r\n  ~~  send the escape character\r\n  ~?  show this help\r\n"

func (c *CLI) machineConsole(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("machine", "vm machine console", "vm machine console <machine>"))
	}
	if err := c.connectMachineConsole(ctx, args[0]); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) connectMachineConsole(ctx context.Context, target string) error {
	service := c.machineApplicationService()
	if service.Console == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine interactive console capability is unavailable"}
	}
	response, err := service.Console(ctx, app.MachineTargetRequest{Target: target})
	if err != nil {
		return err
	}
	if err := attachMachineConsole(ctx, response.Machine.Name, response.Connection, c.Stdin, c.Stdout, c.Stderr); err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine interactive console ended unexpectedly",
			Fields: []diagnostic.Field{{Label: "machine", Value: response.Machine.Name}}, Cause: err,
		}
	}
	return nil
}

func attachMachineConsole(ctx context.Context, machine string, connection io.ReadWriteCloser, input io.Reader, output, notices io.Writer) (returnErr error) {
	if terminalOutput, ok := consoleTUIOutput(input, output); ok {
		defer func() {
			if _, writeErr := fmt.Fprintf(notices, "Connection to %s closed.\n", machine); writeErr != nil {
				returnErr = errors.Join(returnErr, outputWriteError("standard error", writeErr))
			}
		}()
		return runConsoleTUI(ctx, machine, connection, input, terminalOutput)
	}
	if _, err := fmt.Fprintf(notices, "Connected to %s. Escape character is '~'.\n", machine); err != nil {
		return errors.Join(outputWriteError("standard error", err), connection.Close())
	}
	restore, err := makeRawTerminal(input)
	if err != nil {
		return errors.Join(fmt.Errorf("enter raw terminal mode: %w", err), connection.Close())
	}
	defer func() {
		if _, writeErr := fmt.Fprintf(notices, "\r\nConnection to %s closed.\r\n", machine); writeErr != nil {
			returnErr = errors.Join(returnErr, outputWriteError("standard error", writeErr))
		}
		if restoreErr := restore(); restoreErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("restore terminal mode: %w", restoreErr))
		}
	}()

	return runConsoleSession(ctx, connection, input, output, notices)
}

type consoleTransferResult struct {
	err error
}

func runConsoleSession(ctx context.Context, connection io.ReadWriteCloser, input io.Reader, output, notices io.Writer) error {
	sessionCtx, cancelSession := context.WithCancel(ctx)
	defer cancelSession()
	input = contextConsoleInput(sessionCtx, input)
	results := make(chan consoleTransferResult, 2)
	go func() {
		_, err := io.Copy(output, connection)
		results <- consoleTransferResult{err: err}
	}()
	go func() {
		results <- consoleTransferResult{err: copyConsoleInput(input, connection, notices)}
	}()

	var closeOnce sync.Once
	var closeErr error
	closeConnection := func() error {
		closeOnce.Do(func() { closeErr = connection.Close() })
		if errors.Is(closeErr, net.ErrClosed) {
			return nil
		}
		return closeErr
	}
	var sessionErr error
	select {
	case <-ctx.Done():
		sessionErr = ctx.Err()
	case result := <-results:
		sessionErr = consoleTransferError(result.err, false)
		if ctx.Err() != nil {
			sessionErr = errors.Join(ctx.Err(), sessionErr)
		}
	}
	cancelSession()
	connectionCloseErr := closeConnection()
	second := <-results
	return errors.Join(sessionErr, consoleTransferError(second.err, true), connectionCloseErr)
}

func consoleTransferError(err error, closing bool) error {
	if err == nil || errors.Is(err, io.EOF) || errors.Is(err, errConsoleDetach) || errors.Is(err, context.Canceled) {
		return nil
	}
	if closing && (errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe)) {
		return nil
	}
	return err
}

type pollingConsoleReader struct {
	ctx    context.Context
	source io.Reader
	fd     uintptr
}

func contextConsoleInput(ctx context.Context, input io.Reader) io.Reader {
	file, ok := input.(interface{ Fd() uintptr })
	if !ok {
		return input
	}
	return pollingConsoleReader{ctx: ctx, source: input, fd: file.Fd()}
}

func (r pollingConsoleReader) Read(buffer []byte) (int, error) {
	pollFD, err := consolePollFD(r.fd)
	if err != nil {
		return 0, err
	}
	for {
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		descriptors := []unix.PollFd{{Fd: pollFD, Events: unix.POLLIN}}
		ready, err := unix.Poll(descriptors, 100)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if ready == 0 {
			continue
		}
		if err := r.ctx.Err(); err != nil {
			return 0, err
		}
		return r.source.Read(buffer)
	}
}

func consolePollFD(fd uintptr) (int32, error) {
	if fd > math.MaxInt32 {
		return -1, fmt.Errorf("console terminal file descriptor %d exceeds poll limit %d", fd, math.MaxInt32)
	}
	return int32(fd), nil // #nosec G115 -- the range check above guarantees this conversion
}

func copyConsoleInput(input io.Reader, output io.Writer, notices io.Writer) error {
	buffer := make([]byte, 32*1024)
	atLineStart := true
	escapePending := false
	for {
		count, readErr := input.Read(buffer)
		outbound := make([]byte, 0, count+1)
		for _, value := range buffer[:count] {
			if escapePending {
				switch value {
				case '.':
					if err := writeConsoleBytes(output, outbound); err != nil {
						return err
					}
					return errConsoleDetach
				case '~':
					outbound = append(outbound, '~')
					atLineStart = false
				case '?':
					if err := writeConsoleBytes(output, outbound); err != nil {
						return err
					}
					outbound = outbound[:0]
					if _, err := io.WriteString(notices, consoleEscapeHelp); err != nil {
						return outputWriteError("standard error", err)
					}
					atLineStart = true
				default:
					outbound = append(outbound, '~', value)
					atLineStart = consoleLineEnd(value)
				}
				escapePending = false
				continue
			}
			if atLineStart && value == '~' {
				escapePending = true
				continue
			}
			outbound = append(outbound, value)
			atLineStart = consoleLineEnd(value)
		}
		if errors.Is(readErr, io.EOF) && escapePending {
			outbound = append(outbound, '~')
			escapePending = false
		}
		if err := writeConsoleBytes(output, outbound); err != nil {
			return err
		}
		if readErr != nil {
			return readErr
		}
	}
}

func writeConsoleBytes(output io.Writer, data []byte) error {
	if len(data) == 0 {
		return nil
	}
	written, err := output.Write(data)
	if err == nil && written != len(data) {
		err = io.ErrShortWrite
	}
	return err
}

func consoleLineEnd(value byte) bool {
	return value == '\r' || value == '\n'
}

func makeRawTerminal(input io.Reader) (func() error, error) {
	file, ok := input.(interface{ Fd() uintptr })
	if !ok {
		return func() error { return nil }, nil
	}
	fd := int(file.Fd())
	original, err := unix.IoctlGetTermios(fd, unix.TCGETS)
	if errors.Is(err, unix.ENOTTY) || errors.Is(err, unix.EINVAL) {
		return func() error { return nil }, nil
	}
	if err != nil {
		return nil, err
	}
	raw := *original
	raw.Iflag &^= unix.IGNBRK | unix.BRKINT | unix.PARMRK | unix.ISTRIP | unix.INLCR | unix.IGNCR | unix.ICRNL | unix.IXON
	raw.Oflag &^= unix.OPOST
	raw.Lflag &^= unix.ECHO | unix.ECHONL | unix.ICANON | unix.ISIG | unix.IEXTEN
	raw.Cflag &^= unix.CSIZE | unix.PARENB
	raw.Cflag |= unix.CS8
	raw.Cc[unix.VMIN] = 1
	raw.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, unix.TCSETS, &raw); err != nil {
		return nil, err
	}
	return func() error { return unix.IoctlSetTermios(fd, unix.TCSETS, original) }, nil
}
