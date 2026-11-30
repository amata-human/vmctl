// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package passt adapts the passt executable and its per-VM process.
package passt

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/launch"
)

type Forward struct {
	Protocol      string `json:"protocol"`
	ListenAddress string `json:"listen_address"`
	HostPort      int    `json:"host_port"`
	GuestPort     int    `json:"guest_port"`
}

type Config struct {
	Directory string
	Socket    string
	Forwards  []Forward
}

type Client interface {
	Start(context.Context, Config) error
	Stop(context.Context, string) error
	Running(context.Context, string) (bool, error)
}

type Live struct {
	Launch   func(context.Context, launch.Spec) error
	LookPath func(string) (string, error)
}

func NewLive() *Live { return &Live{Launch: launch.Launch, LookPath: exec.LookPath} }

func Arguments(config Config) ([]string, error) {
	// Preserve the established management subnet. Let passt discover host DNS
	// and configure DHCP and DNS forwarding together. Older versions advertise
	// the gateway for loopback host resolvers, so overriding only the forwarding
	// address breaks name resolution for DHCP clients.
	// Older passt versions silently truncate long socket arguments. Launch
	// from the socket directory and pass its basename to preserve the path.
	args := []string{"--one-off", "--socket", filepath.Base(config.Socket),
		"--log-file", filepath.Join(filepath.Dir(config.Socket), "passt.log"),
		"--pid", filepath.Join(filepath.Dir(config.Socket), "passt.pid"),
		"--address", "10.0.2.15", "--netmask", "24", "--gateway", "10.0.2.2", "--mtu", "1500"}
	protocols := map[string]bool{}
	for _, f := range config.Forwards {
		if (f.Protocol != "tcp" && f.Protocol != "udp") || f.HostPort < 1 || f.HostPort > 65535 || f.GuestPort < 1 || f.GuestPort > 65535 {
			return nil, failure("validate passt port publication", config.Directory, fmt.Errorf("invalid endpoint %s:%d -> %d/%s", f.ListenAddress, f.HostPort, f.GuestPort, f.Protocol))
		}
		address := f.ListenAddress
		if address == "" {
			address = "127.0.0.1"
		}
		if _, err := netip.ParseAddr(address); err != nil {
			return nil, failure("validate passt listen address", config.Directory, err)
		}
		protocols[f.Protocol] = true
		args = append(args, "--"+f.Protocol+"-ports", fmt.Sprintf("%s/%d:%d", address, f.HostPort, f.GuestPort))
	}
	for _, protocol := range []string{"tcp", "udp"} {
		if !protocols[protocol] {
			args = append(args, "--"+protocol+"-ports", "none")
		}
	}
	return args, nil
}

func (c *Live) Start(ctx context.Context, config Config) error {
	path, err := c.LookPath(Executable)
	if err != nil {
		return failure("locate passt", config.Directory, err)
	}
	args, err := Arguments(config)
	if err != nil {
		return err
	}
	if err := c.Launch(ctx, launch.Spec{Operation: "passt start", Executable: path, Directory: filepath.Dir(config.Socket), Arguments: args,
		PIDFile: filepath.Join(config.Directory, "passt.pid"), IdentityPath: identityPath(config.Directory)}); err != nil {
		return failure("start passt process", config.Directory, err)
	}
	return nil
}

func identityPath(directory string) string { return filepath.Join(directory, "passt-process.json") }

func (c *Live) Stop(ctx context.Context, directory string) error {
	if err := launch.ValidateExisting(identityPath(directory), filepath.Join(directory, "passt.pid")); err != nil {
		return err
	}
	return launch.Stop(ctx, identityPath(directory))
}

func (c *Live) Running(ctx context.Context, directory string) (bool, error) {
	if err := launch.ValidateExisting(identityPath(directory), filepath.Join(directory, "passt.pid")); err != nil {
		return false, err
	}
	return launch.Running(ctx, identityPath(directory))
}

func failure(operation, directory string, cause error) error {
	code := diagnostic.CodeUnavailable
	switch {
	case errors.Is(cause, os.ErrPermission):
		code = diagnostic.CodePermission
	case errors.Is(cause, context.DeadlineExceeded):
		code = diagnostic.CodeTimeout
	case strings.HasPrefix(operation, "validate "):
		code = diagnostic.CodeInvalidInput
	}
	fields := []diagnostic.Field{{Label: "operation", Value: operation}, {Label: "runtime directory", Value: directory}}
	if operation == "locate passt" {
		fields = append(fields, diagnostic.Field{Label: "expected executable", Value: Executable})
	}
	return &diagnostic.Error{Code: code, Summary: "external networking operation failed",
		Fields: fields,
		Hint:   "run 'sudo vm host setup --apply', then inspect passt.log in the runtime directory", Cause: cause}
}
