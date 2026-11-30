// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"context"
	"errors"
	"fmt"
	"github.com/NVIDIA/vmctl/internal/compress"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmimage "github.com/NVIDIA/vmctl/internal/image"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	registrytransport "github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

type ImageTransfer interface {
	ResolveExportBundle(context.Context, string) (imageartifact.Bundle, error)
	ImportBundle(context.Context, vmimage.BundleImportRequest) (domain.Image, error)
}

type Transport interface {
	PushBundle(context.Context, name.Reference, imageartifact.Bundle, string, bool) (Metadata, error)
	PullBundle(context.Context, name.Reference, string) (imageartifact.Bundle, Metadata, error)
	Inspect(context.Context, name.Reference) (Metadata, error)
}

type TransferPhase string

const (
	TransferExporting TransferPhase = "exporting"
	TransferPushing   TransferPhase = "pushing"
	TransferPulling   TransferPhase = "pulling"
)

type TransferProgress struct {
	Phase     TransferPhase
	Target    string
	Reference string
}

type ProgressObserver func(TransferProgress)

type PushRequest struct {
	Target           string
	Reference        name.Reference
	RequireTargetTag bool
	Replace          bool
	Progress         ProgressObserver
}

type PullRequest struct {
	Reference name.Reference
	Tag       string
	Replace   bool
	Progress  ProgressObserver
}

type PullResult struct {
	Image    domain.Image
	Metadata Metadata
}

type InspectRequest struct {
	Reference name.Reference
}

type TransferService struct {
	StateDir    string
	Images      ImageTransfer
	PushTimeout time.Duration
	PullTimeout time.Duration

	newTransport func() (Transport, error)
	mkdirAll     func(string, os.FileMode) error
	mkdirTemp    func(string, string) (string, error)
	removeAll    func(string) error
}

func NewTransferService(stateDir string, images ImageTransfer, configs ...vmdconfig.VMDConfig) TransferService {
	config := vmdconfig.Default()
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		config = configs[0]
	}
	return TransferService{
		StateDir: stateDir, Images: images, PushTimeout: config.ImagePushTimeout, PullTimeout: config.ImagePullTimeout,
		newTransport: func() (Transport, error) { return defaultTransport(config.Compression) }, mkdirAll: os.MkdirAll, mkdirTemp: os.MkdirTemp,
		removeAll: os.RemoveAll,
	}
}

func defaultTransport(settings ...compress.Settings) (Transport, error) {
	store, err := DefaultCredentialStore()
	if err != nil {
		return nil, err
	}
	compression := compress.Default()
	if len(settings) > 0 {
		compression = settings[0]
	}
	return Service{Compression: compression, Keychain: StoreKeychain{Store: store, Fallback: authn.DefaultKeychain}}, nil
}

func (s TransferService) Push(ctx context.Context, request PushRequest) (_ Metadata, returnErr error) {
	if err := s.validate(request.Reference); err != nil {
		return Metadata{}, err
	}
	if request.Target == "" {
		return Metadata{}, invalidTransfer("image push target is empty")
	}
	operationContext, cancel := s.operationContext(ctx, s.PushTimeout)
	defer cancel()
	observe(request.Progress, TransferProgress{Phase: TransferExporting, Target: request.Target, Reference: request.Reference.Name()})
	bundle, err := s.Images.ResolveExportBundle(operationContext, request.Target)
	if err != nil {
		return Metadata{}, err
	}
	if request.RequireTargetTag && (bundle.Image.Tag != request.Target || !bundle.Image.Current) {
		return Metadata{}, &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "image push requires a destination for this source",
			Fields: []diagnostic.Field{{Label: "source image", Value: request.Target}, {Label: "resolved image tag", Value: bundle.Image.Tag}},
			Hint:   "provide a destination as the second argument, such as registry.example.com/team/image:tag",
		}
	}
	temporary, err := s.temporaryDirectory("push")
	if err != nil {
		return Metadata{}, err
	}
	defer func() {
		if cleanupErr := s.removeAll(temporary); cleanupErr != nil {
			cleanup := transferCleanupError(temporary, cleanupErr)
			if returnErr == nil {
				returnErr = cleanup
			} else {
				returnErr = diagnostic.WithRelated(returnErr, cleanup)
			}
		}
	}()
	transport, err := s.newTransport()
	if err != nil {
		return Metadata{}, credentialError("registry credentials could not be loaded", request.Reference.Context().RegistryStr(), err)
	}
	observe(request.Progress, TransferProgress{Phase: TransferPushing, Target: request.Target, Reference: request.Reference.Name()})
	metadata, err := action.DoValue(operationContext, "publish image to OCI registry", func() (Metadata, error) {
		return transport.PushBundle(operationContext, request.Reference, bundle, temporary, request.Replace)
	})
	if err != nil {
		return Metadata{}, operationError("image could not be pushed", request.Reference, err)
	}
	return metadata, nil
}

