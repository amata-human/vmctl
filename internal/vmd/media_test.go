// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
)

type recordingMediaBroker struct {
	payload []byte
	cid     uint32
	volume  domain.Volume
}

func (b *recordingMediaBroker) Create(_ context.Context, cid uint32, _ int64, _ string, source io.Reader) (domain.Volume, error) {
	b.cid = cid
	var err error
	b.payload, err = io.ReadAll(source)
	return b.volume, err
}

func (b *recordingMediaBroker) List(context.Context, uint32) ([]domain.Volume, error) {
	if b.volume.ID == "" {
		return []domain.Volume{}, nil
	}
	return []domain.Volume{b.volume}, nil
}

func (b *recordingMediaBroker) Insert(context.Context, uint32, string) (domain.Volume, error) {
	b.volume.AttachedMachineID = "target-id"
	return b.volume, nil
}

func (b *recordingMediaBroker) Eject(context.Context, uint32, string) (domain.Volume, error) {
	b.volume.AttachedMachineID = ""
	return b.volume, nil
}

func (b *recordingMediaBroker) Destroy(context.Context, uint32, string) (domain.Volume, error) {
	return b.volume, nil
}

func TestMediaServiceCreateUploadsOpaqueBytesWithoutExposingHostPath(t *testing.T) {
	payload := []byte("opaque-ext4-image")
	broker := &recordingMediaBroker{volume: domain.Volume{
		ID: "media-id", Type: domain.VolumeTypeMedia, Path: "/host/private/disk.raw",
		SizeBytes: int64(len(payload)), ContentSHA256: strings.Repeat("a", 64), CreatedAt: time.Unix(1, 0).UTC(),
	}}
	header := `{"version":1,"operation":"create","size_bytes":17,"sha256":"` + strings.Repeat("a", 64) + `"}` + "\n"
	connection := &memoryPowerConnection{input: bytes.NewReader(append([]byte(header), payload...)), cid: 88}
	service := &MediaService{Broker: broker, Deadline: time.Second, UploadDeadline: time.Second}
	if err := service.handle(t.Context(), connection); err != nil {
		t.Fatal(err)
	}
	if broker.cid != 88 || !bytes.Equal(broker.payload, payload) {
		t.Fatalf("broker CID/payload = %d/%q", broker.cid, broker.payload)
	}
	var response map[string]any
	if err := json.Unmarshal(connection.output.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	encoded := connection.output.String()
	if strings.Contains(encoded, broker.volume.Path) || !strings.Contains(encoded, `"id":"media-id"`) {
		t.Fatalf("media response = %q", encoded)
	}
}

func TestMediaServiceRejectsStreamingOperation(t *testing.T) {
	connection := &memoryPowerConnection{input: bytes.NewReader([]byte("{\"version\":1,\"operation\":\"stream\"}\n")), cid: 88}
	service := &MediaService{Broker: &recordingMediaBroker{}, Deadline: time.Second}
	if err := service.handle(t.Context(), connection); err == nil {
		t.Fatal("streaming operation was accepted")
	}
	if !strings.Contains(connection.output.String(), "BMC virtual media operation is not supported") {
		t.Fatalf("media response = %q", connection.output.String())
	}
}

func TestMediaServiceListReturnsAnExplicitEmptyCollection(t *testing.T) {
	connection := &memoryPowerConnection{input: bytes.NewReader([]byte("{\"version\":1,\"operation\":\"list\"}\n")), cid: 88}
	service := &MediaService{Broker: &recordingMediaBroker{}, Deadline: time.Second}
	if err := service.handle(t.Context(), connection); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(connection.output.String(), `"media":[]`) {
		t.Fatalf("media response = %q", connection.output.String())
	}
}
