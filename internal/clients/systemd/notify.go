// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package systemd

import (
	"errors"
	"io"
	"net"
	"os"
	"strings"
)

const (
	notifySocketEnvironment = "NOTIFY_SOCKET"
	readyNotification       = "READY=1\nSTATUS=vm daemon is accepting requests"
)

// NotifyReady reports service readiness to systemd. It is a no-op when the
// process was not started as a notifying systemd service.
func NotifyReady() error {
	socketName, exists := os.LookupEnv(notifySocketEnvironment)
	if !exists || socketName == "" {
		return nil
	}
	address := notifySocketAddress(socketName)
	connection, err := net.DialUnix("unixgram", nil, address)
	if err != nil {
		return &Error{Operation: OperationNotifyReady, Cause: err}
	}
	written, writeErr := connection.Write([]byte(readyNotification))
	if writeErr == nil && written != len(readyNotification) {
		writeErr = io.ErrShortWrite
	}
	closeErr := connection.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return &Error{Operation: OperationNotifyReady, Cause: err}
	}
	return nil
}

func notifySocketAddress(socketName string) *net.UnixAddr {
	if strings.HasPrefix(socketName, "@") {
		socketName = "\x00" + strings.TrimPrefix(socketName, "@")
	}
	return &net.UnixAddr{Name: socketName, Net: "unixgram"}
}
