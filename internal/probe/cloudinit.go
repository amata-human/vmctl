// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package probe

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

type CloudInitProvider struct {
	Dialer       unixDialer
	OpenFile     func(string) (io.ReadCloser, error)
	Stat         func(string) (os.FileInfo, error)
	PollInterval time.Duration
}

func (p CloudInitProvider) Check(ctx context.Context, machine domain.Machine, spec domain.ProbeSpec) (domain.ProbeObservation, error) {
	if machine.Runtime == nil || machine.Runtime.SerialPath == "" {
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "cloud-init serial transport is not exposed"}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "cloud-init readiness transport is not exposed",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   "run 'vm inspect " + machine.Name + "' and inspect the machine console",
			Cause:  classifyProviderFailure(ErrDependencyUnavailable, nil),
		}
	}
	reader, follow, err := p.open(ctx, machine.Runtime.SerialPath)
	if err != nil {
		detail, cause := connectionReason(ctx, err)
		kind := error(ErrTransportUnavailable)
		if errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrInvalid) || errors.Is(err, ErrDependencyUnavailable) {
			kind = ErrDependencyUnavailable
		}
		return domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: detail}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "cloud-init readiness transport could not be opened", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "expected path", Value: machine.Runtime.SerialPath}}, Cause: classifyProviderFailure(kind, cause)}
	}
	if conn, ok := reader.(net.Conn); ok {
		if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
			if err := conn.SetReadDeadline(deadline); err != nil {
				observation := domain.ProbeObservation{Status: domain.ProbeUnavailable, Detail: "cloud-init readiness check setup failed"}
				failure := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "cloud-init readiness check could not be configured", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: classifyProviderFailure(ErrDependencyUnavailable, err)}
				return closeProbeResource(observation, failure, reader, "cloud-init readiness transport")
			}
		}
	}
	observation, readErr := p.read(ctx, reader, follow, spec)
	return closeProbeResource(observation, readErr, reader, "cloud-init readiness transport")
}

func (p CloudInitProvider) open(ctx context.Context, path string) (io.ReadCloser, bool, error) {
	if p.OpenFile != nil {
		file, err := p.OpenFile(path)
		return file, true, err
	}
	if p.Dialer != nil {
		conn, err := p.Dialer.DialContext(ctx, "unix", path)
		return conn, false, err
	}
	stat := p.Stat
	if stat == nil {
		stat = os.Stat
	}
	info, err := stat(path)
	if err != nil {
		return nil, false, err
	}
	if info.Mode()&os.ModeSocket != 0 {
		conn, dialErr := (&net.Dialer{}).DialContext(ctx, "unix", path)
		return conn, false, dialErr
	}
	if !info.Mode().IsRegular() {
		return nil, false, classifyProviderFailure(ErrDependencyUnavailable, errors.New("serial transport is not a regular file or socket"))
	}
	file, err := os.Open(path) // #nosec G304 -- path is the resolved guest serial transport selected by the probe configuration
	return file, true, err
}

func (p CloudInitProvider) read(ctx context.Context, reader io.Reader, follow bool, spec domain.ProbeSpec) (domain.ProbeObservation, error) {
	interval := p.PollInterval
	if interval <= 0 {
		interval = 20 * time.Millisecond
	}
	waitForData := func() bool {
		timer := time.NewTimer(interval)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		}
	}
	windowLimit := len(spec.SuccessMarker)
	if len(spec.FailureMarker) > windowLimit {
		windowLimit = len(spec.FailureMarker)
	}
	buffer := make([]byte, 1024)
	window := make([]byte, 0, windowLimit+1024)
	for {
		count, readErr := reader.Read(buffer)
		if count > 0 {
			window = append(window, buffer[:count]...)
			if spec.FailureMarker != "" && bytes.Contains(window, []byte(spec.FailureMarker)) {
				return domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: "cloud-init failure marker received"}, nil
			}
			if spec.SuccessMarker != "" && bytes.Contains(window, []byte(spec.SuccessMarker)) {
				return domain.ProbeObservation{Status: domain.ProbeHealthy, Detail: "cloud-init success marker received"}, nil
			}
			if len(window) > windowLimit {
				window = append([]byte(nil), window[len(window)-windowLimit:]...)
			}
		}
		if errors.Is(readErr, io.EOF) && follow {
			if waitForData() {
				continue
			}
			detail, contextErr := probeContextReason(ctx)
			return domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: detail}, &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: "cloud-init readiness check timed out", Cause: classifyProviderFailure(ErrTransportUnavailable, contextErr)}
		}
		if readErr != nil {
			if ctx.Err() != nil {
				detail, contextErr := probeContextReason(ctx)
				return domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: detail}, &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: "cloud-init readiness check timed out", Cause: classifyProviderFailure(ErrTransportUnavailable, diagnostic.WithRelated(contextErr, readErr))}
			}
			return domain.ProbeObservation{Status: domain.ProbeUnhealthy, Detail: "serial connection closed before a readiness marker"}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "cloud-init readiness transport closed before reporting readiness", Cause: classifyProviderFailure(ErrTransportUnavailable, readErr)}
		}
	}
}
