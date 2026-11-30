// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pairing"
	"github.com/NVIDIA/vmctl/internal/state"
)

type fakePairRuntime struct {
	reconciled  []domain.NetworkPair
	removed     []domain.NetworkPair
	observed    []domain.NetworkPair
	err         error
	observeErr  error
	observation domain.PairObservation
}

func (r *fakePairRuntime) Reconcile(_ context.Context, pair domain.NetworkPair) error {
	r.reconciled = append(r.reconciled, pair)
	return r.err
}

func (r *fakePairRuntime) Remove(_ context.Context, pair domain.NetworkPair) error {
	r.removed = append(r.removed, pair)
	return nil
}

func (r *fakePairRuntime) ObservePair(_ context.Context, pair domain.NetworkPair) (domain.PairObservation, error) {
	r.observed = append(r.observed, pair)
	if r.observation.Runtime == "" {
		return domain.PairObservation{Runtime: domain.PairRuntimeAbsent, ObservedAt: time.Now().UTC()}, r.observeErr
	}
	return r.observation, r.observeErr
}

func TestNetworkPairInspectReconcileAndPendingRemovalUseServiceLifecycle(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	addCLIPairNetwork(t, stateDir, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "fabric")
	store := state.MustNew(stateDir)
	now := time.Date(2026, 8, 18, 12, 0, 0, 0, time.UTC)
	pair := domain.NetworkPair{
		ID: "bb000000-0000-4000-8000-000000000002", ProtocolVersion: 2,
		LocalNetworkID: "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", Role: domain.PairOfferer,
		ExchangeState: domain.PairConfigured, ApplyState: domain.PairApplied,
		CreatedAt: now, UpdatedAt: now,
		Segments: []domain.PairSegment{{
			PairID: "bb000000-0000-4000-8000-000000000002", NetworkID: "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d",
			NetworkName: "fabric", SegmentID: "bb000000-0000-4000-8000-000000000002", VNI: 7700, Port: 4789, MTU: 1300,
		}},
	}
	if err := store.AddNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	handshake := time.Date(2026, 8, 18, 12, 5, 0, 0, time.UTC)
	runtime := &fakePairRuntime{observation: domain.PairObservation{
		Runtime: domain.PairRuntimeReady, LatestHandshake: handshake, ObservedAt: now.Add(10 * time.Minute),
	}}

	var inspectOut, inspectErr bytes.Buffer
	inspectCLI := newTestCLI(&inspectOut, &inspectErr)
	inspectCLI.Reconciler, inspectCLI.PairRuntime = nil, runtime
	if code := inspectCLI.Run(t.Context(), []string{"--state-dir", stateDir, "network", "pair", "inspect", pair.ID[:8]}); code != 0 {
		t.Fatalf("inspect code = %d, stderr = %q", code, inspectErr.String())
	}
	var status pairing.PairStatus
	if err := json.Unmarshal(inspectOut.Bytes(), &status); err != nil {
		t.Fatalf("inspect JSON = %q, error = %v", inspectOut.String(), err)
	}
	if status.Configuration.ID != pair.ID || status.Runtime.Runtime != domain.PairRuntimeReady || len(runtime.observed) != 1 {
		t.Fatalf("inspect status = %#v, observations = %#v", status, runtime.observed)
	}

	var reconcileOut, reconcileErr bytes.Buffer
	reconcileCLI := newTestCLI(&reconcileOut, &reconcileErr)
	reconcileCLI.Reconciler, reconcileCLI.PairRuntime = nil, runtime
	if code := reconcileCLI.Run(t.Context(), []string{"--state-dir", stateDir, "network", "pair", "reconcile", pair.ID}); code != 0 {
		t.Fatalf("reconcile code = %d, stderr = %q", code, reconcileErr.String())
	}
	want := "applied " + pair.ID + " fabric runtime=ready last-handshake=" + handshake.Format(time.RFC3339) + "\n"
	if reconcileOut.String() != want || len(runtime.reconciled) != 1 || len(runtime.observed) != 2 {
		t.Fatalf("reconcile output = %q, reconciles = %#v, observations = %#v", reconcileOut.String(), runtime.reconciled, runtime.observed)
	}
}

