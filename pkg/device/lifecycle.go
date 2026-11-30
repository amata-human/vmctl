// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"context"
	"io"
)

// HostEvent describes VM power behavior, independently of PCI function reset,
// guest software, peer connectivity, or guest readiness.
type HostEvent string

const (
	HostPowerOn HostEvent = "power_on"
	HostReset   HostEvent = "reset"
)

// ChipPower is a daemon-owned capability for one locally attached chip VM.
// It remains usable while that VM is off. It cannot address other machines.
type ChipPower interface {
	// EnsureOn starts an off chip with its existing configuration. A running or
	// paused chip is unchanged. Success means the power operation completed,
	// not that the guest is ready. Cancellation interrupts pending work.
	EnsureOn(context.Context) error
}

// ChipControl extends a power handle with scoped capabilities.
// Implementations check explicit grants or declared device capabilities. Obtaining
// a handle grants no additional authority. Use these methods only from cancellable workers.
type ChipControl interface {
	ChipPower
	// Reset performs a forced restart using the managed machine lifecycle.
	// It never replays an interrupted request. Completion does not mean guest readiness.
	Reset(context.Context) error
	// State returns observed power and the current runtime generation. It does
	// not infer shutdown from a disconnected console or unavailable guest agent.
	State(context.Context) (ChipState, error)
	// Console opens an exclusive bidirectional serial session. The caller must
	// close it. Cancellation, revocation, or runtime replacement ends the stream.
	// Reconnect explicitly after a restart; input is never replayed.
	Console(context.Context) (io.ReadWriteCloser, error)
}

// ChipPowerController is available to devices that declare ControlPower on
// their chip endpoint. PowerOff removes power through the managed lifecycle;
// EnsureOn and Reset start and cycle that same chip. Serial access still needs
// its independent ControlConsole declaration. Requests cannot address another machine.
type ChipPowerController interface {
	ChipControl
	PowerOff(context.Context) error
}

type ChipState struct {
	// Power is on, off, paused, or transitioning.
	Power      string `json:"power"`
	Generation string `json:"generation,omitempty"`
}

// BootMedia describes an opaque bootable block image, not a host pathname.
// The digest covers exactly SizeBytes bytes. The daemon bounds and verifies
// the upload and uses the existing one-time boot lifecycle.
type BootMedia struct {
	SizeBytes int64  `json:"size_bytes"`
	SHA256    string `json:"sha256"`
}

// ChipBootController extends declared power ownership with a one-time media
// handoff. PowerOff must complete before BootMedia. The source must be bounded
// and promptly cancellable by its caller; device-owned files satisfy this.
// Completion means guest execution began, not that installation succeeded.
type ChipBootController interface {
	ChipPowerController
	BootMedia(context.Context, BootMedia, io.Reader) error
}