func (s TransferService) Pull(ctx context.Context, request PullRequest) (_ PullResult, returnErr error) {
	if err := s.validate(request.Reference); err != nil {
		return PullResult{}, err
	}
	operationContext, cancel := s.operationContext(ctx, s.PullTimeout)
	defer cancel()
	temporary, err := s.temporaryDirectory("pull")
	if err != nil {
		return PullResult{}, err
	}
	defer func() {
		if cleanupErr := s.removeAll(temporary); cleanupErr != nil {
			cleanup := transferCleanupError(temporary, cleanupErr)
			if returnErr == nil {
				returnErr = cleanup
			} else {
				returnErr = diagnostic.WithRelated(returnErr, cleanup)
			}
		}
	}()
	transport, err := s.newTransport()
	if err != nil {
		return PullResult{}, credentialError("registry credentials could not be loaded", request.Reference.Context().RegistryStr(), err)
	}
	observe(request.Progress, TransferProgress{Phase: TransferPulling, Reference: request.Reference.Name()})
	var bundle imageartifact.Bundle
	var metadata Metadata
	err = action.Do(operationContext, "download image from OCI registry", func() error {
		var pullErr error
		bundle, metadata, pullErr = transport.PullBundle(operationContext, request.Reference, temporary)
		return pullErr
	})
	if err != nil {
		return PullResult{}, operationError("image could not be pulled", request.Reference, err)
	}
	tag := request.Tag
	if tag == "" {
		tag = LocalName(request.Reference)
	}
	published, publishErr := s.Images.ImportBundle(operationContext, vmimage.BundleImportRequest{
		Bundle: bundle, SourceLabel: request.Reference.Name(), Tag: tag, Replace: request.Replace,
		ExpectedHash: metadata.VMHash, ExpectedArch: metadata.Arch,
	})
	if publishErr != nil {
		return PullResult{}, publishErr
	}
	return PullResult{Image: published, Metadata: metadata}, nil
}

func (s TransferService) Inspect(ctx context.Context, request InspectRequest) (Metadata, error) {
	if request.Reference == nil {
		return Metadata{}, invalidTransfer("registry reference is unavailable")
	}
	if s.newTransport == nil {
		return Metadata{}, invalidTransfer("registry transport is unavailable")
	}
	operationContext, cancel := s.operationContext(ctx, s.PullTimeout)
	defer cancel()
	transport, err := s.newTransport()
	if err != nil {
		return Metadata{}, credentialError("registry credentials could not be loaded", request.Reference.Context().RegistryStr(), err)
	}
	metadata, err := action.DoValue(operationContext, "inspect image in OCI registry", func() (Metadata, error) {
		return transport.Inspect(operationContext, request.Reference)
	})
	if err != nil {
		return Metadata{}, operationError("remote image could not be inspected", request.Reference, err)
	}
	return metadata, nil
}

func (s TransferService) validate(reference name.Reference) error {
	if s.StateDir == "" {
		return invalidTransfer("state directory is unavailable")
	}
	if s.Images == nil {
		return invalidTransfer("image transfer service is unavailable")
	}
	if reference == nil {
		return invalidTransfer("registry reference is unavailable")
	}
	if s.newTransport == nil || s.mkdirAll == nil || s.mkdirTemp == nil || s.removeAll == nil {
		return invalidTransfer("registry transfer dependencies are unavailable")
	}
	return nil
}

func (s TransferService) operationContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func (s TransferService) temporaryDirectory(operation string) (string, error) {
	parent := filepath.Join(s.StateDir, "tmp")
	if err := s.mkdirAll(parent, 0o700); err != nil {
		return "", temporaryError(parent, err)
	}
	directory, err := s.mkdirTemp(parent, ".registry-"+operation+"-")
	if err != nil {
		return "", temporaryError(parent, err)
	}
	return directory, nil
}

func observe(observer ProgressObserver, progress TransferProgress) {
	if observer != nil {
		observer(progress)
	}
}

func invalidTransfer(problem string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "registry transfer service is unavailable",
		Fields: []diagnostic.Field{{Label: "problem", Value: problem}},
	}
}

func temporaryError(path string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "temporary registry transfer storage is unavailable",
		Fields: []diagnostic.Field{{Label: "expected path", Value: path}},
		Hint:   "verify the state directory permissions and available space", Cause: cause,
	}
}

func transferCleanupError(path string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "temporary registry transfer storage could not be removed",
		Fields: []diagnostic.Field{{Label: "expected path", Value: path}, {Label: "transfer state", Value: "the registry or local image operation may have completed"}},
		Hint:   "inspect the reported transfer result before retrying", Cause: cause,
	}
}

