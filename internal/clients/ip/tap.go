// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ip

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"unsafe"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

func (c *Live) OpenTap(ctx context.Context, namespacePID int, tap string) (tapFile *os.File, returnErr error) {
	sockets, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_DGRAM, 0)
	if err != nil {
		return nil, err
	}
	parent := os.NewFile(uintptr(sockets[0]), "tap-fd-parent")
	child := os.NewFile(uintptr(sockets[1]), "tap-fd-child")
	defer func() {
		cleanupErr := errors.Join(parent.Close(), child.Close())
		if cleanupErr == nil {
			return
		}
		if tapFile != nil {
			cleanupErr = errors.Join(cleanupErr, tapFile.Close())
			tapFile = nil
		}
		returnErr = errors.Join(returnErr, fmt.Errorf("close TAP helper descriptors: %w", cleanupErr))
	}()
	executable, err := os.Executable()
	if err != nil {
		return nil, err
	}
	arguments := []string{"--target", strconv.Itoa(namespacePID), "--user", "--preserve-credentials", "--net", "--", executable, "_tap-open", tap, "3"}
	if _, err := action.DoValue(ctx, "open TAP interface", func() ([]byte, error) {
		return c.commandRunner().Output(ctx, subprocess.Spec{Operation: "open TAP interface", Executable: "nsenter", Arguments: arguments, ExtraFiles: []*os.File{child}})
	}); err != nil {
		return nil, fmt.Errorf("open TAP helper: %w", err)
	}
	message := make([]byte, 1)
	control := make([]byte, syscall.CmsgSpace(4))
	_, controlBytes, _, _, err := syscall.Recvmsg(sockets[0], message, control, 0)
	if err != nil {
		return nil, err
	}
	messages, err := syscall.ParseSocketControlMessage(control[:controlBytes])
	if err != nil || len(messages) != 1 {
		return nil, fmt.Errorf("TAP helper returned no file descriptor")
	}
	fds, err := syscall.ParseUnixRights(&messages[0])
	if err != nil || len(fds) != 1 {
		return nil, fmt.Errorf("TAP helper returned invalid file descriptor")
	}
	tapFile = os.NewFile(uintptr(fds[0]), tap)
	if tapFile == nil {
		return nil, errors.New("TAP helper returned an unusable file descriptor")
	}
	return tapFile, nil
}

func SendTapFile(tap string, socketFD int) (returnErr error) {
	file, err := os.OpenFile("/dev/net/tun", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, fmt.Errorf("close TAP device: %w", closeErr))
		}
	}()
	request := make([]byte, 40)
	copy(request[:16], tap)
	*(*uint16)(unsafe.Pointer(&request[16])) = 0x0002 | 0x1000                                                     // #nosec G103 -- audited Linux ifreq layout for IFF_TAP | IFF_NO_PI
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, file.Fd(), 0x400454ca, uintptr(unsafe.Pointer(&request[0]))) // #nosec G103 -- audited TUNSETIFF syscall boundary
	if errno != 0 {
		return errno
	}
	return syscall.Sendmsg(socketFD, []byte{1}, syscall.UnixRights(int(file.Fd())), nil, 0)
}
