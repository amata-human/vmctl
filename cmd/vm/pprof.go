// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	httppprof "net/http/pprof"
	"os"
	"strings"
	"time"
)

const (
	pprofAddressEnvironment = "VM_PPROF_ADDR"
	pprofReadHeaderTimeout  = 5 * time.Second
)

type profilerServer struct {
	listener net.Listener
	server   *http.Server
	failures chan error
}

func startProfilerFromEnvironment(args []string, stderr io.Writer) (*profilerServer, error) {
	address := strings.TrimSpace(os.Getenv(pprofAddressEnvironment))
	if address == "" || isInternalCommand(args) {
		return nil, nil
	}
	return startProfiler(address, stderr)
}

func startProfiler(address string, stderr io.Writer) (*profilerServer, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, err
	}
	tcpAddress, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !tcpAddress.IP.IsLoopback() {
		primary := fmt.Errorf("address %q must resolve to a loopback interface", address)
		return nil, errors.Join(primary, listener.Close())
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", httppprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", httppprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", httppprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", httppprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", httppprof.Trace)
	server := &http.Server{Handler: mux, ReadHeaderTimeout: pprofReadHeaderTimeout}
	profiler := &profilerServer{listener: listener, server: server, failures: make(chan error, 1)}
	if _, err := fmt.Fprintf(stderr, "vm: pprof listening on http://%s/debug/pprof/\n", listener.Addr()); err != nil {
		return nil, errors.Join(fmt.Errorf("write pprof listener status: %w", err), profiler.Close())
	}
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			profiler.failures <- err
		}
	}()
	return profiler, nil
}

func (p *profilerServer) Close() error {
	return p.server.Close()
}

func (p *profilerServer) Failures() <-chan error { return p.failures }

func isInternalCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	return args[0] == "_vsock-connect" || args[0] == "_tap-open" || args[0] == "_network-anchor"
}
