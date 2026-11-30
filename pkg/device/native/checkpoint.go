// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

// MaxCheckpointBytes bounds the author-defined model state of one attachment.
const MaxCheckpointBytes = 64 << 20

// Checkpoint declares author-defined in-memory state capture. It does not
// automatically serialize the model. Registration is optional; undeclared
// devices cannot participate in a stack checkpoint.
func (s *Setup) Checkpoint(model device.Checkpointer) error {
	if err := s.mutable(); err != nil {
		return err
	}
	if model == nil || s.checkpointer != nil {
		return setupError("device setup requires one nonnil checkpoint handler")
	}
	s.checkpointer = model
	s.layout.Checkpoint = true
	return nil
}

func checkpointError(operation string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device checkpoint " + operation + " failed", Cause: cause}
}

func (m *attachedModel) Freeze(ctx context.Context) error {
	if m.closed || m.checkpointer == nil {
		return checkpointError("freeze", fmt.Errorf("device has no checkpoint handler or is closed"))
	}
	if m.frozen {
		return nil
	}
	m.gated = true
	if err := m.checkpointer.Freeze(ctx); err != nil {
		return checkpointError("freeze", err)
	}
	m.frozen = true
	return nil
}

func (m *attachedModel) Serialize() (json.RawMessage, error) {
	if !m.frozen || m.closed {
		return nil, checkpointError("serialize", fmt.Errorf("device must be frozen"))
	}
	data, err := m.checkpointer.Serialize()
	if err != nil {
		return nil, checkpointError("serialize", err)
	}
	if len(data) > MaxCheckpointBytes || !json.Valid(data) {
		return nil, checkpointError("serialize", fmt.Errorf("expected valid JSON of at most %d bytes", MaxCheckpointBytes))
	}
	state := checkpointState{Model: data, Ready: m.readyLatched, VFLimit: m.vfLimit}
	for _, aperture := range m.barMemory {
		aperture.mu.Lock()
		state.BARs = append(state.BARs, bytes.Clone(aperture.data))
		aperture.mu.Unlock()
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		return nil, checkpointError("serialize", err)
	}
	if len(encoded) > MaxCheckpointBytes {
		return nil, checkpointError("serialize", fmt.Errorf("checkpoint exceeds %d bytes", MaxCheckpointBytes))
	}
	return encoded, nil
}

func (m *attachedModel) Deserialize(data json.RawMessage) error {
	if !m.frozen || m.closed {
		return checkpointError("deserialize", fmt.Errorf("device must be frozen"))
	}
	if len(data) > MaxCheckpointBytes || !json.Valid(data) {
		return checkpointError("deserialize", fmt.Errorf("expected valid JSON of at most %d bytes", MaxCheckpointBytes))
	}
	var state checkpointState
	if err := json.Unmarshal(data, &state); err != nil {
		return checkpointError("deserialize", err)
	}
	if !json.Valid(state.Model) || len(state.BARs) != len(m.barMemory) {
		return checkpointError("deserialize", fmt.Errorf("checkpoint model or BAR layout is invalid"))
	}
	for i, aperture := range m.barMemory {
		if len(state.BARs[i]) != len(aperture.data) {
			return checkpointError("deserialize", fmt.Errorf("BAR aperture %d size differs", i))
		}
	}
	if err := m.checkpointer.Deserialize(state.Model); err != nil {
		return checkpointError("deserialize", err)
	}
	m.readyLatched, m.vfLimit = state.Ready, state.VFLimit
	for i, aperture := range m.barMemory {
		aperture.mu.Lock()
		copy(aperture.data, state.BARs[i])
		copy(aperture.mapped, state.BARs[i])
		aperture.mu.Unlock()
	}
	return nil
}

type checkpointState struct {
	Model   json.RawMessage `json:"model"`
	Ready   bool            `json:"ready"`
	VFLimit uint16          `json:"vf_limit"`
	BARs    [][]byte        `json:"bars"`
}

func (m *attachedModel) Resume(ctx context.Context) error {
	if m.closed || m.checkpointer == nil {
		return checkpointError("resume", fmt.Errorf("device has no checkpoint handler or is closed"))
	}
	if !m.gated {
		return nil
	}
	if m.attachPending && m.onAttach != nil {
		if err := m.onAttach(); err != nil {
			return checkpointError("attach", err)
		}
		m.attachPending = false
	}
	if err := m.checkpointer.Resume(ctx); err != nil {
		return checkpointError("resume", err)
	}
	m.frozen, m.gated = false, false
	if m.notifier != nil {
		m.notifier.Notify()
	}
	return nil
}
