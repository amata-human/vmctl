// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package devicecore

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/pkg/device"
)

type testModel struct{}

func (*testModel) Read(uint32, uint64, uint32) uint64   { return 0 }
func (*testModel) Write(uint32, uint64, uint64, uint32) {}
func (*testModel) Reset()                               {}
func (*testModel) IRQ() bool                            { return false }

func TestRuntimeSuppliesLogicalMembershipAndPreservesFactoryErrors(t *testing.T) {
	path := filepath.Join(t.TempDir(), "launch.json")
	if err := os.WriteFile(path, []byte(`{"port":"standalone","peers":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	instance, err := Open(path, func(port string, peers device.Peers, vmd device.VMD) (device.Model, error) {
		if port != "standalone" || len(peers.List()) != 0 {
			t.Fatalf("port=%s peers=%v", port, peers.List())
		}
		if peers.TrySend("unconfigured", []byte{1}) != device.SendUnauthorized {
			t.Fatal("unknown peer accepted")
		}
		return &testModel{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := instance.Close(); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("model rejected attachment")
	_, err = Open(path, func(string, device.Peers, device.VMD) (device.Model, error) { return nil, cause })
	if !errors.Is(err, cause) {
		t.Fatalf("lost factory cause: %v", err)
	}
	_, err = Open(path, func(string, device.Peers, device.VMD) (device.Model, error) { return nil, nil })
	if err == nil || !strings.Contains(err.Error(), "device factory returned no model") {
		t.Fatalf("nil model: %v", err)
	}
}

func TestRuntimeRejectsPublicAndMalformedConfiguration(t *testing.T) {
	for _, tt := range []struct {
		name, data, want string
		mode             os.FileMode
	}{
		{"public", `{"port":"test","peers":[]}`, "owner-only regular file", 0644},
		{"unknown", `{"port":"test","peers":[],"address":"device-controlled"}`, `unknown field "address"`, 0600},
		{"trailing", `{"port":"test","peers":[]} {}`, "trailing device launch configuration", 0600},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "launch.json")
			if err := os.WriteFile(path, []byte(tt.data), tt.mode); err != nil {
				t.Fatal(err)
			}
			_, err := Open(path, func(string, device.Peers, device.VMD) (device.Model, error) {
				t.Fatal("invalid configuration reached model")
				return nil, nil
			})
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error=%v; want %s", err, tt.want)
			}
		})
	}
}