func TestNetworkPairRemovePendingOfferDoesNotTouchRuntime(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	addCLIPairNetwork(t, stateDir, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "fabric")
	store := state.MustNew(stateDir)
	pair := domain.NetworkPair{
		ID: "bb000000-0000-4000-8000-000000000002", ProtocolVersion: 2,
		LocalNetworkID: "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", Role: domain.PairOfferer,
		PrivateKeyPath: filepath.Join(stateDir, "pairs", "bb000000-0000-4000-8000-000000000002", "private.key"),
		ExchangeState:  domain.PairOfferPending, ApplyState: domain.PairNotApplied,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
		Segments: []domain.PairSegment{{
			PairID: "bb000000-0000-4000-8000-000000000002", NetworkID: "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d",
			NetworkName: "fabric", SegmentID: "bb000000-0000-4000-8000-000000000002", VNI: 7700, Port: 4789, MTU: 1300,
		}},
	}
	if err := os.MkdirAll(filepath.Dir(pair.PrivateKeyPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pair.PrivateKeyPath, []byte("private\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.AddNetworkPair(t.Context(), pair); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	runtime := &fakePairRuntime{}
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler, c.PairRuntime = nil, runtime
	if code := c.Run(t.Context(), []string{"--state-dir", stateDir, "network", "pair", "remove", "fabric"}); code != 0 {
		t.Fatalf("remove code = %d, stderr = %q", code, stderr.String())
	}
	if stdout.String() != "removed "+pair.ID+"\n" || len(runtime.removed) != 0 {
		t.Fatalf("remove output = %q, runtime removals = %#v", stdout.String(), runtime.removed)
	}
}

func TestNetworkPairUnknownReferenceIsStructured(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	if code := c.Run(t.Context(), []string{"--state-dir", stateDir, "network", "pair", "remove", "missing"}); code != 1 {
		t.Fatalf("remove code = %d, stderr = %q", code, stderr.String())
	}
	want := "vm: network pair not found\n" +
		"  requested network pair: missing\n" +
		"  hint: run 'vm network pair list' to see available network pairs\n"
	if stdout.Len() != 0 || stderr.String() != want {
		t.Fatalf("remove stdout = %q, stderr = %q, want stderr %q", stdout.String(), stderr.String(), want)
	}
}

func TestNetworkPairHintPrintsStateSpecificRepairCommands(t *testing.T) {
	const pairID = "bb000000-0000-4000-8000-000000000002"
	const networkID = "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d"
	for _, test := range []struct {
		name        string
		pair        domain.NetworkPair
		observation domain.PairObservation
		want        func(string) string
	}{
		{
			name: "pending exchange",
			pair: domain.NetworkPair{
				ID: pairID, ProtocolVersion: 2, LocalNetworkID: networkID, Role: domain.PairOfferer,
				AdvertisedEndpoint: "192.0.2.10:51820", ListenPort: 51820, WireGuardMTU: 1370,
				ExchangeState: domain.PairOfferPending, ApplyState: domain.PairNotApplied,
			},
			observation: domain.PairObservation{Runtime: domain.PairRuntimeAbsent},
			want: func(stateDir string) string {
				return "pair " + pairID + ": identity exchange is incomplete\n" +
					"  next: send or regenerate the offer, accept it on the peer, then complete with the response token\n" +
					"  offer command: `vm --state-dir \"" + stateDir + "\" network pair offer --advertise \"192.0.2.10:51820\" --listen-port 51820 --mtu 1370 \"fabric\"`\n" +
					"  complete command: `vm --state-dir \"" + stateDir + "\" network pair complete \"fabric\" TOKEN`\n"
			},
		},
		{
			name: "absent runtime",
			pair: domain.NetworkPair{
				ID: pairID, ProtocolVersion: 2, LocalNetworkID: networkID, Role: domain.PairOfferer,
				ExchangeState: domain.PairConfigured, ApplyState: domain.PairApplied,
			},
			observation: domain.PairObservation{Runtime: domain.PairRuntimeAbsent, Detail: "pair namespace is absent"},
			want: func(stateDir string) string {
				return "pair " + pairID + ": local runtime is absent\n" +
					"  detail: pair namespace is absent\n" +
					"  next: reconcile the saved pair configuration into host runtime\n" +
					"  command: `sudo vm --state-dir \"" + stateDir + "\" network pair reconcile " + pairID + "`\n"
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			stateDir := filepath.Join(t.TempDir(), "state")
			addCLIPairNetwork(t, stateDir, networkID, "fabric")
			store := state.MustNew(stateDir)
			test.pair.CreatedAt, test.pair.UpdatedAt = time.Now().UTC(), time.Now().UTC()
			test.pair.Segments = []domain.PairSegment{{
				PairID: pairID, NetworkID: networkID, NetworkName: "fabric", SegmentID: pairID, VNI: 7700, Port: 4789, MTU: 1300,
			}}
			if err := store.AddNetworkPair(t.Context(), test.pair); err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			c := newTestCLI(&stdout, &stderr)
			c.Reconciler = nil
			c.PairRuntime = &fakePairRuntime{observation: test.observation}
			if code := c.Run(t.Context(), []string{"--state-dir", stateDir, "network", "pair", "hint", pairID[:8]}); code != 0 {
				t.Fatalf("hint code = %d, stderr = %q", code, stderr.String())
			}
			if stdout.String() != test.want(stateDir) || stderr.Len() != 0 {
				t.Fatalf("hint stdout = %q, stderr = %q, want %q", stdout.String(), stderr.String(), test.want(stateDir))
			}
		})
	}
}

type staticEndpoints []pairing.EndpointCandidate

func (candidates staticEndpoints) Discover(int) ([]pairing.EndpointCandidate, error) {
	return candidates, nil
}

type staticEndpointCheck struct {
	endpoint netip.AddrPort
	err      error
}

func (check *staticEndpointCheck) Check(endpoint netip.AddrPort) error {
	check.endpoint = endpoint
	return check.err
}

func addCLIPairNetwork(t *testing.T, directory, id, name string) {
	t.Helper()
	store := state.MustNew(directory)
	if err := store.AddNetwork(t.Context(), domain.Network{ID: id, Name: name, Bridge: "vmb" + id[:8], MTU: 1300, CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestNetworkPairOfflineExchange(t *testing.T) {
	root := t.TempDir()
	offerState, acceptState := filepath.Join(root, "state-a"), filepath.Join(root, "state-b")
	addCLIPairNetwork(t, offerState, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "provisioning")
	addCLIPairNetwork(t, acceptState, "b0598aaf-7e44-4288-b552-09b6c7960ac5", "remote-provisioning")

	var offerOut, offerErr bytes.Buffer
	offerCLI := newTestCLI(&offerOut, &offerErr)
	offerCLI.Reconciler = nil
	if code := offerCLI.Run(t.Context(), []string{"--state-dir", offerState, "network", "pair", "offer", "-q", "--advertise", "10.0.0.10:51820", "provisioning"}); code != 0 {
		t.Fatalf("offer code = %d, stderr = %q", code, offerErr.String())
	}
	offerToken := strings.TrimSpace(offerOut.String())
	if !strings.HasPrefix(offerToken, pairing.OfferPrefix) || offerErr.Len() != 0 {
		t.Fatalf("quiet offer output = %q, stderr = %q", offerToken, offerErr.String())
	}

	var acceptOut, acceptErr bytes.Buffer
	acceptRuntime := &fakePairRuntime{err: errors.New("permission denied")}
	acceptCLI := newTestCLI(&acceptOut, &acceptErr)
	acceptCLI.Reconciler, acceptCLI.PairRuntime = nil, acceptRuntime
	if code := acceptCLI.Run(t.Context(), []string{"--state-dir", acceptState, "network", "pair", "accept", "-q", "--yes", "--persistent-keepalive", "25s", "remote-provisioning", offerToken}); code != 0 {
		t.Fatalf("accept code = %d, stderr = %q", code, acceptErr.String())
	}
	responseToken := strings.TrimSpace(acceptOut.String())
	if !strings.HasPrefix(responseToken, pairing.ResponsePrefix) || len(acceptRuntime.reconciled) != 1 {
		t.Fatalf("response = %q, reconciled = %#v", responseToken, acceptRuntime.reconciled)
	}
	if port := acceptRuntime.reconciled[0].ListenPort; port != 0 {
		t.Fatalf("default responder listen port = %d, want automatic", port)
	}
	if !strings.Contains(acceptErr.String(), "warning: network pair") ||
		!strings.Contains(acceptErr.String(), "sudo vm --state-dir") ||
		!strings.Contains(acceptErr.String(), "network pair reconcile") {
		t.Fatalf("accept warning = %q", acceptErr.String())
	}
	var completeOut, completeErr bytes.Buffer
	completeRuntime := &fakePairRuntime{}
	completeCLI := newTestCLI(&completeOut, &completeErr)
	completeCLI.Reconciler, completeCLI.PairRuntime = nil, completeRuntime
	if code := completeCLI.Run(t.Context(), []string{"--state-dir", offerState, "network", "pair", "complete", "--yes", "provisioning", responseToken}); code != 0 {
		t.Fatalf("complete code = %d, stderr = %q", code, completeErr.String())
	}
	if len(completeRuntime.reconciled) != 1 || completeRuntime.reconciled[0].ExchangeState != domain.PairConfigured {
		t.Fatalf("completed runtime = %#v", completeRuntime.reconciled)
	}

	var listOut, listErr bytes.Buffer
	listCLI := newTestCLI(&listOut, &listErr)
	listCLI.Reconciler = nil
	listCLI.PairRuntime = &fakePairRuntime{observation: domain.PairObservation{
		Runtime: domain.PairRuntimeReady, LatestHandshake: time.Date(2026, 8, 17, 12, 0, 0, 0, time.UTC), ObservedAt: time.Now().UTC(),
	}}
	if code := listCLI.Run(t.Context(), []string{"--state-dir", offerState, "network", "pair", "list"}); code != 0 {
		t.Fatalf("list code = %d, stderr = %q", code, listErr.String())
	}
	for _, want := range []string{"LOCAL NETWORK", "REMOTE NETWORK", "EXCHANGE", "RUNTIME", "LAST HANDSHAKE", "provisioning", "remote-provisioning", "configured", "ready", "2026-08-17T12:00:00Z"} {
		if !strings.Contains(listOut.String(), want) {
			t.Fatalf("list output missing %q: %q", want, listOut.String())
		}
	}
	if strings.Contains(listOut.String(), "paired") {
		t.Fatalf("list output conflates configuration with connectivity: %q", listOut.String())
	}
	var aliasOut, aliasErr bytes.Buffer
	aliasCLI := newTestCLI(&aliasOut, &aliasErr)
	aliasCLI.Reconciler = nil
	aliasCLI.PairRuntime = listCLI.PairRuntime
	if code := aliasCLI.Run(t.Context(), []string{"--state-dir", offerState, "network", "pair", "ls"}); code != 0 {
		t.Fatalf("ls code = %d, stderr = %q", code, aliasErr.String())
	}
	if aliasOut.String() != listOut.String() {
		t.Fatalf("ls output = %q, want %q", aliasOut.String(), listOut.String())
	}
}

func TestNetworkPairOfferRequiresExplicitEndpointWhenNonInteractive(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	addCLIPairNetwork(t, stateDir, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "provisioning")
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	c.PairEndpoints = staticEndpoints{{Endpoint: "192.168.1.20:51820", Interface: "eth0", Scope: "private", DefaultRoute: true}}
	code := c.Run(t.Context(), []string{"--state-dir", stateDir, "network", "pair", "offer", "provisioning"})
	want := "vm: advertised endpoint is required\n" +
		"  option: --advertise\n" +
		"  reason: input is non-interactive or quiet mode is enabled\n" +
		"  hint: retry with '--advertise <IP>:51820'\n"
	if code != 2 || stdout.Len() != 0 || stderr.String() != want {
		t.Fatalf("code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}

func TestNetworkPairOfferRejectsOccupiedExactEndpoint(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	addCLIPairNetwork(t, stateDir, "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", "lab")
	var stdout, stderr bytes.Buffer
	check := &staticEndpointCheck{err: syscall.EADDRINUSE}
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	c.PairEndpointCheck = check
	code := c.Run(t.Context(), []string{"--state-dir", stateDir, "network", "pair", "offer", "-q", "--listen-port", "51999", "--advertise", "192.0.2.10:51821", "lab"})
	want := "vm: advertised endpoint is already in use\n" +
		"  advertised endpoint: 192.0.2.10:51821\n" +
		"  check: exact local UDP bind\n" +
		"  hint: choose an unused local address and port for '--advertise'\n"
	if code != 1 || stdout.Len() != 0 || stderr.String() != want {
		t.Fatalf("code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
	if check.endpoint.String() != "192.0.2.10:51821" {
		t.Fatalf("checked endpoint = %s, want exact advertised endpoint", check.endpoint)
	}
	store := state.MustNew(stateDir)
	pairs, err := store.ListNetworkPairs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(pairs) != 0 {
		t.Fatalf("offer saved %d pairs after endpoint conflict", len(pairs))
	}
}

func TestNetworkPairOfferDoesNotAcceptAStackFile(t *testing.T) {
	var stdout, stderr bytes.Buffer
	c := newTestCLI(&stdout, &stderr)
	c.Reconciler = nil
	code := c.Run(t.Context(), []string{"--state-dir", filepath.Join(t.TempDir(), "state"), "network", "pair", "offer", "-f", "vm.yaml", "lab"})
	if code != 2 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "option is not supported") || !strings.Contains(stderr.String(), "received option: --f") {
		t.Fatalf("code = %d, stdout = %q, stderr = %q", code, stdout.String(), stderr.String())
	}
}
