// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package vmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"time"

	clientvsock "github.com/NVIDIA/vmctl/internal/clients/vsock"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmmedia "github.com/NVIDIA/vmctl/internal/media"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/NVIDIA/vmctl/pkg/device/firmware"
)

const (
	BMCMediaPort              uint32 = 4052
	mediaProtocolVersion             = 1
	maximumMediaHeaderBytes          = 16 << 10
	defaultMediaUploadTimeout        = 30 * time.Minute
)

type MediaRequestBroker interface {
	Create(context.Context, uint32, int64, string, io.Reader) (domain.Volume, error)
	List(context.Context, uint32) ([]domain.Volume, error)
	Insert(context.Context, uint32, string) (domain.Volume, error)
	Eject(context.Context, uint32, string) (domain.Volume, error)
	Destroy(context.Context, uint32, string) (domain.Volume, error)
}

type mediaRequest struct {
	Manifest  *firmware.Manifest `json:"manifest,omitempty"`
	Version   int                `json:"version"`
	Operation string             `json:"operation"`
	MediaID   string             `json:"media_id,omitempty"`
	SizeBytes int64              `json:"size_bytes,omitempty"`
	SHA256    string             `json:"sha256,omitempty"`
}

type mediaDevice struct {
	ID        string    `json:"id"`
	SizeBytes int64     `json:"size_bytes"`
	SHA256    string    `json:"sha256"`
	CreatedAt time.Time `json:"created_at"`
	Inserted  bool      `json:"inserted"`
}

type mediaResponse struct {
	Firmware *firmware.Snapshot `json:"firmware,omitempty"`
	Version  int                `json:"version"`
	Device   *mediaDevice       `json:"device,omitempty"`
	Media    *[]mediaDevice     `json:"media,omitempty"`
	Error    string             `json:"error,omitempty"`
}

type MediaService struct {
	Port           uint32
	Listen         PowerListenerFactory
	Broker         MediaRequestBroker
	Deadline       time.Duration
	UploadDeadline time.Duration
	connections    *bmcConnectionLimits
	stateMu        *stateAccess
}

func NewMediaService(power *PowerBroker, configs ...vmdconfig.VMDConfig) *MediaService {
	config := vmdconfig.Default()
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		config = configs[0]
	}
	return &MediaService{
		Port: BMCMediaPort,
		Listen: func(port uint32) (PowerListener, error) {
			return clientvsock.Listen(port)
		},
		Broker:         &MediaBroker{Power: power},
		Deadline:       config.RequestTimeout,
		UploadDeadline: defaultMediaUploadTimeout,
	}
}

func (s *MediaService) Serve(ctx context.Context) (returnErr error) {
	if s.Listen == nil || s.Broker == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media service is not configured"}
	}
	port := s.Port
	if port == 0 {
		port = BMCMediaPort
	}
	listener, err := s.Listen(port)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media listener cannot be opened", Fields: []diagnostic.Field{{Label: "vsock port", Value: fmt.Sprint(port)}}, Cause: err}
	}
	defer func() {
		if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, io.ErrClosedPipe) {
			returnErr = retainCleanup(returnErr, closeErr)
		}
	}()
	stopAccept := context.AfterFunc(ctx, func() {
		if closeErr := listener.Close(); closeErr != nil && !errors.Is(closeErr, io.ErrClosedPipe) {
			log.Printf("vm daemon: close BMC virtual media listener after cancellation: %v", closeErr)
		}
	})
	defer stopAccept()
	ctx, cancelHandlers := context.WithCancel(ctx)
	var handlers sync.WaitGroup
	defer func() { cancelHandlers(); handlers.Wait() }()
	limits := s.connections
	if limits == nil {
		limits = &bmcConnectionLimits{}
	}
	for {
		connection, err := listener.Accept()
		if err != nil {
			if context.Cause(ctx) != nil || errors.Is(err, io.ErrClosedPipe) {
				return nil
			}
			return err
		}
		release, admissionErr := limits.acquire(connection.PeerCID())
		if admissionErr != nil {
			// Rate-limit the warning before closing the overloaded connection.
			limits.warnRejection(admissionErr)
			if closeErr := connection.Close(); closeErr != nil {
				return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "rejected BMC connection could not be closed", Cause: closeErr}
			}
			continue
		}
		handlers.Add(1)
		go func() {
			defer handlers.Done()
			defer release()
			if err := s.handle(ctx, connection); err != nil {
				log.Printf("vm daemon: BMC virtual media request failed: %v", err)
			}
		}()
	}
}

