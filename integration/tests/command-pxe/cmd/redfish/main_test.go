// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestPatchBootOnceRunsBoundedVirshSequence(t *testing.T) {
	var calls [][]string
	var definitionPath string
	runner := func(_ context.Context, arguments ...string) ([]byte, error) {
		calls = append(calls, slices.Clone(arguments))
		switch {
		case slices.Equal(arguments, []string{"--connect", "vm:///system", "dumpxml", "--inactive", "power-target"}):
			return []byte("<domain><os><boot dev=\"hd\"/></os></domain>"), nil
		case len(arguments) == 4 && slices.Equal(arguments[:3], []string{"--connect", "vm:///system", "define"}):
			definitionPath = arguments[3]
			definition, err := os.ReadFile(definitionPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(definition), `<boot dev="network"/><boot dev="hd"/>`) {
				t.Fatalf("domain definition = %q", definition)
			}
			return nil, nil
		default:
			t.Fatalf("unexpected virsh call: %q", arguments)
			return nil, nil
		}
	}

	request := httptest.NewRequest(http.MethodPatch, systemPath, strings.NewReader(
		`{"Boot":{"BootSourceOverrideEnabled":"Once","BootSourceOverrideTarget":"Pxe"}}`,
	))
	request.SetBasicAuth(username, password)
	response := httptest.NewRecorder()
	newRedfishHandler(runner, log.New(io.Discard, "", 0)).ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	if len(calls) != 2 {
		t.Fatalf("virsh calls = %q", calls)
	}
	if definitionPath == "" {
		t.Fatal("define did not receive a domain XML path")
	}
	if _, err := os.Stat(definitionPath); !os.IsNotExist(err) {
		t.Fatalf("temporary domain XML still exists: %v", err)
	}
}

func TestPatchRejectsNonOneShotBootWithoutCallingVirsh(t *testing.T) {
	called := false
	runner := func(context.Context, ...string) ([]byte, error) {
		called = true
		return nil, nil
	}
	request := httptest.NewRequest(http.MethodPatch, systemPath, strings.NewReader(
		`{"Boot":{"BootSourceOverrideEnabled":"Continuous","BootSourceOverrideTarget":"Pxe"}}`,
	))
	request.SetBasicAuth(username, password)
	response := httptest.NewRecorder()
	newRedfishHandler(runner, log.New(io.Discard, "", 0)).ServeHTTP(response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	if called {
		t.Fatal("invalid boot override called virsh")
	}
}

func TestForceRestartUsesBoundPowerTarget(t *testing.T) {
	var got []string
	runner := func(_ context.Context, arguments ...string) ([]byte, error) {
		got = slices.Clone(arguments)
		return nil, nil
	}
	request := httptest.NewRequest(http.MethodPost, resetPath, strings.NewReader(`{"ResetType":"ForceRestart"}`))
	request.SetBasicAuth(username, password)
	response := httptest.NewRecorder()
	newRedfishHandler(runner, log.New(io.Discard, "", 0)).ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %q", response.Code, response.Body.String())
	}
	want := []string{"--connect", "vm:///system", "reset", "power-target"}
	if !slices.Equal(got, want) {
		t.Fatalf("virsh call = %q, want %q", got, want)
	}
}
