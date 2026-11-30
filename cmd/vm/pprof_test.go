// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type profilerFailWriter struct{ err error }

func (w profilerFailWriter) Write([]byte) (int, error) { return 0, w.err }

func TestProfilerServesPprofOnLoopback(t *testing.T) {
	var stderr bytes.Buffer
	profiler, err := startProfiler("127.0.0.1:0", &stderr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := profiler.Close(); err != nil {
			t.Error(err)
		}
	})

	response, err := http.Get("http://" + profiler.listener.Addr().String() + "/debug/pprof/")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			t.Error(err)
		}
	}()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status = %s", response.Status)
	}
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "pprof listening") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if profiler.server.ReadHeaderTimeout != pprofReadHeaderTimeout {
		t.Fatalf("ReadHeaderTimeout = %s, want %s", profiler.server.ReadHeaderTimeout, pprofReadHeaderTimeout)
	}
}

func TestProfilerRejectsNonLoopbackAddress(t *testing.T) {
	if _, err := startProfiler("0.0.0.0:0", io.Discard); err == nil {
		t.Fatal("startProfiler accepted a non-loopback address")
	}
}

func TestProfilerReportsListenerStatusWriteFailure(t *testing.T) {
	cause := errors.New("closed stderr")
	if _, err := startProfiler("127.0.0.1:0", profilerFailWriter{err: cause}); !errors.Is(err, cause) {
		t.Fatalf("startProfiler() error = %v, want status write cause", err)
	}
}

func TestInternalCommandsDoNotStartProfiler(t *testing.T) {
	t.Setenv(pprofAddressEnvironment, "127.0.0.1:0")
	for _, command := range []string{"_vsock-connect", "_tap-open", "_network-anchor"} {
		profiler, err := startProfilerFromEnvironment([]string{command}, io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", command, err)
		}
		if profiler != nil {
			if err := profiler.Close(); err != nil {
				t.Errorf("%s: close profiler: %v", command, err)
			}
			t.Fatalf("%s started a profiler", command)
		}
	}
}
