// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ip

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
	"github.com/NVIDIA/vmctl/internal/subprocess"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type recordingCommandRunner struct {
	specs       []subprocess.Spec
	failAt      int
	err         error
	faults      map[int]error
	outputs     [][]byte
	outputIndex int
}

type validatingCommandRunner struct{}

type exitingCommandRunner struct{ code string }

func TestObserveNamespaceRecordsStrongProcessIdentity(t *testing.T) {
	client := &Live{
		processAliveByID: func(int) (bool, error) { return true, nil },
		inspectProcess: func(pid int) (runtimeprocess.Identity, error) {
			return runtimeprocess.Identity{PID: pid, StartTime: 77, HostBootID: "host-boot", State: 'S'}, nil
		},
	}
	observation, err := client.ObserveNamespace(4242, "")
	if err != nil {
		t.Fatal(err)
	}
	if !observation.Alive || !observation.Owned || observation.ProcessStartTime != 77 || observation.HostBootID != "host-boot" {
		t.Fatalf("namespace observation = %#v", observation)
	}
}

func TestObserveNamespaceTreatsZombieAsStopped(t *testing.T) {
	client := &Live{
		processAliveByID: func(int) (bool, error) { return true, nil },
		inspectProcess: func(pid int) (runtimeprocess.Identity, error) {
			return runtimeprocess.Identity{PID: pid, StartTime: 77, HostBootID: "host-boot", State: 'Z'}, nil
		},
	}
	observation, err := client.ObserveNamespace(4242, "")
	if err != nil {
		t.Fatal(err)
	}
	if observation.Alive || observation.Owned {
		t.Fatalf("zombie namespace observation = %#v, want stopped", observation)
	}
}

func TestNamespaceCommandOwnershipRequiresExactOwnerArgument(t *testing.T) {
	command := []byte("/usr/local/bin/vm\x00_network-anchor\x00network-id-longer\x00")
	if namespaceCommandOwned(command, "network-id") {
		t.Fatal("owner prefix matched a different network anchor")
	}
	if !namespaceCommandOwned(command, "network-id-longer") {
		t.Fatal("exact network anchor owner did not match")
	}
}

func TestNamespaceCommandOwnershipRejectsUnshareLauncher(t *testing.T) {
	command := []byte("unshare\x00--user\x00--map-root-user\x00--net\x00--\x00vm\x00_network-anchor\x00network-id\x00")
	if namespaceCommandOwned(command, "network-id") {
		t.Fatal("unshare launcher was accepted before exec of the network anchor")
	}
}

func TestStopNamespaceWaitsForExactProcessExit(t *testing.T) {
	command := exec.Command("sleep", "60")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	waited := false
	defer func() {
		if waited {
			return
		}
		killErr := command.Process.Kill()
		waitErr := command.Wait()
		var exitErr *exec.ExitError
		if errors.As(waitErr, &exitErr) {
			waitErr = nil
		}
		if err := errors.Join(killErr, waitErr); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("cleanup process: %v", err)
		}
	}()
	client := NewLive()
	if err := client.StopNamespace(t.Context(), command.Process.Pid); err != nil {
		t.Fatal(err)
	}
	waitErr := command.Wait()
	var exitErr *exec.ExitError
	if !errors.As(waitErr, &exitErr) {
		t.Fatalf("Wait() error = %v, want signal exit", waitErr)
	}
	waited = true
}

func TestNamespaceExitWaitUsesConfiguredTimeout(t *testing.T) {
	config := vmdconfig.Default()
	config.NetworkNamespaceStopTimeout = 20 * time.Millisecond
	expected := runtimeprocess.Identity{PID: 4242, StartTime: 47, HostBootID: "boot-id", State: 'S'}
	client := NewLive(config)
	client.inspectProcess = func(int) (runtimeprocess.Identity, error) { return expected, nil }
	err := client.waitForNamespaceExit(t.Context(), expected)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waitForNamespaceExit() error = %v, want deadline cause", err)
	}
	want := "network namespace process termination timed out\n" +
		"  process PID: 4242\n" +
		"  configured timeout: 20ms\n" +
		"  system error: context deadline exceeded"
	if err == nil || err.Error() != want {
		t.Fatalf("waitForNamespaceExit() error = %q, want %q", err, want)
	}
}

