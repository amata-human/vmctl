// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package passt

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/launch"
)

func TestArgumentsPreserveGuestNetworkAndExplicitPublications(t *testing.T) {
	args, err := Arguments(Config{Socket: "/runtime/egress.sock", Forwards: []Forward{
		{Protocol: "tcp", ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80},
		{Protocol: "tcp", ListenAddress: "::1", HostPort: 8080, GuestPort: 443},
	}})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--address 10.0.2.15", "--gateway 10.0.2.2", "--mtu 1500", "--tcp-ports 127.0.0.1/8080:80", "--tcp-ports ::1/8080:443", "--udp-ports none"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %q", want, joined)
		}
	}
	if strings.Contains(joined, "--tcp-ports none") {
		t.Fatal("explicit TCP publications conflict with none")
	}
}

func TestArgumentsRejectInvalidEndpoints(t *testing.T) {
	for _, f := range []Forward{
		{Protocol: "sctp", HostPort: 80, GuestPort: 80},
		{Protocol: "tcp", HostPort: 0, GuestPort: 80},
		{Protocol: "udp", HostPort: 80, GuestPort: 65536},
		{Protocol: "tcp", ListenAddress: "0.0.0.0/1-65535", HostPort: 80, GuestPort: 80},
	} {
		if _, err := Arguments(Config{Forwards: []Forward{f}}); err == nil {
			t.Errorf("accepted %+v", f)
		}
	}
}

func TestStartLaunchesDirectlyAndPreservesFailure(t *testing.T) {
	cause := errors.New("launch failed")
	var spec launch.Spec
	client := &Live{LookPath: func(name string) (string, error) {
		if name != Executable {
			t.Fatalf("looked up %q", name)
		}
		return Executable, nil
	}, Launch: func(_ context.Context, s launch.Spec) error { spec = s; return cause }}
	err := client.Start(t.Context(), Config{Directory: "/runtime", Socket: "/runtime/egress.sock"})
	if !errors.Is(err, cause) {
		t.Fatalf("lost failure: %v", err)
	}
	if spec.Executable != Executable || spec.PIDFile != "/runtime/passt.pid" || spec.IdentityPath != "/runtime/passt-process.json" {
		t.Fatalf("unexpected launch: %+v", spec)
	}
	joined := strings.Join(spec.Arguments, " ")
	for _, bad := range []string{"--foreground", "systemd-run", "systemctl"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("unexpected %s: %s", bad, joined)
		}
	}
	if !strings.Contains(joined, "--log-file /runtime/passt.log") {
		t.Fatalf("missing runtime log: %s", joined)
	}
}

func TestStopAbsentProcessNeedsNoServiceManager(t *testing.T) {
	client := NewLive()
	if err := client.Stop(t.Context(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
}

func TestStopAndInspectUnpublishedPIDAfterFailedLaunch(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "passt.pid"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	client := NewLive()
	if err := client.Stop(t.Context(), directory); err != nil {
		t.Fatal(err)
	}
	if running, err := client.Running(t.Context(), directory); err != nil || running {
		t.Fatalf("running=%v error=%v", running, err)
	}
}

func TestFailureDiagnostic(t *testing.T) {
	cause := errors.New("permission denied")
	err := failure("start passt process", "/runtime", cause)
	want := "external networking operation failed\n  operation: start passt process\n  runtime directory: /runtime\n  hint: run 'sudo vm host setup --apply', then inspect passt.log in the runtime directory"
	if err.Error() != want {
		t.Fatalf("diagnostic = %q, want %q", err.Error(), want)
	}
	if !errors.Is(err, cause) {
		t.Fatal("cause was lost")
	}
}

func TestStartAvoidsLegacySocketArgumentTruncation(t *testing.T) {
	directory := "/run/user/1001/vm/abcdefgh/vm/85033840-9f1f-4cb7-9fe0-9514abdeb21d/X8qD1_h_lcOsn2eEb54qhg"
	client := &Live{LookPath: func(name string) (string, error) {
		if name != Executable {
			t.Fatalf("looked up %q", name)
		}
		return Executable, nil
	}, Launch: func(_ context.Context, spec launch.Spec) error {
		if spec.Directory != directory {
			t.Fatalf("directory = %q", spec.Directory)
		}
		joined := strings.Join(spec.Arguments, " ")
		for _, want := range []string{"--socket egress.sock", "--log-file " + directory + "/passt.log", "--pid " + directory + "/passt.pid"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("missing %q in %q", want, joined)
			}
		}
		return nil
	}}
	if err := client.Start(t.Context(), Config{Directory: directory, Socket: directory + "/egress.sock"}); err != nil {
		t.Fatal(err)
	}
}

func TestArgumentsKeepDHCPResolverAndDNSForwardingCoupled(t *testing.T) {
	args, err := Arguments(Config{Directory: "/runtime", Socket: "/runtime/egress.sock"})
	if err != nil {
		t.Fatal(err)
	}
	// With a loopback host resolver, Ubuntu 24.04's passt advertises the
	// gateway through DHCP. Overriding only --dns-forward leaves DHCP clients
	// sending queries to an address that no longer forwards to that resolver.
	for _, arg := range args {
		if arg == "--dns-forward" || arg == "--dns" {
			t.Fatalf("DHCP and DNS forwarding must use passt's paired defaults: %v", args)
		}
	}
}

func TestStartRequiresManagedPasstEvenWhenDistroPasstExists(t *testing.T) {
	client := &Live{LookPath: func(name string) (string, error) {
		if name == "passt" {
			return "/usr/bin/passt", nil
		}
		return "", exec.ErrNotFound
	}, Launch: func(context.Context, launch.Spec) error { t.Fatal("launched distro passt"); return nil }}
	err := client.Start(t.Context(), Config{Directory: "/runtime", Socket: "/runtime/egress.sock"})
	if !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("missing managed executable error: %v", err)
	}
	want := "external networking operation failed\n  operation: locate passt\n  runtime directory: /runtime\n  expected executable: /usr/local/lib/vm/passt/2026_01_20.386b5f5/passt\n  hint: run 'sudo vm host setup --apply', then inspect passt.log in the runtime directory"
	if err.Error() != want {
		t.Fatalf("diagnostic = %q, want %q", err.Error(), want)
	}
}
