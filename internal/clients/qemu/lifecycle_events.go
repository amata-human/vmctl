// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func LifecycleSocket(qmp string) string { return filepath.Join(filepath.Dir(qmp), "lifecycle.sock") }

type MachinePowerState string

const (
	MachinePowerOn     MachinePowerState = "on"
	MachinePowerOff    MachinePowerState = "off"
	MachinePowerPaused MachinePowerState = "paused"
)

type LifecycleKind string

const (
	LifecycleReset   LifecycleKind = "reset"
	LifecycleStopped LifecycleKind = "stopped"
	LifecyclePaused  LifecycleKind = "paused"
	LifecycleResumed LifecycleKind = "resumed"
)

type LifecycleObservation struct {
	Kind  LifecycleKind
	Power MachinePowerState
}

// WatchLifecycle uses the dedicated monitor created for authorized observers.
// It keeps RESET separate from STOP/RESUME and never infers shutdown from EOF.
func WatchLifecycle(ctx context.Context, socket string, ready func(MachinePowerState) error, emit func(LifecycleObservation) error) (returnErr error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
	if err != nil {
		return lifecycleObservationError(err)
	}
	defer func() {
		if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			returnErr = errors.Join(returnErr, lifecycleObservationError(err))
		}
	}()
	closed := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() { closed <- conn.Close() })
	defer func() {
		if !stop() {
			if err := <-closed; err != nil && !errors.Is(err, net.ErrClosed) {
				returnErr = errors.Join(returnErr, err)
			}
		}
	}()
	decoder, encoder := json.NewDecoder(conn), json.NewEncoder(conn)
	var hello map[string]json.RawMessage
	if err := decoder.Decode(&hello); err != nil {
		return lifecycleObservationError(err)
	}
	if _, ok := hello["QMP"]; !ok {
		return lifecycleObservationError(errors.New("missing QMP greeting"))
	}
	shutdown := false
	power := MachinePowerOn
	handle := func(frame map[string]json.RawMessage) error {
		var name string
		if err := json.Unmarshal(frame["event"], &name); err != nil {
			return lifecycleObservationError(err)
		}
		var event LifecycleObservation
		switch name {
		case "RESET":
			event.Kind, event.Power = LifecycleReset, power
		case "SHUTDOWN":
			event.Kind, event.Power = LifecycleStopped, MachinePowerOff
			shutdown = true
		case "STOP":
			event.Kind, event.Power = LifecyclePaused, MachinePowerPaused
		case "RESUME":
			event.Kind, event.Power = LifecycleResumed, MachinePowerOn
		default:
			return nil
		}
		power = event.Power
		return emit(event)
	}
	command := func(name string) (json.RawMessage, error) {
		if err := encoder.Encode(map[string]string{"execute": name}); err != nil {
			return nil, lifecycleObservationError(err)
		}
		for {
			var frame map[string]json.RawMessage
			if err := decoder.Decode(&frame); err != nil {
				return nil, lifecycleObservationError(err)
			}
			if _, ok := frame["event"]; ok {
				if err := handle(frame); err != nil {
					return nil, err
				}
				continue
			}
			if raw, ok := frame["return"]; ok {
				return raw, nil
			}
			return nil, lifecycleObservationError(errors.New("QMP lifecycle query was rejected"))
		}
	}
	if _, err := command("qmp_capabilities"); err != nil {
		return err
	}
	status, err := command("query-status")
	if err != nil {
		return err
	}
	var state struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(status, &state); err != nil {
		return lifecycleObservationError(err)
	}
	power = MachinePowerOn
	switch state.Status {
	case "running":
	case "paused", "prelaunch":
		power = MachinePowerPaused
	case "shutdown":
		power = MachinePowerOff
	default:
		return lifecycleObservationError(fmt.Errorf("unsupported QMP run state %q", state.Status))
	}
	if err := ready(power); err != nil {
		return err
	}
	for {
		var frame map[string]json.RawMessage
		if err := decoder.Decode(&frame); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if errors.Is(err, io.EOF) && shutdown {
				return nil
			}
			return lifecycleObservationError(err)
		}
		if _, ok := frame["event"]; !ok {
			return lifecycleObservationError(errors.New("unexpected QMP lifecycle response"))
		}
		if err := handle(frame); err != nil {
			return err
		}
	}
}
func lifecycleObservationError(cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine lifecycle observation failed", Cause: cause}
}
