// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSystemReportsPowerBackendState(t *testing.T) {
	t.Parallel()
	var received []string
	handler := newRedfishHandler(func(_ context.Context, arguments ...string) ([]byte, error) {
		received = append([]string(nil), arguments...)
		return []byte("running\n"), nil
	}, log.New(io.Discard, "", 0))
	request := authenticatedRequest(t, http.MethodGet, systemPath, "")
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusOK, response.Body.String())
	}
	wantArguments := []string{"--connect", "vm:///system", "domstate", "power-target"}
	if !reflect.DeepEqual(received, wantArguments) {
		t.Fatalf("arguments = %#v, want %#v", received, wantArguments)
	}
	var system computerSystem
	if err := json.Unmarshal(response.Body.Bytes(), &system); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if system.PowerState != "On" {
		t.Fatalf("PowerState = %q, want On", system.PowerState)
	}
}

func TestResetActionsInvokePowerShim(t *testing.T) {
	t.Parallel()
	for resetType, verb := range map[string]string{
		"ForceRestart": "reset", "GracefulRestart": "reboot", "ForceOff": "destroy",
		"GracefulShutdown": "shutdown", "On": "start",
	} {
		t.Run(resetType, func(t *testing.T) {
			var received []string
			handler := newRedfishHandler(func(_ context.Context, arguments ...string) ([]byte, error) {
				received = append([]string(nil), arguments...)
				return nil, nil
			}, log.New(io.Discard, "", 0))
			request := authenticatedRequest(t, http.MethodPost, resetPath, `{"ResetType":"`+resetType+`"}`)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			if response.Code != http.StatusNoContent {
				t.Fatalf("status = %d, want %d; body = %s", response.Code, http.StatusNoContent, response.Body.String())
			}
			wantArguments := []string{"--connect", "vm:///system", verb, "power-target"}
			if !reflect.DeepEqual(received, wantArguments) {
				t.Fatalf("arguments = %#v, want %#v", received, wantArguments)
			}
		})
	}
}

func TestRequestsRequireAuthentication(t *testing.T) {
	t.Parallel()
	called := false
	handler := newRedfishHandler(func(_ context.Context, _ ...string) ([]byte, error) {
		called = true
		return nil, nil
	}, log.New(io.Discard, "", 0))
	request := httptest.NewRequest(http.MethodGet, systemPath, nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	if called {
		t.Fatal("unauthenticated request reached power backend")
	}
}

func TestResetRejectsUnsupportedType(t *testing.T) {
	t.Parallel()
	called := false
	handler := newRedfishHandler(func(_ context.Context, _ ...string) ([]byte, error) {
		called = true
		return nil, nil
	}, log.New(io.Discard, "", 0))
	request := authenticatedRequest(t, http.MethodPost, resetPath, `{"ResetType":"Nmi"}`)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadRequest)
	}
	if called {
		t.Fatal("unsupported reset reached power backend")
	}
}

func TestPowerBackendFailureIsReported(t *testing.T) {
	t.Parallel()
	handler := newRedfishHandler(func(_ context.Context, _ ...string) ([]byte, error) {
		return nil, errors.New("backend unavailable")
	}, log.New(io.Discard, "", 0))
	request := authenticatedRequest(t, http.MethodPost, resetPath, `{"ResetType":"ForceRestart"}`)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusBadGateway)
	}
}

func TestResetCanDelayResponseAfterPowerRequestForDisconnectTest(t *testing.T) {
	t.Parallel()
	called := make(chan struct{})
	handler := newRedfishHandler(func(_ context.Context, _ ...string) ([]byte, error) {
		close(called)
		return nil, nil
	}, log.New(io.Discard, "", 0))
	request := authenticatedRequest(t, http.MethodPost, resetPath, `{"ResetType":"ForceRestart"}`)
	request.Header.Set(disconnectAfterCommitHeader, "1")
	requestContext, cancel := context.WithCancel(request.Context())
	request = request.WithContext(requestContext)
	response := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(response, request)
		close(done)
	}()

	<-called
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("handler did not observe the disconnected client")
	}
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want no response after disconnect", response.Code)
	}
}

func TestGeneratedCertificateLoads(t *testing.T) {
	t.Parallel()
	certificate, err := generateCertificate(time.Unix(1_800_000_000, 0))
	if err != nil {
		t.Fatalf("generate certificate: %v", err)
	}
	if len(certificate.Certificate) != 1 {
		t.Fatalf("certificate chain length = %d, want 1", len(certificate.Certificate))
	}
	if _, err := tls.X509KeyPair(
		pemCertificate(t, certificate.Certificate[0]),
		pemPrivateKey(t, certificate.PrivateKey),
	); err != nil {
		t.Fatalf("reload generated certificate: %v", err)
	}
}

