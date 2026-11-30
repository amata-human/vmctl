// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"errors"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/wireguard"
)

func TestClientModelsConfigureObserveRemoveLifecycle(t *testing.T) {
	client := New()
	request := wireguard.ConfigureRequest{PairID: "pair-id", NamespacePID: 4242, Interface: wireguard.Interface{Name: "vmpair"}}
	if err := client.Configure(t.Context(), request); err != nil {
		t.Fatal(err)
	}
	want := wireguard.Observation{
		Runtime: wireguard.RuntimeReady, ObservedEndpoint: "10.0.0.20:51820",
		LatestHandshake: time.Unix(1786982400, 0).UTC(), ReceivedBytes: 1234, TransmittedBytes: 5678,
	}
	client.SetObservation(request.PairID, want)
	observed, err := client.Observe(t.Context(), wireguard.ObserveRequest{PairID: request.PairID})
	if err != nil || observed != want {
		t.Fatalf("Observe = %#v, %v", observed, err)
	}
	if err := client.Remove(t.Context(), wireguard.RemoveRequest{PairID: request.PairID}); err != nil {
		t.Fatal(err)
	}
	if len(client.Runtimes()) != 0 {
		t.Fatalf("runtimes after removal = %#v", client.Runtimes())
	}
	if actions := client.Actions(); len(actions) != 3 || actions[0].Operation != wireguard.OperationConfigure || actions[1].Operation != wireguard.OperationObserve || actions[2].Operation != wireguard.OperationRemove {
		t.Fatalf("actions = %#v", actions)
	}
}

func TestBeforeEffectFaultLeavesRuntimeAbsent(t *testing.T) {
	client := New()
	cause := errors.New("configuration failed")
	client.AddFault(Fault{Operation: wireguard.OperationConfigure, Point: BeforeEffect, Err: cause})
	err := client.Configure(t.Context(), wireguard.ConfigureRequest{PairID: "pair-id"})
	if !errors.Is(err, cause) || len(client.Runtimes()) != 0 {
		t.Fatalf("Configure = %v, runtimes = %#v", err, client.Runtimes())
	}
}

func TestAfterEffectFaultLeavesObservableRuntime(t *testing.T) {
	client := New()
	client.AddFault(Fault{Operation: wireguard.OperationConfigure, Point: AfterEffect, Err: errors.New("acknowledgement lost")})
	err := client.Configure(t.Context(), wireguard.ConfigureRequest{PairID: "pair-id"})
	if err == nil || client.Runtimes()["pair-id"].Observation.Runtime != wireguard.RuntimeReady {
		t.Fatalf("Configure = %v, runtimes = %#v", err, client.Runtimes())
	}
}
