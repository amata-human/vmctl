// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package readiness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
)

type Dialer interface {
	DialContext(context.Context, uint32, uint32) (net.Conn, error)
}

type SSH struct {
	Dialer        Dialer
	RetryInterval time.Duration
}

func (s SSH) Wait(ctx context.Context, machine domain.Machine) error {
	interval := s.RetryInterval
	if interval == 0 {
		interval = time.Second
	}
	seenInstaller := false
	seenReboot := false
	for {
		conn, err := s.Dialer.DialContext(ctx, machine.VsockCID, 22)
		if err == nil {
			if deadlineErr := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); deadlineErr != nil {
				closeErr := conn.Close()
				return fmt.Errorf("configure SSH readiness deadline: %w", errors.Join(deadlineErr, closeErr))
			}
			banner := make([]byte, 4)
			_, readErr := io.ReadFull(conn, banner)
			if closeErr := conn.Close(); readErr == nil {
				readErr = closeErr
			}
			if readErr == nil && strings.HasPrefix(string(banner), "SSH-") {
				if !machine.BootOnceNetwork || seenReboot {
					return nil
				}
				seenInstaller = true
			} else if seenInstaller {
				seenReboot = true
			}
		} else if seenInstaller {
			seenReboot = true
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("wait for machine %q readiness: %w", machine.Name, ctx.Err())
		case <-timer.C:
		}
	}
}