func TestParseBMCMockArguments(t *testing.T) {
	t.Parallel()
	settings, err := parseConfig([]string{
		"--state-file", "/var/lib/vm-bmc-mock/accounts.json",
		"--port", "443",
		"--machine-role", "host",
		"--state-backend", "libvirt",
		"--hardware-profile", "generic_ami",
		"--dpu-count", "1",
		"--instance-index", "1",
		"--libvirt-domain", "power-target",
		"--libvirt-uri", "vm:///system",
		"--virsh-path", "/usr/local/libexec/vm-bmc-virsh",
		"--dpu-bmc-firmware", "BF-test-bmc",
		"--dpu-uefi-firmware", "BF-test-uefi",
		"--dpu-bsp-firmware", "BF-test-bsp",
		"--dpu-cec-firmware", "BF-test-cec",
		"--dpu-nic-firmware", "BF-test-nic",
	})
	if err != nil {
		t.Fatalf("parse config: %v", err)
	}
	if settings.port != 443 || settings.hardwareProfile != "generic_ami" || settings.instanceIndex != 1 {
		t.Fatalf("config = %#v", settings)
	}
	if settings.stateFile != "/var/lib/vm-bmc-mock/accounts.json" {
		t.Fatalf("account state file = %q", settings.stateFile)
	}
	if settings.dpuBMCFirmware != "BF-test-bmc" || settings.dpuBSPFirmware != "BF-test-bsp" || settings.dpuNICFirmware != "BF-test-nic" {
		t.Fatalf("firmware config = %#v", settings)
	}
}

func TestParseBMCMockArgumentsRejectsWrongBackend(t *testing.T) {
	t.Parallel()
	_, err := parseConfig([]string{
		"--port", "443",
		"--machine-role", "host",
		"--state-backend", "internal",
		"--hardware-profile", "generic_ami",
		"--instance-index", "1",
		"--libvirt-domain", "power-target",
		"--libvirt-uri", "vm:///system",
		"--virsh-path", "/usr/local/libexec/vm-bmc-virsh",
		"--dpu-bmc-firmware", "BF-test-bmc",
		"--dpu-uefi-firmware", "BF-test-uefi",
		"--dpu-bsp-firmware", "BF-test-bsp",
		"--dpu-cec-firmware", "BF-test-cec",
		"--dpu-nic-firmware", "BF-test-nic",
	})
	if err == nil || !strings.Contains(err.Error(), "state backend") {
		t.Fatalf("error = %v, want state backend rejection", err)
	}
}

func authenticatedRequest(t *testing.T, method, path, body string) *http.Request {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.SetBasicAuth(username, password)
	return request
}

func pemCertificate(t *testing.T, der []byte) []byte {
	t.Helper()
	return pemEncode(t, "CERTIFICATE", der)
}

func pemPrivateKey(t *testing.T, key any) []byte {
	t.Helper()
	privateKey, ok := key.(*ecdsa.PrivateKey)
	if !ok {
		t.Fatalf("private key type = %T, want *ecdsa.PrivateKey", key)
	}
	der, err := x509.MarshalECPrivateKey(privateKey)
	if err != nil {
		t.Fatalf("marshal private key: %v", err)
	}
	return pemEncode(t, "EC PRIVATE KEY", der)
}

func pemEncode(t *testing.T, blockType string, der []byte) []byte {
	t.Helper()
	var output strings.Builder
	if err := pem.Encode(&output, &pem.Block{Type: blockType, Bytes: der}); err != nil {
		t.Fatalf("encode PEM: %v", err)
	}
	return []byte(output.String())
}

func TestParseBMCMockZeroDPUs(t *testing.T) {
	t.Parallel()
	args := []string{"--port", "443", "--machine-role", "host", "--state-backend", "libvirt",
		"--hardware-profile", "generic_ami", "--libvirt-domain", "power-target",
		"--libvirt-uri", "vm:///system", "--virsh-path", "/usr/local/libexec/vm-bmc-virsh"}
	if _, err := parseConfig(args); err != nil {
		t.Fatalf("zero-DPU configuration without firmware: %v", err)
	}
	if _, err := parseConfig(append(args, "--dpu-bmc-firmware", "test")); err == nil || !strings.Contains(err.Error(), "at least one DPU") {
		t.Fatalf("error = %v, want zero-DPU firmware rejection", err)
	}
}
