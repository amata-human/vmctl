// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/state"
)

func TestRequireHostPrivilegeBoundPolicy(t *testing.T) {
	for _, scenario := range []string{"restricted", "wrong-cid", "trusted", "missing-policy", "wrong-device", "wrong-port"} {
		t.Run(scenario, func(t *testing.T) {
			directory := t.TempDir()
			store := state.MustNew(directory)
			board := firmwareBoard("board", "target", "dpu")
			board.Parameters["privilege_mode"] = "zero-trust"
			cid := uint32(88)
			switch scenario {
			case "wrong-cid":
				cid = 99
			case "trusted":
				board.Parameters["privilege_mode"] = "trusted"
			case "missing-policy":
				delete(board.Parameters, "privilege_mode")
			case "wrong-device":
				board.Descriptor.Name = "connectx9"
			case "wrong-port":
				board.Ports[0].Name = "host"
			}
			if err := store.AddDevice(t.Context(), board); err != nil {
				t.Fatal(err)
			}
			target := domain.Machine{ID: "target", Name: "target", State: domain.MachineRunning, Devices: []domain.DeviceAttachment{{Name: "board", Source: "board", DeviceID: "board", Port: board.Ports[0].Name}}}
			bmc := domain.Machine{ID: "bmc", Name: "bmc", VsockCID: 88, State: domain.MachineRunning}
			for _, m := range []domain.Machine{target, bmc} {
				if err := store.Add(t.Context(), m); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.ConfigurePowerBinding(t.Context(), bmc.ID, target.ID, time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			broker := &MediaBroker{Power: &PowerBroker{Registry: fixedStateRegistry{directories: []string{directory}}, Executor: &recordingPowerExecutor{machines: map[string]domain.Machine{target.ID: target, bmc.ID: bmc}}}}
			conn := &memoryPowerConnection{input: bytes.NewReader([]byte("{\"version\":1,\"operation\":\"require-host-privilege\"}\n")), cid: cid}
			err := (&MediaService{Broker: broker, Deadline: time.Second}).handle(t.Context(), conn)
			var response mediaResponse
			if decodeErr := json.Unmarshal(conn.output.Bytes(), &response); decodeErr != nil {
				t.Fatal(decodeErr)
			}
			if scenario == "restricted" {
				if err != nil || response.Error != "" {
					t.Fatalf("restricted policy rejected: %v %s", err, response.Error)
				}
			} else if err == nil || response.Error == "" {
				t.Fatalf("invalid authority/policy accepted: %s", scenario)
			}
		})
	}
}
