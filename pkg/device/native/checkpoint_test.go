// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

type checkpointProbe struct {
	value                int
	freezeErr, resumeErr error
	events               int
}

func (p *checkpointProbe) Freeze(context.Context) error        { return p.freezeErr }
func (p *checkpointProbe) Serialize() (json.RawMessage, error) { return json.Marshal(p.value) }
func (p *checkpointProbe) Deserialize(b json.RawMessage) error { return json.Unmarshal(b, &p.value) }
func (p *checkpointProbe) Resume(context.Context) error        { return p.resumeErr }

func TestCheckpointGatesCallbacksAndRestoresExplicitState(t *testing.T) {
	p := &checkpointProbe{value: 42}
	m := &attachedModel{Setup: &Setup{checkpointer: p, onEvent: func() error { p.events++; return nil }}}
	if _, err := m.Serialize(); err == nil {
		t.Fatal("serialized running model")
	}
	if err := m.Freeze(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := m.HandleEvents(); err != nil {
		t.Fatal(err)
	}
	if p.events != 0 {
		t.Fatal("event mutated frozen model")
	}
	b, err := m.Serialize()
	if err != nil {
		t.Fatal(err)
	}
	p.value = 0
	if err := m.Deserialize(b); err != nil {
		t.Fatal(err)
	}
	if p.value != 42 {
		t.Fatal("state was not restored")
	}
	if err := m.Deserialize([]byte("invalid")); err == nil {
		t.Fatal("accepted invalid JSON")
	}
	if err := m.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := m.HandleEvents(); err != nil {
		t.Fatal(err)
	}
	if p.events != 1 {
		t.Fatal("event dispatch did not resume")
	}
}

func TestCheckpointFailureRemainsGated(t *testing.T) {
	sentinel := errors.New("worker did not stop")
	p := &checkpointProbe{freezeErr: sentinel}
	m := &attachedModel{Setup: &Setup{checkpointer: p}}
	if err := m.Freeze(t.Context()); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if !m.gated || m.frozen {
		t.Fatal("failed freeze became a successful checkpoint")
	}
	if _, err := m.Serialize(); err == nil {
		t.Fatal("serialized after failed freeze")
	}
	p.resumeErr = sentinel
	if err := m.Resume(t.Context()); !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	if !m.gated {
		t.Fatal("failed resume ungated model")
	}
}

func TestCheckpointRegistration(t *testing.T) {
	s := &Setup{}
	if err := s.Checkpoint(nil); err == nil {
		t.Fatal("accepted nil")
	}
	if err := s.Checkpoint(&checkpointProbe{}); err != nil {
		t.Fatal(err)
	}
	if !s.layout.Checkpoint {
		t.Fatal("capability not declared")
	}
	if err := s.Checkpoint(&checkpointProbe{}); err == nil {
		t.Fatal("accepted duplicate")
	}
	s.sealed = true
	if err := s.Checkpoint(&checkpointProbe{}); err == nil {
		t.Fatal("accepted late registration")
	}
}

func TestCheckpointRestoreDefersAttachUntilResume(t *testing.T) {
	starts := 0
	setup := func(s *Setup) error {
		if err := basicSetup(s); err != nil {
			return err
		}
		if err := s.Checkpoint(&checkpointProbe{}); err != nil {
			return err
		}
		if err := s.OnAttach(func() error { starts++; return nil }); err != nil {
			return err
		}
		return s.Attach()
	}
	metadata, err := configure("nic", metadataPeers{}, setup)
	if err != nil {
		t.Fatal(err)
	}
	descriptor := metadata.description()
	if err := metadata.Close(); err != nil {
		t.Fatal(err)
	}
	d := definition{name: "test", ports: []string{"nic"}, setup: setup}
	model, err := d.openRuntimeEventsMode("nic", metadataPeers{}, &descriptor, nil, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	m := model.(*attachedModel)
	defer func() {
		if err := m.Close(); err != nil {
			t.Error(err)
		}
	}()
	if starts != 0 || !m.frozen {
		t.Fatal("restore started device workers")
	}
	if err := m.Deserialize([]byte(`{"model":123,"ready":true,"vf_limit":0,"bars":null}`)); err != nil {
		t.Fatal(err)
	}
	if starts != 0 {
		t.Fatal("load started workers")
	}
	if err := m.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatal("resume did not attach exactly once")
	}
	if err := m.Resume(t.Context()); err != nil {
		t.Fatal(err)
	}
	if starts != 1 {
		t.Fatal("repeated resume attached again")
	}
}