func TestParseInvokingUserCredentialReturnsMalformedIdentity(t *testing.T) {
	for _, identity := range [][2]string{{"not-a-uid", "1000"}, {"4294967296", "1000"}, {"1000", "4294967296"}} {
		credential, ok, err := parseInvokingUserCredential(0, identity[0], identity[1])
		if credential != nil || ok || err == nil {
			t.Fatalf("parseInvokingUserCredential(%q, %q) = %#v, %t, %v; want malformed identity error", identity[0], identity[1], credential, ok, err)
		}
	}
}

func (r exitingCommandRunner) Run(ctx context.Context, spec subprocess.Spec) error {
	spec.Executable = "sh"
	spec.Arguments = []string{"-c", "exit " + r.code}
	return subprocess.Run(ctx, spec)
}

func (r exitingCommandRunner) Output(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
	spec.Executable = "sh"
	spec.Arguments = []string{"-c", "exit " + r.code}
	return subprocess.Output(ctx, spec)
}

func (validatingCommandRunner) Run(ctx context.Context, spec subprocess.Spec) error {
	spec.Executable = "sh"
	spec.Arguments = []string{"-c", "exit 0"}
	spec.ExtraFiles = nil
	return subprocess.Run(ctx, spec)
}

func (validatingCommandRunner) Output(ctx context.Context, spec subprocess.Spec) ([]byte, error) {
	spec.Executable = "sh"
	spec.Arguments = []string{"-c", "exit 0"}
	spec.ExtraFiles = nil
	return subprocess.Output(ctx, spec)
}

func (r *recordingCommandRunner) Run(_ context.Context, spec subprocess.Spec) error {
	r.specs = append(r.specs, spec)
	if err := r.faults[len(r.specs)]; err != nil {
		return err
	}
	if len(r.specs) == r.failAt {
		return r.err
	}
	return nil
}

func (r *recordingCommandRunner) Output(_ context.Context, spec subprocess.Spec) ([]byte, error) {
	r.specs = append(r.specs, spec)
	if err := r.faults[len(r.specs)]; err != nil {
		return nil, err
	}
	if len(r.specs) == r.failAt {
		return nil, r.err
	}
	if r.outputIndex >= len(r.outputs) {
		return nil, nil
	}
	output := r.outputs[r.outputIndex]
	r.outputIndex++
	return output, nil
}

func TestHostNetworkLinkObservationAndMutationCommands(t *testing.T) {
	links := []byte(`[
{"ifname":"admin0","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"veth"},"addr_info":[{"family":"inet6","local":"fe80::1","scope":"link"}]},
{"ifname":"vmxexport","ifalias":"vm-export:export-id","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"veth"}}
]`)
	routes := []byte(`[{"dst":"fe80::/64","dev":"admin0"}]`)
	runner := &recordingCommandRunner{outputs: [][]byte{links, nil, routes}}
	client := &Live{runner: runner}
	link := HostNetworkLink{Bridge: "vmllink", Alias: "vm-network-link:link-id", ExternalInterface: "admin0", ExportInterface: "vmxexport", ExportAlias: "vm-export:export-id", MTU: 1500}
	if err := client.EnsureHostNetworkLink(t.Context(), link); err != nil {
		t.Fatal(err)
	}
	joined := make([]string, 0, len(runner.specs))
	for _, spec := range runner.specs {
		joined = append(joined, spec.Executable+" "+strings.Join(spec.Arguments, " "))
	}
	all := strings.Join(joined, "\n")
	for _, want := range []string{
		"ip link add name vmllink type bridge",
		"ip link set dev vmllink alias vm-network-link:link-id",
		"ip link set dev vmllink mtu 1500 up",
		"ip link set dev vmxexport master vmllink",
		"ip link set dev admin0 master vmllink",
	} {
		if !strings.Contains(all, want) {
			t.Fatalf("link commands missing %q:\n%s", want, all)
		}
	}
}

