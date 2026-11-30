// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/devicepackage"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/state"
)

type Service struct {
	Store    *state.Store
	Packages *devicepackage.Service
}

func (s Service) List(ctx context.Context) ([]domain.VirtualDevice, error) {
	return s.Store.ListDevices(ctx)
}

func (s Service) Resolve(ctx context.Context, name string) (domain.VirtualDevice, error) {
	return s.Store.ResolveDevice(ctx, name)
}

func preparePorts(d *domain.VirtualDevice) error {
	if len(d.Descriptor.Ports) < 1 {
		return failure("device requires at least one port", nil)
	}
	configs := make([]transport.Config, len(d.Descriptor.Ports))
	for i, port := range d.Descriptor.PortNames() {
		config, err := identity(port)
		if err != nil {
			return err
		}
		configs[i] = config
	}
	for i := range configs {
		if len(configs) == 2 {
			other := configs[1-i]
			configs[i].PeerID, configs[i].PeerCertificate = other.BindingID, other.Certificate
			// Abstract Unix sockets disappear when QEMU exits, including after a crash.
			configs[i].Network, configs[i].Address, configs[i].Server = "unix", "@vmctl-device-"+d.ID, i == 0
		}
		// Three-port membership is derived from the persisted local identities.
		d.Ports = append(d.Ports, domain.DevicePort{Name: configs[i].Port, BindingID: configs[i].BindingID, Policy: configs[i]})
	}
	return nil
}

func identity(port string) (transport.Config, error) {
	c := transport.Config{Version: 1, Port: port}
	id, err := identifier.New()
	if err != nil {
		return c, unavailable("device binding identity could not be created", err)
	}
	c.BindingID = id
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return c, unavailable("device identity key could not be created", err)
	}
	now := time.Now()
	template := &x509.Certificate{SerialNumber: big.NewInt(now.UnixNano()), Subject: pkix.Name{CommonName: id}, NotBefore: now.Add(-time.Minute), NotAfter: now.AddDate(1, 0, 0), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth}}
	c.Certificate, err = x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		return c, unavailable("device identity certificate could not be created", err)
	}
	c.PrivateKey, err = x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return c, unavailable("device identity key could not be encoded", err)
	}
	return c, nil
}

func (s Service) RemoveStack(ctx context.Context, stack string) error {
	devices, err := s.List(ctx)
	if err != nil {
		return err
	}
	for _, d := range devices {
		if d.Stack == stack {
			if err := s.Remove(ctx, d.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// Remove retains the catalog owner through filesystem cleanup. Repeating an
// interrupted removal is safe, including after the files are already absent.
func (s Service) Remove(ctx context.Context, id string) (returnErr error) {
	release, err := s.Store.ClaimMachineOperation(ctx, "device-removal:"+id)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	if err := s.Store.BeginDeviceRemoval(ctx, id); err != nil {
		if errors.Is(err, identifier.ErrNotFound) {
			return nil
		}
		return err
	}
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id {
		return failure("device artifact identity is invalid", nil)
	}
	directory := filepath.Join(s.Store.Dir(), "devices", id)
	if err := action.Do(ctx, "remove virtual device artifacts", func() error {
		if err := os.RemoveAll(directory); err != nil {
			return err
		}
		// Persist directory-entry removal before forgetting its durable owner.
		parent, err := os.Open(filepath.Dir(directory))
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		return errors.Join(parent.Sync(), parent.Close())
	}); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "device artifact cleanup failed", Fields: []diagnostic.Field{{Label: "device ID", Value: id}, {Label: "expected path", Value: directory}}, Hint: "restore access to the device directory and retry 'vm stack down'", Cause: err}
	}
	return s.Store.RemoveDeletingDevice(ctx, id)
}

// Reconcile resumes only deletions already authorized in durable state.
func (s Service) Reconcile(ctx context.Context) error {
	devices, err := s.List(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, d := range devices {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		if d.Phase == "deleting" {
			if err := s.Remove(ctx, d.ID); err != nil {
				failures = append(failures, err)
			}
		}
	}
	return errors.Join(failures...)
}