func (s *MediaService) handle(ctx context.Context, connection clientvsock.Conn) (returnErr error) {
	defer func() {
		if closeErr := connection.Close(); closeErr != nil {
			returnErr = retainCleanup(returnErr, closeErr)
		}
	}()
	stopCancellation := context.AfterFunc(ctx, func() {
		if closeErr := connection.Close(); closeErr != nil {
			log.Printf("vm daemon: close BMC virtual media connection after cancellation: %v", closeErr)
		}
	})
	defer stopCancellation()
	deadline := s.Deadline
	if deadline <= 0 {
		deadline = defaultMediaUploadTimeout
	}
	if err := connection.SetDeadline(bmcHeaderDeadline(deadline)); err != nil {
		return mediaTransportError("set request deadline", err)
	}
	reader := bufio.NewReaderSize(connection, maximumMediaHeaderBytes+1)
	header, err := reader.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		failure := mediaProtocolFailure("BMC virtual media request header is too large", nil)
		return s.respond(connection, mediaResponse{Version: mediaProtocolVersion, Error: safeMediaError(failure)}, failure)
	}
	if err != nil {
		failure := mediaProtocolFailure("invalid BMC virtual media request", err)
		return s.respond(connection, mediaResponse{Version: mediaProtocolVersion, Error: safeMediaError(failure)}, failure)
	}
	if len(header) > maximumMediaHeaderBytes {
		failure := mediaProtocolFailure("BMC virtual media request header is too large", nil)
		return s.respond(connection, mediaResponse{Version: mediaProtocolVersion, Error: safeMediaError(failure)}, failure)
	}
	decoder := json.NewDecoder(bytes.NewReader(header))
	decoder.DisallowUnknownFields()
	var request mediaRequest
	if err := decoder.Decode(&request); err != nil {
		failure := mediaProtocolFailure("invalid BMC virtual media request", err)
		return s.respond(connection, mediaResponse{Version: mediaProtocolVersion, Error: safeMediaError(failure)}, failure)
	}
	if err := ensureMediaHeaderEOF(decoder); err != nil {
		failure := mediaProtocolFailure("invalid BMC virtual media request", err)
		return s.respond(connection, mediaResponse{Version: mediaProtocolVersion, Error: safeMediaError(failure)}, failure)
	}
	if err := validateMediaRequest(request); err != nil {
		return s.respond(connection, mediaResponse{Version: mediaProtocolVersion, Error: safeMediaError(err)}, err)
	}
	requestDeadline := deadline
	if request.Operation == "create" || request.Operation == "firmware-stage" {
		requestDeadline = s.UploadDeadline
		if requestDeadline <= 0 {
			requestDeadline = defaultMediaUploadTimeout
		}
	}
	if err := connection.SetDeadline(time.Now().Add(requestDeadline)); err != nil {
		return mediaTransportError("set media operation deadline", err)
	}
	requestCtx, cancel := context.WithTimeout(ctx, requestDeadline)
	defer cancel()
	if s.stateMu != nil {
		if err := s.stateMu.RLock(requestCtx); err != nil {
			return err
		}
		defer s.stateMu.RUnlock()
	}
	response := mediaResponse{Version: mediaProtocolVersion}
	var operationErr error
	switch request.Operation {
	case "require-host-privilege":
		broker, ok := s.Broker.(interface {
			RequireRestrictedHost(context.Context, uint32) error
		})
		if !ok {
			operationErr = hostPrivilegeFailure("broker is unavailable")
		} else {
			operationErr = broker.RequireRestrictedHost(requestCtx, connection.PeerCID())
		}
	case "firmware-state", "firmware-stage", "firmware-activate":
		broker, ok := s.Broker.(interface {
			Firmware(context.Context, uint32, string, *firmware.Manifest, string, io.Reader) (firmware.Snapshot, error)
		})
		if !ok {
			operationErr = firmwareFailure("broker is unavailable")
		} else {
			snapshot, err := broker.Firmware(requestCtx, connection.PeerCID(), request.Operation, request.Manifest, request.SHA256, io.LimitReader(reader, request.SizeBytes))
			operationErr = err
			if err == nil {
				response.Firmware = &snapshot
			}
		}
	case "create":
		var volume domain.Volume
		volume, operationErr = s.Broker.Create(requestCtx, connection.PeerCID(), request.SizeBytes, request.SHA256, io.LimitReader(reader, request.SizeBytes))
		if operationErr == nil {
			device := mediaDeviceFromVolume(volume)
			response.Device = &device
		}
	case "list":
		var volumes []domain.Volume
		volumes, operationErr = s.Broker.List(requestCtx, connection.PeerCID())
		if operationErr == nil {
			media := make([]mediaDevice, 0, len(volumes))
			for _, volume := range volumes {
				media = append(media, mediaDeviceFromVolume(volume))
			}
			response.Media = &media
		}
	case "insert", "eject", "destroy":
		var volume domain.Volume
		switch request.Operation {
		case "insert":
			volume, operationErr = s.Broker.Insert(requestCtx, connection.PeerCID(), request.MediaID)
		case "eject":
			volume, operationErr = s.Broker.Eject(requestCtx, connection.PeerCID(), request.MediaID)
		case "destroy":
			volume, operationErr = s.Broker.Destroy(requestCtx, connection.PeerCID(), request.MediaID)
		}
		if operationErr == nil {
			device := mediaDeviceFromVolume(volume)
			response.Device = &device
		}
	}
	if operationErr != nil {
		response.Error = safeMediaError(operationErr)
	}
	return s.respond(connection, response, operationErr)
}