func TestHostNetworkLinkRejectsNumberedExternalInterfaceBeforeMutation(t *testing.T) {
	links := []byte(`[
{"ifname":"admin0","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"veth"},"addr_info":[{"family":"inet","local":"192.0.2.10","scope":"global"}]},
{"ifname":"vmxexport","ifalias":"vm-export:export-id","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"veth"}}
]`)
	runner := &recordingCommandRunner{outputs: [][]byte{links, nil, nil}}
	client := &Live{runner: runner}
	err := client.EnsureHostNetworkLink(t.Context(), HostNetworkLink{Bridge: "vmllink", Alias: "vm-network-link:link-id", ExternalInterface: "admin0", ExportInterface: "vmxexport", ExportAlias: "vm-export:export-id", MTU: 1500})
	var conflict *HostNetworkLinkConflictError
	if !errors.As(err, &conflict) || conflict.Detail != "external interface has an address or route" {
		t.Fatalf("EnsureHostNetworkLink() error = %v", err)
	}
	if len(runner.specs) != 3 {
		t.Fatalf("commands = %#v, want observation only", runner.specs)
	}
}

func TestHostNetworkLinkRollsBackBridgeWhenOwnershipAliasFails(t *testing.T) {
	links := []byte(`[
{"ifname":"admin0","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"veth"}},
{"ifname":"vmxexport","ifalias":"vm-export:export-id","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"veth"}}
]`)
	aliasErr := errors.New("cannot set bridge alias")
	runner := &recordingCommandRunner{outputs: [][]byte{links, nil, nil}, failAt: 5, err: aliasErr}
	client := &Live{runner: runner}
	err := client.EnsureHostNetworkLink(t.Context(), HostNetworkLink{Bridge: "vmllink", Alias: "vm-network-link:link-id", ExternalInterface: "admin0", ExportInterface: "vmxexport", ExportAlias: "vm-export:export-id", MTU: 1500})
	if !errors.Is(err, aliasErr) {
		t.Fatalf("EnsureHostNetworkLink() error = %v", err)
	}
	last := runner.specs[len(runner.specs)-1]
	if last.Operation != "rollback host network link bridge" || strings.Join(last.Arguments, " ") != "link delete vmllink" {
		t.Fatalf("rollback command = %#v", last)
	}
}

func TestHostNetworkLinkRemovalPreservesExternalInterface(t *testing.T) {
	links := []byte(`[
{"ifname":"admin0","master":"vmllink","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"veth"}},
{"ifname":"vmxexport","ifalias":"vm-export:export-id","master":"vmllink","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"veth"}},
{"ifname":"vmllink","ifalias":"vm-network-link:link-id","flags":["UP"],"mtu":1500,"link_type":"ether","linkinfo":{"info_kind":"bridge"}}
]`)
	runner := &recordingCommandRunner{outputs: [][]byte{links, nil, nil}}
	client := &Live{runner: runner}
	link := HostNetworkLink{Bridge: "vmllink", Alias: "vm-network-link:link-id", ExternalInterface: "admin0", ExportInterface: "vmxexport", ExportAlias: "vm-export:export-id", MTU: 1500}
	if err := client.RemoveHostNetworkLink(t.Context(), link); err != nil {
		t.Fatal(err)
	}
	all := ""
	for _, spec := range runner.specs {
		all += spec.Executable + " " + strings.Join(spec.Arguments, " ") + "\n"
	}
	for _, want := range []string{"ip link set dev admin0 nomaster", "ip link set dev vmxexport nomaster", "ip link delete vmllink"} {
		if !strings.Contains(all, want) {
			t.Fatalf("removal commands missing %q:\n%s", want, all)
		}
	}
	if strings.Contains(all, "link delete admin0") {
		t.Fatalf("external interface was deleted:\n%s", all)
	}
}

