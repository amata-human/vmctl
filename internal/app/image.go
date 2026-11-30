// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"strings"
	"sync"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	vmimage "github.com/NVIDIA/vmctl/internal/image"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
	"github.com/google/go-containerregistry/pkg/name"
)

type CaptureImageRequest = vmimage.CaptureRequest
type CaptureImage func(context.Context, CaptureImageRequest) (ImageResponse, error)

type BuildImage func(context.Context, BuildImageRequest) (ImageResponse, error)
type TagImage func(context.Context, TagImageRequest) (ImageResponse, error)
type ListImages func(context.Context, ListImagesRequest) (ListImagesResponse, error)
type ListImageLayers func(context.Context, ImageTargetRequest) (ListImagesResponse, error)
type DeleteImages func(context.Context, DeleteImagesRequest) (ListImagesResponse, error)
type PruneImages func(context.Context, PruneImagesRequest) (ListImagesResponse, error)
type ExportImage func(context.Context, ExportImageRequest) (ExportImageResponse, error)
type ImportImage func(context.Context, ImportImageRequest) (ImageResponse, error)
type LoginImageRegistry func(context.Context, LoginImageRegistryRequest) (RegistryResponse, error)
type LogoutImageRegistry func(context.Context, LogoutImageRegistryRequest) (RegistryResponse, error)
type PushImage func(context.Context, PushImageRequest) (PushImageResponse, error)
type PullImage func(context.Context, PullImageRequest) (PullImageResponse, error)
type InspectImage func(context.Context, InspectImageRequest) (InspectImageResponse, error)

type BuildResolvedImage func(context.Context, vmimage.BuildRequest) (domain.Image, error)
type TagResolvedImage func(context.Context, vmimage.TagRequest) (domain.Image, error)
type ListResolvedImages func(context.Context) ([]domain.Image, error)
type ResolveImage func(context.Context, string) (domain.Image, error)
type ResolveImageChain func(context.Context, domain.Image) ([]domain.Image, error)
type DeleteResolvedImages func(context.Context, vmimage.DeletionRequest) ([]domain.Image, error)
type PruneResolvedImages func(context.Context) ([]domain.Image, error)
type ExportResolvedImage func(context.Context, vmimage.ExportRequest) (vmimage.ExportResult, error)
type ImportResolvedImage func(context.Context, vmimage.ImportRequest) (domain.Image, error)
type LoginResolvedImageRegistry func(context.Context, ociregistry.LoginRequest) (string, error)
type LogoutResolvedImageRegistry func(context.Context, string) (string, error)
type PushResolvedImage func(context.Context, ociregistry.PushRequest) (ociregistry.Metadata, error)
type PullResolvedImage func(context.Context, ociregistry.PullRequest) (ociregistry.PullResult, error)
type InspectResolvedImage func(context.Context, ociregistry.InspectRequest) (ociregistry.Metadata, error)

type ImageService struct {
	Capture CaptureImage
	Build   BuildImage
	Tag     TagImage
	List    ListImages
	Layers  ListImageLayers
	Delete  DeleteImages
	Prune   PruneImages
	Export  ExportImage
	Import  ImportImage
	Login   LoginImageRegistry
	Logout  LogoutImageRegistry
	Push    PushImage
	Pull    PullImage
	Inspect InspectImage
}

type ImageServiceConfig struct {
	VMDConfig       vmdconfig.VMDConfig
	CaptureResolved func(context.Context, vmimage.CaptureRequest) (domain.Image, error)
	BuildResolved   BuildResolvedImage
	TagResolved     TagResolvedImage
	ListResolved    ListResolvedImages
	Resolve         ResolveImage
	ResolveChain    ResolveImageChain
	DeleteResolved  DeleteResolvedImages
	PruneResolved   PruneResolvedImages
	ExportResolved  ExportResolvedImage
	ImportResolved  ImportResolvedImage
	LoginResolved   LoginResolvedImageRegistry
	LogoutResolved  LogoutResolvedImageRegistry
	PushResolved    PushResolvedImage
	PullResolved    PullResolvedImage
	InspectResolved InspectResolvedImage
	Emit            EmitEvent
}