func operationError(summary string, reference name.Reference, cause error) error {
	code, hint := registryFailurePresentation(reference, cause)
	fields := []diagnostic.Field{{Label: "remote reference", Value: reference.Name()}}
	fields = append(fields, registryResponseFields(cause)...)
	var conflict *TagConflictError
	if errors.As(cause, &conflict) {
		code, hint = diagnostic.CodeConflict, "retry with '--replace' to move the existing remote tag"
		fields = append(fields,
			diagnostic.Field{Label: "existing manifest", Value: conflict.Existing},
			diagnostic.Field{Label: "requested manifest", Value: conflict.Wanted})
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: fields, Hint: hint, Cause: cause}
}

func registryFailurePresentation(reference name.Reference, cause error) (diagnostic.Code, string) {
	switch {
	case IsUnauthorized(cause):
		return diagnostic.CodePermission, fmt.Sprintf("run 'vm image login %s' with credentials authorized for this repository", reference.Context().RegistryStr())
	case IsNotFound(cause):
		return diagnostic.CodeNotFound, "verify the repository, tag, or digest and retry"
	case errors.Is(cause, context.DeadlineExceeded):
		return diagnostic.CodeTimeout, "verify registry reachability and retry"
	}

	var response *registrytransport.Error
	if !errors.As(cause, &response) {
		// No safe, specific remediation is known. Leaving the hint empty makes
		// the diagnostic renderer include the wrapped system error.
		return diagnostic.CodeUnavailable, ""
	}

	switch {
	case response.StatusCode == http.StatusTooManyRequests || registryResponseHasCode(response, registrytransport.TooManyRequestsErrorCode):
		return diagnostic.CodeUnavailable, "wait for the registry rate limit to reset and retry"
	case response.StatusCode == http.StatusRequestTimeout || response.StatusCode == http.StatusGatewayTimeout:
		return diagnostic.CodeTimeout, "verify registry reachability and retry"
	case response.StatusCode >= http.StatusInternalServerError || registryResponseHasCode(response, registrytransport.UnavailableErrorCode):
		return diagnostic.CodeUnavailable, "retry after the registry service recovers"
	case response.StatusCode == http.StatusRequestEntityTooLarge || registryResponseHasCode(response, registrytransport.SizeInvalidErrorCode):
		return diagnostic.CodeInvalidInput, "verify the registry image and layer size limits"
	case registryResponseHasCode(response,
		registrytransport.NameInvalidErrorCode,
		registrytransport.TagInvalidErrorCode,
	):
		return diagnostic.CodeInvalidInput, "verify the remote repository and tag and retry"
	case response.StatusCode == http.StatusUnsupportedMediaType || response.StatusCode == http.StatusNotImplemented || registryResponseHasCode(response, registrytransport.UnsupportedErrorCode):
		return diagnostic.CodeUnavailable, "verify the registry supports OCI image manifests"
	case registryResponseHasCode(response,
		registrytransport.BlobUploadInvalidErrorCode,
		registrytransport.DigestInvalidErrorCode,
		registrytransport.ManifestBlobUnknownErrorCode,
		registrytransport.ManifestInvalidErrorCode,
		registrytransport.ManifestUnverifiedErrorCode,
	):
		return diagnostic.CodeCorrupt, "rebuild the local image and verify the registry accepts OCI image manifests"
	}

	// The HTTP status and registry error codes are rendered as structured
	// context. With no trustworthy remediation, also retain the wrapped error
	// in the human-readable diagnostic.
	return diagnostic.CodeUnavailable, ""
}

func registryResponseFields(cause error) []diagnostic.Field {
	var response *registrytransport.Error
	if !errors.As(cause, &response) {
		return nil
	}
	fields := make([]diagnostic.Field, 0, 2)
	if response.StatusCode != 0 {
		status := fmt.Sprintf("HTTP %d", response.StatusCode)
		if text := http.StatusText(response.StatusCode); text != "" {
			status += " " + text
		}
		fields = append(fields, diagnostic.Field{Label: "registry response", Value: status})
	}
	codes := registryResponseCodes(response)
	if len(codes) != 0 {
		fields = append(fields, diagnostic.Field{Label: "registry error codes", Value: strings.Join(codes, ", ")})
	}
	return fields
}

func registryResponseCodes(response *registrytransport.Error) []string {
	seen := make(map[registrytransport.ErrorCode]struct{}, len(response.Errors))
	codes := make([]string, 0, len(response.Errors))
	for _, registryError := range response.Errors {
		if registryError.Code == "" {
			continue
		}
		if _, exists := seen[registryError.Code]; exists {
			continue
		}
		seen[registryError.Code] = struct{}{}
		codes = append(codes, string(registryError.Code))
	}
	return codes
}

func registryResponseHasCode(response *registrytransport.Error, codes ...registrytransport.ErrorCode) bool {
	for _, registryError := range response.Errors {
		for _, code := range codes {
			if registryError.Code == code {
				return true
			}
		}
	}
	return false
}