func validateMediaRequest(request mediaRequest) error {
	if request.Version != mediaProtocolVersion {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC virtual media protocol version is not supported"}
	}
	if request.Manifest != nil && request.Operation != "firmware-stage" {
		return firmwareFailure("manifest is only valid for staging")
	}
	switch request.Operation {
	case "require-host-privilege", "firmware-state":
		if request.MediaID != "" || request.SizeBytes != 0 || request.SHA256 != "" {
			return firmwareFailure("state request must not include media fields")
		}
	case "firmware-activate":
		if request.MediaID != "" || request.SizeBytes != 0 || !validMediaSHA256(request.SHA256) {
			return firmwareFailure("activation requires only a SHA256 digest")
		}
	case "firmware-stage":
		if request.MediaID != "" || request.SHA256 != "" || request.Manifest == nil || request.SizeBytes != request.Manifest.Size {
			return firmwareFailure("stage request is invalid")
		}
		return request.Manifest.Validate()
	case "create":
		if request.MediaID != "" || request.SizeBytes <= 0 || request.SizeBytes > vmmedia.MaximumUploadBytes || !validMediaSHA256(request.SHA256) {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC virtual media create request is invalid"}
		}
	case "list":
		if request.MediaID != "" || request.SizeBytes != 0 || request.SHA256 != "" {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC virtual media list request must not include media fields"}
		}
	case "insert", "eject", "destroy":
		if strings.TrimSpace(request.MediaID) == "" || request.SizeBytes != 0 || request.SHA256 != "" {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC virtual media request requires only a media ID"}
		}
	default:
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC virtual media operation is not supported"}
	}
	return nil
}

func validMediaSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, character := range strings.ToLower(value) {
		if !strings.ContainsRune("0123456789abcdef", character) {
			return false
		}
	}
	return true
}

func mediaDeviceFromVolume(volume domain.Volume) mediaDevice {
	return mediaDevice{
		ID: volume.ID, SizeBytes: volume.SizeBytes, SHA256: volume.ContentSHA256,
		CreatedAt: volume.CreatedAt, Inserted: volume.AttachedMachineID != "",
	}
}