type BuildImageRequest struct {
	Tag       string
	Directory string
	Parent    string
	Arguments map[string]string
	NoCache   bool
}

type TagImageRequest struct {
	Source string
	Target string
}

type ListImagesRequest struct{}
type PruneImagesRequest struct{}

type ImageTargetRequest struct {
	Target string
}

type DeleteImagesRequest struct {
	Targets []string
	Force   bool
}

type ExportImageRequest struct {
	Target      string
	Destination string
	Output      io.Writer
	Flatten     bool
}

type ImportImageRequest struct {
	SourcePath string
	Input      io.Reader
	Tag        string
	Replace    bool
}

type LoginImageRegistryRequest struct {
	Registry string
	Username string
	Secret   io.Reader
}

type LogoutImageRegistryRequest struct {
	Registry string
}

type PushImageRequest struct {
	Target           string
	Reference        name.Reference
	RequireTargetTag bool
	Replace          bool
}

type PullImageRequest struct {
	Reference name.Reference
	Tag       string
	Replace   bool
}

type InspectImageRequest struct {
	Target string
	Remote bool
}

type ImageResponse struct {
	Image domain.Image
}

type ListImagesResponse struct {
	Images []domain.Image
}

type ExportImageResponse struct {
	Image    domain.Image
	Streamed bool
}

type RegistryResponse struct {
	Registry string
}

type PushImageResponse struct {
	Metadata ociregistry.Metadata
}

type PullImageResponse struct {
	Image    domain.Image
	Metadata ociregistry.Metadata
}

type InspectImageResponse struct {
	Local  *domain.Image
	Remote *ociregistry.Metadata
}

func NewImageService(config ImageServiceConfig) ImageService {
	config.VMDConfig = normalizedVMDConfig(config.VMDConfig)
	service := imageApplication{config: config}
	return ImageService{
		Capture: service.capture, Build: service.build, Tag: service.tag, List: service.list, Layers: service.layers,
		Delete: service.delete, Prune: service.prune,
		Export: service.export, Import: service.importImage,
		Login: service.login, Logout: service.logout, Push: service.push, Pull: service.pull, Inspect: service.inspect,
	}
}

type imageApplication struct {
	config ImageServiceConfig
}

func (s imageApplication) build(ctx context.Context, request BuildImageRequest) (ImageResponse, error) {
	if s.config.BuildResolved == nil {
		return ImageResponse{}, unavailableImageOperation("build")
	}
	operationCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.ImageBuildTimeout)
	defer cancel()
	image, err := s.config.BuildResolved(operationCtx, vmimage.BuildRequest{
		Tag: request.Tag, Directory: request.Directory, Parent: request.Parent, Arguments: request.Arguments, NoCache: request.NoCache,
	})
	if err != nil {
		return ImageResponse{}, err
	}
	return ImageResponse{Image: image}, nil
}

func (s imageApplication) tag(ctx context.Context, request TagImageRequest) (ImageResponse, error) {
	if s.config.TagResolved == nil {
		return ImageResponse{}, unavailableImageOperation("tag")
	}
	image, err := s.config.TagResolved(ctx, vmimage.TagRequest{Source: request.Source, Target: request.Target})
	return ImageResponse{Image: image}, err
}

func (s imageApplication) list(ctx context.Context, _ ListImagesRequest) (ListImagesResponse, error) {
	if s.config.ListResolved == nil {
		return ListImagesResponse{}, unavailableImageOperation("list")
	}
	images, err := s.config.ListResolved(ctx)
	return ListImagesResponse{Images: images}, err
}

func (s imageApplication) layers(ctx context.Context, request ImageTargetRequest) (ListImagesResponse, error) {
	if s.config.Resolve == nil || s.config.ResolveChain == nil {
		return ListImagesResponse{}, unavailableImageOperation("layers")
	}
	image, err := s.config.Resolve(ctx, request.Target)
	if err != nil {
		return ListImagesResponse{}, err
	}
	chain, err := s.config.ResolveChain(ctx, image)
	return ListImagesResponse{Images: chain}, err
}

