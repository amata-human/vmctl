// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package devicecore owns native model lifetime and private transport setup.
package devicecore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/NVIDIA/vmctl/internal/devicecore/daemonclient"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/devicefs"
	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

type Instance struct {
	device.Model
	services   *services
	peers      *transport.Peers
	filesystem *devicefs.Filesystem
}

// SubscribePeerChanges creates an independent notification stream. A VF uses
// its parent's instance to subscribe to the borrowed peer transport.
func (i *Instance) SubscribePeerChanges() device.PeerSubscription {
	return i.peers.Subscribe()
}

// Configuration is private vmd launch data, never the public device API.
type Configuration struct {
	Parameters map[string]string `json:"parameters,omitempty"`
	transport.Configuration
	Daemon     *deviceipc.Configuration `json:"daemon,omitempty"`
	Filesystem string                   `json:"filesystem,omitempty"`
	NetworkFD  int                      `json:"network_fd,omitempty"`
	Interface  *device.PCIInterface     `json:"interface,omitempty"`
}

type services struct {
	network    *networkEndpoint
	networkFD  int
	filesystem *devicefs.Filesystem
	daemon     *deviceipc.Configuration
	ctx        context.Context
	cancel     context.CancelFunc
	gateOnce   sync.Once
	gate       chan struct{}
	client     *daemonclient.Client
}

func (s *services) connectionGate() chan struct{} {
	s.gateOnce.Do(func() { s.gate = make(chan struct{}, 1) })
	return s.gate
}

func (s *services) connection(ctx context.Context) (*daemonclient.Client, error) {
	if s.daemon == nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device daemon access is not granted"}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	gate := s.connectionGate()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case gate <- struct{}{}:
	}
	defer func() { <-gate }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.client == nil {
		c, err := daemonclient.Open(ctx, *s.daemon)
		if err != nil {
			return nil, err
		}
		s.client = c
	}
	return s.client, nil
}
func (s *services) Chip(ctx context.Context, port string) (device.ChipPower, error) {
	c, err := s.connection(ctx)
	if err != nil {
		return nil, err
	}
	return c.Chip(port)
}
func (s *services) WatchHost(ctx context.Context, notify func(context.Context, device.HostEvent) error) error {
	c, err := s.connection(ctx)
	if err != nil {
		return err
	}
	return c.WatchHost(ctx, notify)
}
func (s *services) close() error {
	s.cancel()
	networkErr := s.closeNetwork()
	gate := s.connectionGate()
	gate <- struct{}{}
	defer func() { <-gate }()
	if s.client != nil {
		return errors.Join(networkErr, s.client.Close())
	}
	return networkErr
}

func (s *services) FS() (device.FileSystem, error) {
	if s.filesystem == nil {
		return devicefs.Unavailable{}.FS()
	}
	return s.filesystem.FS()
}

func Open(path string, factory func(string, device.Peers, device.VMD) (device.Model, error)) (*Instance, error) {
	return OpenDeclared(path, func(port string, peers device.Peers, vmd device.VMD, _ *device.PCIInterface) (device.Model, error) {
		return factory(port, peers, vmd)
	})
}

func OpenDeclared(path string, factory func(string, device.Peers, device.VMD, *device.PCIInterface) (device.Model, error)) (*Instance, error) {
	return OpenParameterized(path, func(port string, peers device.Peers, vmd device.VMD, expected *device.PCIInterface, _ map[string]string) (device.Model, error) {
		return factory(port, peers, vmd, expected)
	})
}

func OpenParameterized(path string, factory func(string, device.Peers, device.VMD, *device.PCIInterface, map[string]string) (device.Model, error)) (_ *Instance, returnErr error) {
	var model device.Model
	instance, err := openConfiguration(path, func(port string, peers device.Peers, vmd device.VMD, expected *device.PCIInterface, parameters map[string]string) error {
		var err error
		model, err = factory(port, peers, vmd, expected, parameters)
		if model == nil && err == nil {
			return errors.New("device factory returned no model")
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	instance.Model = model
	return instance, nil
}

// OpenEndpoint opens the same per-attachment services for a non-PCI frontend.
// The caller stops the endpoint before closing its returned service grants.
func OpenEndpoint(path string, start func(string, device.Peers, device.VMD, *device.PCIInterface, map[string]string) error) (io.Closer, error) {
	instance, err := openConfiguration(path, start)
	if err != nil {
		return nil, err
	}
	return instance, nil
}

func openConfiguration(path string, start func(string, device.Peers, device.VMD, *device.PCIInterface, map[string]string) error) (_ *Instance, returnErr error) {
	defer func() {
		if returnErr != nil && diagnostic.Primary(returnErr) == nil {
			returnErr = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device cannot initialize", Cause: returnErr}
		}
	}()
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect device launch configuration: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("device launch configuration must be an owner-only regular file")
	}
	data, err := os.ReadFile(path) // #nosec G304 -- QEMU supplies the daemon-created owner-only launch file; reading that selected file is this boundary's purpose.
	if err != nil {
		return nil, fmt.Errorf("read device launch configuration: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var config Configuration
	if err := decoder.Decode(&config); err != nil {
		return nil, fmt.Errorf("decode device launch configuration: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.Join(errors.New("trailing device launch configuration"), err)
	}
	if config.Daemon != nil {
		if err := config.Daemon.Validate(config.Port); err != nil {
			return nil, err
		}
	}
	peers, err := transport.OpenPeers(config.Configuration)
	if err != nil {
		return nil, err
	}
	var filesystem *devicefs.Filesystem
	serviceCtx, cancel := context.WithCancel(context.Background())
	vmd := &services{daemon: config.Daemon, ctx: serviceCtx, cancel: cancel}
	if config.NetworkFD != 0 {
		if config.NetworkFD < 3 || config.Interface == nil || !config.Interface.Network {
			return nil, errors.Join(&diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device network grant is invalid"}, vmd.close(), peers.Close())
		}
	}
	vmd.networkFD = config.NetworkFD
	if config.Filesystem != "" {
		filesystem, err = devicefs.Open(config.Filesystem)
		if err != nil {
			return nil, errors.Join(err, vmd.close(), peers.Close())
		}
		vmd.filesystem = filesystem
	}
	closeServices := func() error {
		if filesystem != nil {
			return errors.Join(vmd.close(), filesystem.Close(), peers.Close())
		}
		return errors.Join(vmd.close(), peers.Close())
	}
	if err := start(config.Port, peers, vmd, config.Interface, config.Parameters); err != nil {
		return nil, errors.Join(err, closeServices())
	}
	return &Instance{services: vmd, peers: peers, filesystem: filesystem}, nil
}

func (i *Instance) Close() error {
	var result error
	if model, ok := i.Model.(interface{ Close() error }); ok {
		result = errors.Join(result, model.Close())
	}
	if i.services != nil {
		result = errors.Join(result, i.services.close())
	}
	if i.filesystem != nil {
		result = errors.Join(result, i.filesystem.Close())
	}
	// VFs borrow the PF's services; only their model belongs to this instance.
	if i.peers != nil {
		result = errors.Join(result, i.peers.Close())
	}
	if result != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "native device shutdown failed", Cause: result}
	}
	return nil
}
