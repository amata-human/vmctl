// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package vmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/NVIDIA/vmctl/pkg/device"
)

type bootExecutor struct {
	devicePowerFunc
	run func(context.Context, string, func(context.Context) error, domain.Volume, io.Reader) error
}

func (e bootExecutor) BootDeviceMedia(ctx context.Context, _, target string, authorize func(context.Context) error, owner domain.Volume, source io.Reader, _ vmdconfig.VMDConfig) error {
	return e.run(ctx, target, authorize, owner, source)
}
func TestDeviceBootProtocolStreamsBoundedDataAndScopesOwner(t *testing.T) {
	store, _ := nativeStore(t, true)
	server, config, _ := deviceTestServer(t, store, nil)
	data := bytes.Repeat([]byte("boot"), 20000)
	digest := sha256.Sum256(data)
	media := device.BootMedia{SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(digest[:])}
	server.devices.executor = bootExecutor{run: func(ctx context.Context, target string, authorize func(context.Context) error, owner domain.Volume, source io.Reader) error {
		if err := authorize(ctx); err != nil {
			return err
		}
		if target != "chip" || owner.OwnerTargetID != target || owner.OwnerDevice.DeviceID != "power" || owner.OwnerDevice.Port != "chip" || owner.OwnerDevice.BindingID != "chip-binding" || owner.OwnerDevice.Epoch == "" || owner.SizeBytes != media.SizeBytes || owner.ContentSHA256 != media.SHA256 {
			return errors.New("incorrect boot ownership")
		}
		got, err := io.ReadAll(source)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, data) {
			return errors.New("incorrect media bytes")
		}
		return nil
	}}
	client := openDeviceClient(t, config)
	power, err := client.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	if err := power.(device.ChipBootController).BootMedia(t.Context(), media, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetStackDeviceLifecycle(t.Context(), "board", false); err != nil {
		t.Fatal(err)
	}
	if err := power.(device.ChipBootController).BootMedia(t.Context(), media, bytes.NewReader(data)); err == nil {
		t.Fatal("revoked boot accepted")
	}
}
func TestDeviceBootProtocolCancellationInterruptsUpload(t *testing.T) {
	store, _ := nativeStore(t, true)
	server, config, _ := deviceTestServer(t, store, nil)
	entered := make(chan struct{})
	finished := make(chan struct{})
	server.devices.executor = bootExecutor{run: func(ctx context.Context, _ string, authorize func(context.Context) error, _ domain.Volume, source io.Reader) error {
		defer close(finished)
		if err := authorize(ctx); err != nil {
			return err
		}
		close(entered)
		_, err := io.Copy(io.Discard, source)
		return err
	}}
	client := openDeviceClient(t, config)
	power, err := client.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	reader, writer := io.Pipe()
	defer func() {
		if err := errors.Join(reader.Close(), writer.Close()); err != nil {
			t.Error(err)
		}
	}()
	// A caller-owned source is explicitly interrupted along with its context.
	done := make(chan error, 1)
	go func() {
		done <- power.(device.ChipBootController).BootMedia(ctx, device.BootMedia{SizeBytes: 100, SHA256: string(bytes.Repeat([]byte("a"), 64))}, reader)
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("upload did not begin")
	}
	cancel()
	if err := writer.CloseWithError(context.Canceled); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("upload ignored cancellation")
	}
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("daemon upload worker leaked")
	}
}
func TestDeviceBootProtocolRequiresDeclaredPower(t *testing.T) {
	store, _ := nativeStore(t)
	server, config, _ := deviceTestServer(t, store, nil)
	server.devices.executor = bootExecutor{run: func(context.Context, string, func(context.Context) error, domain.Volume, io.Reader) error {
		t.Error("unowned boot reached executor")
		return nil
	}}
	client := openDeviceClient(t, config)
	power, err := client.Chip("chip")
	if err != nil {
		t.Fatal(err)
	}
	err = power.(device.ChipBootController).BootMedia(t.Context(), device.BootMedia{SizeBytes: 1, SHA256: string(bytes.Repeat([]byte("a"), 64))}, bytes.NewReader([]byte("x")))
	if err == nil || err.Error() != "device chip power ownership is not declared\n  port: chip" {
		t.Fatalf("error=%v", err)
	}
}