func TestLiveOwnsBridgeAndTapCommandConstruction(t *testing.T) {
	runner := &recordingCommandRunner{}
	client := &Live{runner: runner}
	if err := client.EnsureBridge(t.Context(), 4242, Bridge{Name: "vmbtest", MTU: 1500}); err != nil {
		t.Fatal(err)
	}
	if err := client.EnsureTap(t.Context(), 4242, Tap{Name: "vmttest", Bridge: "vmbtest", MTU: 1500}); err != nil {
		t.Fatal(err)
	}
	if len(runner.specs) != 2 {
		t.Fatalf("commands = %#v", runner.specs)
	}
	for _, spec := range runner.specs {
		joined := spec.Executable + " " + strings.Join(spec.Arguments, " ")
		if spec.Executable != "nsenter" || !strings.Contains(joined, "--target 4242") || !strings.Contains(joined, "--net -- sh") {
			t.Fatalf("namespace command = %q", joined)
		}
	}
	bridge := strings.Join(runner.specs[0].Arguments, " ")
	tap := strings.Join(runner.specs[1].Arguments, " ")
	for _, want := range []string{"ip link add", "vmbtest", "1500"} {
		if !strings.Contains(bridge, want) {
			t.Fatalf("bridge command missing %q: %q", want, bridge)
		}
	}
	for _, want := range []string{"ip tuntap add", "vmttest", "vmbtest", "1500"} {
		if !strings.Contains(tap, want) {
			t.Fatalf("TAP command missing %q: %q", want, tap)
		}
	}
}

func TestDeleteTapOperationPassesManagedSubprocessValidation(t *testing.T) {
	client := &Live{runner: validatingCommandRunner{}}
	if err := client.DeleteTap(t.Context(), 4242, "vmttest"); err != nil {
		t.Fatalf("DeleteTap() error = %v, want a valid managed subprocess operation", err)
	}
}

func TestNamespaceLinkStateUsesWrappedExitStatus(t *testing.T) {
	tests := []struct {
		code    string
		present bool
		owned   bool
	}{
		{code: "3"},
		{code: "4", present: true},
	}
	for _, test := range tests {
		t.Run("exit "+test.code, func(t *testing.T) {
			client := &Live{runner: exitingCommandRunner{code: test.code}}
			present, owned, err := client.namespaceLinkState(t.Context(), 4242, "vme-test", "vm:test")
			if err != nil || present != test.present || owned != test.owned {
				t.Fatalf("namespaceLinkState() = %t, %t, %v", present, owned, err)
			}
		})
	}
}

func TestObserveTapDistinguishesPresentAndAbsentInterface(t *testing.T) {
	for _, test := range []struct {
		name    string
		code    string
		present bool
	}{{name: "present", code: "0", present: true}, {name: "absent", code: "3"}} {
		t.Run(test.name, func(t *testing.T) {
			client := &Live{runner: exitingCommandRunner{code: test.code}}
			observation, err := client.ObserveTap(t.Context(), os.Getpid(), "", "vmttest")
			if err != nil || !observation.NamespaceAlive || !observation.NamespaceOwned || observation.Present != test.present {
				t.Fatalf("ObserveTap() = %#v, %v", observation, err)
			}
		})
	}
}

func TestMissingHostLinkClassificationDoesNotHideOtherNetworkErrors(t *testing.T) {
	missing := &net.OpError{Op: "route", Net: "ip+net", Err: errors.New("no such network interface")}
	if !missingHostLinkError(missing) {
		t.Fatal("missing interface error was not recognized")
	}
	permission := &net.OpError{Op: "route", Net: "ip+net", Err: os.ErrPermission}
	if missingHostLinkError(permission) {
		t.Fatal("permission failure was mistaken for an absent interface")
	}
}

func TestNamespaceStartCancellationRetainsTerminationFailure(t *testing.T) {
	terminationErr := errors.New("cannot terminate namespace holder")
	err := namespaceStartCleanupError(context.Canceled, terminationErr)
	if !errors.Is(err, context.Canceled) || !errors.Is(err, terminationErr) {
		t.Fatalf("cancellation error = %v, want context and termination failures", err)
	}

	err = namespaceStartCleanupError(context.Canceled, syscall.ESRCH)
	if !errors.Is(err, context.Canceled) || errors.Is(err, syscall.ESRCH) {
		t.Fatalf("already-exited cancellation error = %v, want only context failure", err)
	}
}

