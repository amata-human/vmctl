// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"strings"
	"testing"
	"time"
)

func TestParseCommandMapsSupportedVirshPowerCommands(t *testing.T) {
	tests := []struct {
		name            string
		verb            string
		operation       string
		action          string
		renderState     bool
		renderOperation bool
	}{
		{name: "state", verb: "domstate", operation: "state", renderState: true},
		{name: "bound TPM clear", verb: "tpm-clear-on-reset", operation: "stage_tpm_clear"},
		{name: "start", verb: "start", operation: "apply", action: "On"},
		{name: "graceful shutdown", verb: "shutdown", operation: "apply", action: "GracefulShutdown"},
		{name: "force off", verb: "destroy", operation: "apply", action: "ForceOff"},
		{name: "graceful restart", verb: "reboot", operation: "apply", action: "GracefulRestart"},
		{name: "force restart", verb: "reset", operation: "apply", action: "ForceRestart"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseCommand([]string{"--connect", "vm:///system", test.verb, PowerTargetDomain})
			if err != nil {
				t.Fatal(err)
			}
			if got.request.Operation != test.operation || got.request.Action != test.action || got.renderState != test.renderState || got.renderOperation != test.renderOperation {
				t.Fatalf("command = %#v", got)
			}
			if test.renderOperation && got.request.Version != 2 {
				t.Fatalf("protocol version = %d, want 2", got.request.Version)
			}
		})
	}
}

func TestParsePowerQuerySelectsCurrentOrExactOperation(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		arguments   []string
		operationID string
	}{
		{name: "current", arguments: []string{"power-query", PowerTargetDomain}},
		{name: "exact", arguments: []string{"power-query", PowerTargetDomain, "operation-id"}, operationID: "operation-id"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			got, err := parseCommand(testCase.arguments)
			if err != nil {
				t.Fatal(err)
			}
			if got.request.Version != 2 || got.request.Operation != "query" || got.request.OperationID != testCase.operationID || !got.renderOperation {
				t.Fatalf("command = %#v", got)
			}
		})
	}
}

func TestParseCommandRejectsUnboundedVirshCommandsAndTargets(t *testing.T) {
	tests := []struct {
		name      string
		arguments []string
	}{
		{name: "different URI", arguments: []string{"--connect", "qemu:///system", "reset", PowerTargetDomain}},
		{name: "different target", arguments: []string{"reset", "chosen-by-guest"}},
		{name: "arbitrary command", arguments: []string{"list", PowerTargetDomain}},
		{name: "different boot target", arguments: []string{"dumpxml", "--inactive", "chosen-by-guest"}},
		{name: "unknown virtual media target", arguments: []string{"detach-disk", PowerTargetDomain, "sdz", "--persistent"}},
		{name: "firmware update callback", arguments: []string{"firmware-update", PowerTargetDomain, "DPU_OS", "HTTP", "http://example.test/image"}},
		{name: "pause", arguments: []string{"suspend", PowerTargetDomain}},
		{name: "extra argument", arguments: []string{"reset", PowerTargetDomain, "extra"}},
		{name: "network boot for a different target", arguments: []string{"boot-once-network", "chosen-by-guest"}},
		{name: "network boot with an extra argument", arguments: []string{"boot-once-network", PowerTargetDomain, "extra"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := parseCommand(test.arguments); err == nil {
				t.Fatal("invalid virsh command was accepted")
			}
		})
	}
}