func (s imageApplication) delete(ctx context.Context, request DeleteImagesRequest) (ListImagesResponse, error) {
	response := ListImagesResponse{Images: make([]domain.Image, 0)}
	if s.config.DeleteResolved == nil {
		return response, unavailableImageOperation("delete")
	}
	for _, target := range request.Targets {
		images, err := s.config.DeleteResolved(ctx, vmimage.DeletionRequest{Target: target, Force: request.Force})
		response.Images = append(response.Images, images...)
		if err != nil {
			return response, err
		}
	}
	return response, nil
}

func (s imageApplication) prune(ctx context.Context, _ PruneImagesRequest) (ListImagesResponse, error) {
	if s.config.PruneResolved == nil {
		return ListImagesResponse{}, unavailableImageOperation("prune")
	}
	images, err := s.config.PruneResolved(ctx)
	return ListImagesResponse{Images: images}, err
}

func (s imageApplication) export(ctx context.Context, request ExportImageRequest) (ExportImageResponse, error) {
	if s.config.ExportResolved == nil {
		return ExportImageResponse{}, unavailableImageOperation("export")
	}
	operationCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.ImagePackTimeout)
	defer cancel()
	result, err := s.config.ExportResolved(operationCtx, vmimage.ExportRequest{Target: request.Target, Destination: request.Destination, Output: request.Output, Flatten: request.Flatten})
	if err != nil {
		return ExportImageResponse{}, err
	}
	return ExportImageResponse{Image: result.Image, Streamed: result.Streamed}, nil
}

func (s imageApplication) importImage(ctx context.Context, request ImportImageRequest) (ImageResponse, error) {
	if s.config.ImportResolved == nil {
		return ImageResponse{}, unavailableImageOperation("import")
	}
	operationCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.ImageUnpackTimeout)
	defer cancel()
	image, err := s.config.ImportResolved(operationCtx, vmimage.ImportRequest{SourcePath: request.SourcePath, Input: request.Input, Tag: request.Tag, Replace: request.Replace})
	if err != nil {
		return ImageResponse{}, err
	}
	return ImageResponse{Image: image}, nil
}

func (s imageApplication) login(ctx context.Context, request LoginImageRegistryRequest) (RegistryResponse, error) {
	if s.config.LoginResolved == nil {
		return RegistryResponse{}, unavailableImageOperation("registry login")
	}
	registry, err := s.config.LoginResolved(ctx, ociregistry.LoginRequest{Registry: request.Registry, Username: request.Username, Secret: request.Secret})
	return RegistryResponse{Registry: registry}, err
}

func (s imageApplication) logout(ctx context.Context, request LogoutImageRegistryRequest) (RegistryResponse, error) {
	if s.config.LogoutResolved == nil {
		return RegistryResponse{}, unavailableImageOperation("registry logout")
	}
	registry, err := s.config.LogoutResolved(ctx, request.Registry)
	return RegistryResponse{Registry: registry}, err
}

func (s imageApplication) push(ctx context.Context, request PushImageRequest) (PushImageResponse, error) {
	if s.config.PushResolved == nil {
		return PushImageResponse{}, unavailableImageOperation("push")
	}
	operationCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.ImagePushTimeout)
	defer cancel()
	progress := newImageProgress(operationCtx, cancel, s.config.Emit)
	metadata, operationErr := s.config.PushResolved(operationCtx, ociregistry.PushRequest{
		Target: request.Target, Reference: request.Reference, RequireTargetTag: request.RequireTargetTag, Replace: request.Replace, Progress: progress.observe,
	})
	return PushImageResponse{Metadata: metadata}, progress.result(operationErr)
}

func (s imageApplication) pull(ctx context.Context, request PullImageRequest) (PullImageResponse, error) {
	if s.config.PullResolved == nil {
		return PullImageResponse{}, unavailableImageOperation("pull")
	}
	operationCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.ImagePullTimeout)
	defer cancel()
	progress := newImageProgress(operationCtx, cancel, s.config.Emit)
	result, operationErr := s.config.PullResolved(operationCtx, ociregistry.PullRequest{
		Reference: request.Reference, Tag: request.Tag, Replace: request.Replace, Progress: progress.observe,
	})
	return PullImageResponse{Image: result.Image, Metadata: result.Metadata}, progress.result(operationErr)
}