func TestNamespaceEntryCleanupReturnsUnexpectedPriorExit(t *testing.T) {
	waitErr := errors.New("namespace entry exited with status 23")
	if err := namespaceEntryWaitError(os.ErrProcessDone, waitErr); !errors.Is(err, waitErr) {
		t.Fatalf("namespaceEntryWaitError() = %v, want prior exit failure", err)
	}
	if err := namespaceEntryWaitError(nil, errors.New("signal: terminated")); err != nil {
		t.Fatalf("expected SIGTERM cleanup returned %v", err)
	}
	signalErr := errors.New("cannot signal namespace entry")
	if err := namespaceEntryWaitError(signalErr, waitErr); !errors.Is(err, signalErr) || !errors.Is(err, waitErr) {
		t.Fatalf("namespaceEntryWaitError() = %v, want signal and wait failures", err)
	}
}

func TestNamespaceEntryJoinsOwningUserNamespaceForNonRootCaller(t *testing.T) {
	nonRoot := strings.Join(namespaceEntryArguments(4242, 1000), " ")
	if want := "--target 4242 --user --preserve-credentials --net -- sleep infinity"; nonRoot != want {
		t.Fatalf("non-root namespace entry arguments = %q, want %q", nonRoot, want)
	}

	root := strings.Join(namespaceEntryArguments(4242, 0), " ")
	if want := "--net=/proc/4242/ns/net -- sleep infinity"; root != want {
		t.Fatalf("root namespace entry arguments = %q, want %q", root, want)
	}
}

func TestLivePublishesExportThroughSemanticRequest(t *testing.T) {
	runner := &recordingCommandRunner{}
	client := &Live{
		runner: runner,
		enter: func(_ context.Context, pid int) (int, func() error, error) {
			if pid != 4242 {
				t.Fatalf("namespace PID = %d", pid)
			}
			return 5252, func() error { return nil }, nil
		},
	}
	export := Export{
		HostInterface: "vmxhost", NetworkInterface: "vmxpeer", HostMAC: "02:00:00:00:00:01",
		Bridge: "vmbtest", Alias: "vm-export:test", MTU: 9000,
	}
	if err := client.PublishExport(t.Context(), 4242, export); err != nil {
		t.Fatal(err)
	}
	if len(runner.specs) != 6 {
		t.Fatalf("publish commands = %#v", runner.specs)
	}
	joined := make([]string, 0, len(runner.specs))
	for _, spec := range runner.specs {
		joined = append(joined, spec.Executable+" "+strings.Join(spec.Arguments, " "))
	}
	all := strings.Join(joined, "\n")
	for _, want := range []string{
		"ip link add name vmxhost address 02:00:00:00:00:01 mtu 9000 type veth peer name vmxpeer",
		"ip link set dev vmxhost alias vm-export:test",
		"ip link set dev vmxpeer netns 5252",
		"ip link set dev vmxpeer alias vm-export:test",
		"ip link set dev vmxpeer mtu 9000 master vmbtest up",
		"ip link set dev vmxhost up",
	} {
		if !strings.Contains(all, want) {
			t.Fatalf("publish commands missing %q:\n%s", want, all)
		}
	}
}

func TestLivePublishExportSurfacesEveryMockedIPRouteFailure(t *testing.T) {
	operations := []string{
		"create network export",
		"identify host network export",
		"move network export peer",
		"identify network export peer",
		"attach network export peer",
		"enable host network export",
	}
	for index, operation := range operations {
		t.Run(operation, func(t *testing.T) {
			failure := &subprocess.Failure{
				Err:    syscall.EPERM,
				Output: "RTNETLINK answers: Operation not permitted\n",
			}
			runner := &recordingCommandRunner{failAt: index + 1, err: failure}
			client := &Live{
				runner: runner,
				enter: func(context.Context, int) (int, func() error, error) {
					return 5252, func() error { return nil }, nil
				},
			}
			err := client.PublishExport(t.Context(), 4242, Export{
				HostInterface: "vmxhost", NetworkInterface: "vmxpeer",
				HostMAC: "02:00:00:00:00:01", Bridge: "vmbtest",
				Alias: "vm-export:test", MTU: 1500,
			})
			var surfaced *subprocess.Failure
			if !errors.As(err, &surfaced) || surfaced != failure || !errors.Is(err, syscall.EPERM) {
				t.Fatalf("PublishExport() error = %T %v, want mocked subprocess failure", err, err)
			}
			if got := runner.specs[index].Operation; got != operation {
				t.Fatalf("failed command operation = %q, want %q", got, operation)
			}
			if index == 0 {
				if len(runner.specs) != 1 {
					t.Fatalf("commands after failed create = %#v, want no rollback of an uncreated link", runner.specs)
				}
				return
			}
			last := runner.specs[len(runner.specs)-1]
			if last.Operation != "rollback network export" || strings.Join(last.Arguments, " ") != "link delete vmxhost" {
				t.Fatalf("rollback command = %#v", last)
			}
		})
	}
}