func (s *MediaService) respond(connection clientvsock.Conn, response mediaResponse, related error) error {
	if err := json.NewEncoder(connection).Encode(response); err != nil {
		writeErr := &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media response cannot be sent", Cause: err}
		if related != nil {
			return diagnostic.WithRelated(writeErr, related)
		}
		return writeErr
	}
	return related
}

func safeMediaError(err error) string {
	if structured := diagnostic.Primary(err); structured != nil && structured.Summary != "" {
		return structured.Summary
	}
	return "BMC virtual media request failed"
}

func ensureMediaHeaderEOF(decoder *json.Decoder) error {
	var extra any
	err := decoder.Decode(&extra)
	if errors.Is(err, io.EOF) {
		return nil
	}
	if err == nil {
		return errors.New("request header contains multiple JSON values")
	}
	return err
}

func mediaProtocolFailure(summary string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Cause: cause}
}

func mediaTransportError(stage string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media transport failed",
		Fields: []diagnostic.Field{{Label: "stage", Value: stage}}, Cause: cause,
	}
}

type MediaBroker struct {
	Power *PowerBroker
}

func (b *MediaBroker) Create(ctx context.Context, peerCID uint32, sizeBytes int64, sha256 string, source io.Reader) (domain.Volume, error) {
	return b.withBoundMedia(ctx, peerCID, func(service vmmedia.Service, binding domain.PowerBinding, target domain.Machine) (domain.Volume, error) {
		if target.BootIntent != nil {
			return domain.Volume{}, &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "virtual media cannot change during a target restart", Hint: "wait for the target restart to finish, then retry"}
		}
		return service.Create(ctx, binding, sizeBytes, sha256, source)
	})
}

func (b *MediaBroker) List(ctx context.Context, peerCID uint32) ([]domain.Volume, error) {
	return withBoundMediaValue(b, ctx, peerCID, func(service vmmedia.Service, binding domain.PowerBinding, _ domain.Machine) ([]domain.Volume, error) {
		return service.List(ctx, binding)
	})
}

func (b *MediaBroker) Insert(ctx context.Context, peerCID uint32, mediaID string) (domain.Volume, error) {
	return b.withBoundMedia(ctx, peerCID, func(service vmmedia.Service, binding domain.PowerBinding, _ domain.Machine) (domain.Volume, error) {
		return service.Insert(ctx, binding, mediaID)
	})
}

func (b *MediaBroker) Eject(ctx context.Context, peerCID uint32, mediaID string) (domain.Volume, error) {
	return b.withBoundMedia(ctx, peerCID, func(service vmmedia.Service, binding domain.PowerBinding, _ domain.Machine) (domain.Volume, error) {
		return service.Eject(ctx, binding, mediaID)
	})
}

func (b *MediaBroker) Destroy(ctx context.Context, peerCID uint32, mediaID string) (domain.Volume, error) {
	return b.withBoundMedia(ctx, peerCID, func(service vmmedia.Service, binding domain.PowerBinding, _ domain.Machine) (domain.Volume, error) {
		return service.Destroy(ctx, binding, mediaID)
	})
}

func (b *MediaBroker) withBoundMedia(ctx context.Context, peerCID uint32, operation func(vmmedia.Service, domain.PowerBinding, domain.Machine) (domain.Volume, error)) (domain.Volume, error) {
	return withBoundMediaValue(b, ctx, peerCID, operation)
}

func withBoundMediaValue[T any](b *MediaBroker, ctx context.Context, peerCID uint32, operation func(vmmedia.Service, domain.PowerBinding, domain.Machine) (T, error)) (_ T, returnErr error) {
	var zero T
	if b == nil || b.Power == nil {
		return zero, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media broker is unavailable"}
	}
	resolved, _, err := b.Power.resolve(ctx, peerCID)
	if err != nil {
		return zero, err
	}
	releaseTarget, err := b.Power.acquireTarget(ctx, resolved.Binding.TargetMachineID)
	if err != nil {
		return zero, err
	}
	defer releaseTarget()
	return withBoundTarget(ctx, b.Power.OpenStore, resolved, func(store *state.Store, target domain.Machine) (T, error) {
		return operation(vmmedia.NewService(store), resolved.Binding, target)
	})
}

var _ MediaRequestBroker = (*MediaBroker)(nil)