func (s imageApplication) inspect(ctx context.Context, request InspectImageRequest) (InspectImageResponse, error) {
	var localErr error
	if !request.Remote {
		if s.config.Resolve == nil {
			return InspectImageResponse{}, unavailableImageOperation("local inspect")
		}
		var image domain.Image
		image, localErr = s.config.Resolve(ctx, request.Target)
		if localErr == nil {
			return InspectImageResponse{Local: &image}, nil
		}
		if !diagnostic.IsPrimary(localErr, identifier.ErrNotFound) || isLocalImageHash(request.Target) {
			return InspectImageResponse{}, localErr
		}
	}
	reference, err := ociregistry.ParseReferenceWithDefaultRegistry(request.Target, false, s.config.VMDConfig.DefaultImageRegistry)
	if err != nil {
		if localErr != nil && errors.Is(err, ociregistry.ErrRegistryRequired) {
			return InspectImageResponse{}, localErr
		}
		return InspectImageResponse{}, ociregistry.InvalidReferenceError("vm image inspect", request.Target, err)
	}
	if s.config.InspectResolved == nil {
		return InspectImageResponse{}, unavailableImageOperation("remote inspect")
	}
	operationCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.ImagePullTimeout)
	defer cancel()
	metadata, err := s.config.InspectResolved(operationCtx, ociregistry.InspectRequest{Reference: reference})
	if err != nil {
		return InspectImageResponse{}, err
	}
	return InspectImageResponse{Remote: &metadata}, nil
}

func isLocalImageHash(target string) bool {
	hash, prefixed := strings.CutPrefix(strings.ToLower(target), "sha256:")
	if len(hash) == 0 || len(hash) > sha256.Size*2 || (!prefixed && len(hash) != sha256.Size*2) {
		return false
	}
	return strings.Trim(hash, "0123456789abcdef") == ""
}

type imageProgress struct {
	ctx    context.Context
	cancel context.CancelFunc
	emit   EmitEvent
	mu     sync.Mutex
	err    error
}

func newImageProgress(ctx context.Context, cancel context.CancelFunc, emit EmitEvent) *imageProgress {
	return &imageProgress{ctx: ctx, cancel: cancel, emit: emit}
}

func (p *imageProgress) observe(progress ociregistry.TransferProgress) {
	if p.emit == nil {
		return
	}
	kind := EventImagePulling
	if progress.Phase == ociregistry.TransferExporting {
		kind = EventImageExporting
	} else if progress.Phase == ociregistry.TransferPushing {
		kind = EventImagePushing
	}
	if err := p.emit(p.ctx, Event{Kind: kind, Target: progress.Target, Reference: progress.Reference}); err != nil {
		p.mu.Lock()
		if p.err == nil {
			p.err = err
			p.cancel()
		}
		p.mu.Unlock()
	}
}

func (p *imageProgress) result(operationErr error) error {
	p.mu.Lock()
	emitErr := p.err
	p.mu.Unlock()
	if operationErr != nil && emitErr != nil {
		return diagnostic.WithRelated(operationErr, emitErr)
	}
	if operationErr != nil {
		return operationErr
	}
	return emitErr
}

func unavailableImageOperation(operation string) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "image operation is unavailable", Fields: []diagnostic.Field{{Label: "operation", Value: operation}}}
}

func (s imageApplication) capture(ctx context.Context, request CaptureImageRequest) (ImageResponse, error) {
	if s.config.CaptureResolved == nil {
		return ImageResponse{}, unavailableImageOperation("capture")
	}
	operationCtx, cancel := context.WithTimeout(ctx, s.config.VMDConfig.ImageBuildTimeout)
	defer cancel()
	image, err := s.config.CaptureResolved(operationCtx, request)
	return ImageResponse{Image: image}, err
}