func TestLivePublishRollsBackHostLinkAfterFailure(t *testing.T) {
	cause := errors.New("move failed")
	runner := &recordingCommandRunner{failAt: 3, err: cause}
	client := &Live{runner: runner, enter: func(context.Context, int) (int, func() error, error) { return 5252, func() error { return nil }, nil }}
	err := client.PublishExport(t.Context(), 4242, Export{HostInterface: "vmxhost", NetworkInterface: "vmxpeer", MTU: 1500})
	if !errors.Is(err, cause) {
		t.Fatalf("PublishExport error = %v", err)
	}
	last := runner.specs[len(runner.specs)-1]
	if last.Operation != "rollback network export" || strings.Join(last.Arguments, " ") != "link delete vmxhost" {
		t.Fatalf("rollback command = %#v", last)
	}
}

func TestLivePublishRetainsPrimaryAndRollbackFailures(t *testing.T) {
	primary := errors.New("move failed")
	rollback := errors.New("delete failed")
	runner := &recordingCommandRunner{faults: map[int]error{3: primary, 4: rollback}}
	client := &Live{runner: runner, enter: func(context.Context, int) (int, func() error, error) { return 5252, func() error { return nil }, nil }}
	err := client.PublishExport(t.Context(), 4242, Export{HostInterface: "vmxhost", NetworkInterface: "vmxpeer", MTU: 1500})
	if !errors.Is(err, primary) || !errors.Is(err, rollback) {
		t.Fatalf("PublishExport error = %v, want primary and rollback failures", err)
	}
}

func TestLivePublishRollsBackWhenNamespaceEntryCleanupFails(t *testing.T) {
	cleanupErr := errors.New("cannot terminate namespace entry")
	runner := &recordingCommandRunner{}
	client := &Live{
		runner: runner,
		enter: func(context.Context, int) (int, func() error, error) {
			return 5252, func() error { return cleanupErr }, nil
		},
	}
	err := client.PublishExport(t.Context(), 4242, Export{HostInterface: "vmxhost", NetworkInterface: "vmxpeer", MTU: 1500})
	if !errors.Is(err, cleanupErr) {
		t.Fatalf("PublishExport() error = %v, want cleanup failure", err)
	}
	if got, want := err.Error(), "stop temporary namespace entry process: cannot terminate namespace entry"; got != want {
		t.Fatalf("PublishExport() error = %q, want %q", got, want)
	}
	last := runner.specs[len(runner.specs)-1]
	if last.Operation != "rollback network export" || strings.Join(last.Arguments, " ") != "link delete vmxhost" {
		t.Fatalf("rollback command = %#v", last)
	}
}

func TestManagedIPCommandFailureWritesConfiguredDebugLog(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "debug")
	t.Setenv(subprocess.DebugDirectoryEnvironment, directory)
	err := (liveRunner{}).Run(t.Context(), subprocess.Spec{
		Operation: "network command test", Executable: filepath.Join(t.TempDir(), "missing-ip-tool"), Arguments: []string{"arg"},
	})
	var failure *subprocess.Failure
	if !errors.As(err, &failure) || failure.LogPath == "" {
		t.Fatalf("network command error = %v, failure = %#v", err, failure)
	}
	data, readErr := os.ReadFile(failure.LogPath)
	if readErr != nil || !strings.Contains(string(data), "operation: network command test") {
		t.Fatalf("debug log = %q, %v", data, readErr)
	}
}