func TestClientTranslatesBMCMockBootOrderCommands(t *testing.T) {
	definition := t.TempDir() + "/domain.xml"
	if err := os.WriteFile(definition, []byte("<domain><os><boot dev=\"network\"/><boot dev=\"hd\"/></os></domain>"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, testCase := range []struct {
		name       string
		arguments  []string
		response   powerResponse
		operation  string
		bootDevice string
		wantOutput string
	}{
		{
			name: "read disk order", arguments: []string{"dumpxml", "--inactive", PowerTargetDomain},
			response: powerResponse{BootDevice: "disk"}, operation: "boot_device", wantOutput: "<boot dev=\"hd\"/>",
		},
		{
			name: "arm network once", arguments: []string{"define", definition},
			response: powerResponse{BootDevice: "network"}, operation: "set_boot_device", bootDevice: "network",
		},
		{
			name: "arm network once directly", arguments: []string{"boot-once-network", PowerTargetDomain},
			response: powerResponse{BootDevice: "network"}, operation: "set_boot_device", bootDevice: "network",
		},
		{
			name: "cancel pending boot", arguments: []string{"boot-default", PowerTargetDomain},
			response: powerResponse{BootDevice: "disk"}, operation: "set_boot_device", bootDevice: "disk",
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			clientConnection, serverConnection := net.Pipe()
			serverErrors := make(chan error, 1)
			go func() {
				var returnErr error
				defer func() { serverErrors <- errors.Join(returnErr, serverConnection.Close()) }()
				var request powerRequest
				if err := json.NewDecoder(serverConnection).Decode(&request); err != nil {
					returnErr = err
					return
				}
				if request.Operation != testCase.operation || request.BootDevice != testCase.bootDevice {
					returnErr = &unexpectedRequestError{request: request}
					return
				}
				returnErr = json.NewEncoder(serverConnection).Encode(testCase.response)
			}()
			client := Client{Dialer: pipeDialer{connection: clientConnection}, Deadline: time.Second}
			stdout, err := client.Run(t.Context(), testCase.arguments)
			if err != nil {
				t.Fatal(err)
			}
			if testCase.wantOutput != "" && !strings.Contains(stdout, testCase.wantOutput) {
				t.Fatalf("stdout = %q, want %q", stdout, testCase.wantOutput)
			}
			if err := <-serverErrors; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBootDeviceFromDomainXMLAcceptsOnlyBoundedBootOrder(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		xml        string
		wantDevice string
		wantError  string
	}{
		{name: "disk", xml: `<domain><os><boot dev="hd"/></os></domain>`, wantDevice: "disk"},
		{name: "network then disk", xml: `<domain><os><boot dev="network"/><boot dev="hd"/></os></domain>`, wantDevice: "network"},
		{name: "disk then network", xml: `<domain><os><boot dev="hd"/><boot dev="network"/></os></domain>`, wantDevice: "disk"},
		{name: "missing boot device", xml: `<domain><os/></domain>`, wantError: "has no boot device"},
		{name: "unsupported boot device", xml: `<domain><os><boot dev="fd"/></os></domain>`, wantError: "is not supported"},
		{name: "trailing document", xml: `<domain><os><boot dev="hd"/></os></domain><domain/>`, wantError: "is invalid"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			path := t.TempDir() + "/domain.xml"
			if err := os.WriteFile(path, []byte(testCase.xml), 0o600); err != nil {
				t.Fatal(err)
			}
			device, err := bootDeviceFromDomainXML(path)
			if testCase.wantError != "" {
				if err == nil || !strings.Contains(err.Error(), testCase.wantError) {
					t.Fatalf("bootDeviceFromDomainXML() error = %v, want %q", err, testCase.wantError)
				}
				return
			}
			if err != nil || device != testCase.wantDevice {
				t.Fatalf("bootDeviceFromDomainXML() = %q, %v; want %q", device, err, testCase.wantDevice)
			}
		})
	}
}

type pipeDialer struct {
	connection net.Conn
}

func (d pipeDialer) DialContext(context.Context, uint32, uint32) (net.Conn, error) {
	return d.connection, nil
}

func TestClientTranslatesDaemonStateForBMCMock(t *testing.T) {
	clientConnection, serverConnection := net.Pipe()
	serverErrors := make(chan error, 1)
	go func() {
		var returnErr error
		defer func() { serverErrors <- errors.Join(returnErr, serverConnection.Close()) }()
		var request powerRequest
		if err := json.NewDecoder(serverConnection).Decode(&request); err != nil {
			returnErr = err
			return
		}
		if request.Operation != "state" || request.Action != "" {
			returnErr = &unexpectedRequestError{request: request}
			return
		}
		if err := json.NewEncoder(serverConnection).Encode(powerResponse{PowerState: "on"}); err != nil {
			returnErr = err
			return
		}
	}()
	client := Client{Dialer: pipeDialer{connection: clientConnection}, Deadline: time.Second}
	stdout, err := client.Run(t.Context(), []string{"--connect", "vm:///system", "domstate", PowerTargetDomain})
	if err != nil {
		t.Fatal(err)
	}
	if stdout != "running\n" {
		t.Fatalf("stdout = %q", stdout)
	}
	if err := <-serverErrors; err != nil {
		t.Fatal(err)
	}
}

func TestClientSendsMappedPowerAction(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"script", []string{"reset", PowerTargetDomain}, ""},
		{"receipt", []string{"reset", "--verbose", PowerTargetDomain}, "Reset request accepted for power-target.\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clientConnection, serverConnection := net.Pipe()
			serverErrors := make(chan error, 1)
			go func() {
				var returnErr error
				defer func() { serverErrors <- errors.Join(returnErr, serverConnection.Close()) }()
				var request powerRequest
				if err := json.NewDecoder(serverConnection).Decode(&request); err != nil {
					returnErr = err
					return
				}
				if request.Operation != "apply" || request.Action != "ForceRestart" {
					returnErr = &unexpectedRequestError{request: request}
					return
				}
				if err := json.NewEncoder(serverConnection).Encode(powerResponse{PowerState: "on"}); err != nil {
					returnErr = err
					return
				}
			}()
			client := Client{Dialer: pipeDialer{connection: clientConnection}, Deadline: time.Second}
			stdout, err := client.Run(t.Context(), tc.args)
			if err != nil {
				t.Fatal(err)
			}
			if stdout != tc.want {
				t.Fatalf("stdout = %q", stdout)
			}
			if err := <-serverErrors; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestClientQueriesExactPowerOperation(t *testing.T) {
	clientConnection, serverConnection := net.Pipe()
	serverErrors := make(chan error, 1)
	go func() {
		var returnErr error
		defer func() { serverErrors <- errors.Join(returnErr, serverConnection.Close()) }()
		var request powerRequest
		if err := json.NewDecoder(serverConnection).Decode(&request); err != nil {
			returnErr = err
			return
		}
		if request.Version != 2 || request.Operation != "query" || request.OperationID != "operation-id" {
			returnErr = &unexpectedRequestError{request: request}
			return
		}
		returnErr = json.NewEncoder(serverConnection).Encode(powerResponse{
			Version: 2, PowerState: "on",
			Operation: &PowerOperation{
				ID: "operation-id", SourceBMCMachineID: "bmc-id", TargetMachineID: "target-id",
				Action: "GracefulRestart", Status: "failed", Phase: "waiting_poweroff",
				Failure:           &PowerOperationFailure{Code: "graceful_shutdown_timeout", Summary: "The guest did not shut down gracefully."},
				RecommendedAction: "ForceRestart",
			},
		})
	}()
	client := Client{Dialer: pipeDialer{connection: clientConnection}, Deadline: time.Second}
	stdout, err := client.Run(t.Context(), []string{"power-query", PowerTargetDomain, "operation-id"})
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		`"source_bmc_machine_id":"bmc-id"`, `"target_machine_id":"target-id"`,
		`"status":"failed"`, `"code":"graceful_shutdown_timeout"`, `"recommended_action":"ForceRestart"`,
	} {
		if !strings.Contains(stdout, expected) {
			t.Fatalf("stdout = %q, want %s", stdout, expected)
		}
	}
	if err := <-serverErrors; err != nil {
		t.Fatal(err)
	}
}

func TestClientReturnsBoundedDaemonRejection(t *testing.T) {
	clientConnection, serverConnection := net.Pipe()
	serverErrors := make(chan error, 1)
	go func() {
		var returnErr error
		defer func() { serverErrors <- errors.Join(returnErr, serverConnection.Close()) }()
		var request powerRequest
		if err := json.NewDecoder(serverConnection).Decode(&request); err != nil {
			returnErr = err
			return
		}
		if err := json.NewEncoder(serverConnection).Encode(powerResponse{Error: "BMC peer is not authorized to control a machine"}); err != nil {
			returnErr = err
			return
		}
	}()
	client := Client{Dialer: pipeDialer{connection: clientConnection}, Deadline: time.Second}
	_, err := client.Run(t.Context(), []string{"reset", PowerTargetDomain})
	if err == nil || !strings.Contains(err.Error(), "BMC peer is not authorized") {
		t.Fatalf("Run error = %v", err)
	}
	if err := <-serverErrors; err != nil {
		t.Fatal(err)
	}
}

type unexpectedRequestError struct {
	request powerRequest
}

func (e *unexpectedRequestError) Error() string {
	encoded, err := json.Marshal(e.request)
	if err != nil {
		return "unexpected request could not be encoded"
	}
	return "unexpected request: " + string(encoded)
}
