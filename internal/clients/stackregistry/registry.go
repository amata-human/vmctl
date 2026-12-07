// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package stackregistry transfers frozen stack bundles as OCI artifacts.
package stackregistry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"

	"github.com/NVIDIA/vmctl/internal/compress"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/registrychunk"
	"github.com/NVIDIA/vmctl/internal/stackbundle"
	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"golang.org/x/sys/unix"
)

const (
	artifactType                       = "application/vnd.nvidia.vmctl.stack.checkpoint.v1"
	configType         types.MediaType = artifactType + "+json"
	layerType          types.MediaType = "application/vnd.nvidia.vmctl.stack.chunk.v1+" + compress.Format
	legacyLayerType    types.MediaType = "application/vnd.nvidia.vmctl.stack.chunk.v1+" + compress.LegacyFormat
	protectedLayerType types.MediaType = "application/vnd.nvidia.vmctl.stack.protected.v1+age"
	maxMetadata                        = 1 << 20
	maxConfig                          = 16 << 20
)

type Client struct {
	Compression compress.Settings
	Keychain    authn.Keychain
	Transport   http.RoundTripper
	rangeSize   int64
}

func (c Client) options(ctx context.Context) []remote.Option {
	opts := []remote.Option{remote.WithContext(ctx), remote.WithJobs(1)}
	if c.Keychain != nil {
		opts = append(opts, remote.WithAuthFromKeychain(c.Keychain))
	}
	if c.Transport != nil {
		opts = append(opts, remote.WithTransport(c.Transport))
	}
	return opts
}

func failure(operation string, ref name.Reference, cause error) error {
	if d := diagnostic.Primary(cause); d != nil {
		var requestErr *url.Error
		if !errors.As(cause, &requestErr) {
			return cause
		}
		// Preserve a range diagnostic that already classified this request.
		// A URL error wrapping an inner diagnostic still needs redaction.
		var classified *url.Error
		if d.CauseSensitive && errors.As(d.Cause, &classified) && classified == requestErr {
			return diagnostic.WithRelated(d, cause)
		}
	}
	return registryFailure(operation, ref, cause)
}

func registryFailure(operation string, ref name.Reference, cause error) *diagnostic.Error {
	code := diagnostic.CodeUnavailable
	hint := ""
	fields := []diagnostic.Field{{Label: "reference", Value: ref.Name()}}
	var requestErr *url.Error
	if errors.As(cause, &requestErr) {
		hint = "check registry connectivity and retry"
		if detail := requestErrorDetail(requestErr.Err); detail != "" {
			fields = append(fields, diagnostic.Field{Label: "system error", Value: detail})
		}
	}
	var response *transport.Error
	if errors.As(cause, &response) {
		hint = "check registry connectivity and retry"
		switch response.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			code = diagnostic.CodePermission
			hint = "run 'vm image login' for this registry and check repository permissions"
		case http.StatusNotFound:
			code = diagnostic.CodeNotFound
			hint = "check the stack repository, tag, or digest"
		}
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		code = diagnostic.CodeTimeout
	}
	return &diagnostic.Error{Code: code, Summary: "stack bundle " + operation + " failed", Fields: fields, Hint: hint, Cause: cause, CauseSensitive: response != nil || requestErr != nil}
}

// Chunks are ordered by their bundle-relative paths. The config retains the
// machine/device maps, checksums and sizes; identical chunks share OCI blobs.
func chunks(b stackbundle.Bundle) ([]stackbundle.File, error) {
	if b.Protection != nil {
		if err := b.ValidateProtection(); err != nil {
			return nil, err
		}
		return []stackbundle.File{b.Protection.Payload}, nil
	}
	if b.SSHKey != nil || b.Stack.SSHKeyID != "" {
		return nil, errors.New("stack SSH keys require a protected snapshot")
	}
	var files []stackbundle.File
	if b.StackYAML != nil {
		files = append(files, *b.StackYAML)
	}
	for _, m := range b.Machines {
		for _, f := range m.Files {
			files = append(files, f)
		}
	}
	for _, d := range b.Devices {
		for _, f := range d.Files {
			files = append(files, f)
		}
	}
	for _, media := range b.Media {
		files = append(files, media.File)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	for i, f := range files {
		h, err := hex.DecodeString(f.SHA256)
		if !filepath.IsLocal(f.Path) || filepath.Clean(f.Path) != f.Path || f.Path == "bundle.json" || f.Size < 0 || err != nil || len(h) != sha256.Size || (i > 0 && files[i-1].Path == f.Path) {
			return nil, fmt.Errorf("invalid or duplicate bundle chunk %q", f.Path)
		}
	}
	return files, nil
}

type checkpointImage struct {
	v1.Image
	config   []byte
	artifact string
}

func (i checkpointImage) RawConfigFile() ([]byte, error) { return i.config, nil }
func digest(data []byte) v1.Hash {
	sum := sha256.Sum256(data)
	return v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(sum[:])}
}
func (i checkpointImage) ConfigName() (v1.Hash, error) { return digest(i.config), nil }
func (i checkpointImage) Manifest() (*v1.Manifest, error) {
	m, err := i.Image.Manifest()
	if err != nil {
		return nil, err
	}
	m = m.DeepCopy()
	m.Config = v1.Descriptor{MediaType: configType, Digest: digest(i.config), Size: int64(len(i.config))}
	m.ArtifactType = artifactType
	if i.artifact != "" {
		m.ArtifactType = i.artifact
		m.Config.MediaType = types.MediaType(i.artifact + "+json")
	}
	return m, nil
}
func (i checkpointImage) RawManifest() ([]byte, error) {
	m, err := i.Manifest()
	if err != nil {
		return nil, err
	}
	return json.Marshal(m)
}
func (i checkpointImage) Digest() (v1.Hash, error) {
	data, err := i.RawManifest()
	return digest(data), err
}
func (i checkpointImage) Size() (int64, error) {
	data, err := i.RawManifest()
	return int64(len(data)), err
}

type fileLayer struct {
	offset     int64
	section    bool
	raw        bool
	path       string
	hash, diff v1.Hash
	size       int64
}

func (l fileLayer) Digest() (v1.Hash, error) { return l.hash, nil }
func (l fileLayer) DiffID() (v1.Hash, error) { return l.diff, nil }
func (l fileLayer) Size() (int64, error)     { return l.size, nil }
func (l fileLayer) MediaType() (types.MediaType, error) {
	if l.raw {
		return protectedLayerType, nil
	}
	return layerType, nil
}
func (l fileLayer) Compressed() (io.ReadCloser, error) {
	f, err := os.Open(l.path)
	if err != nil {
		return nil, err
	}
	if l.section {
		return &sectionReadCloser{Reader: io.NewSectionReader(f, l.offset, l.size), Closer: f}, nil
	}
	return f, nil
}
func (l fileLayer) Uncompressed() (io.ReadCloser, error) {
	if l.raw {
		return l.Compressed()
	}
	f, err := os.Open(l.path)
	if err != nil {
		return nil, err
	}
	z, err := compress.NewReader(f, compress.Format)
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return &compressedFile{ReadCloser: z, file: f}, nil
}

type compressedFile struct {
	io.ReadCloser
	file *os.File
}

func (f *compressedFile) Close() error { return errors.Join(f.ReadCloser.Close(), f.file.Close()) }

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

func compressChunk(ctx context.Context, root *os.Root, chunk stackbundle.File, path string, settings ...compress.Settings) (_ v1.Layer, resultErr error) {
	in, err := root.Open(chunk.Path)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, in.Close()) }()
	info, err := in.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("chunk %q is not a regular file", chunk.Path)
	}
	outputRoot, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, outputRoot.Close()) }()
	out, err := outputRoot.OpenFile(filepath.Base(path), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, out.Close()) }()
	compressedHash, plainHash := sha256.New(), sha256.New()
	z, err := compress.NewWriter(io.MultiWriter(out, compressedHash), settings...)
	if err != nil {
		return nil, err
	}
	n, copyErr := io.Copy(z, io.TeeReader(contextReader{ctx, in}, plainHash))
	if err := errors.Join(copyErr, z.Close()); err != nil {
		return nil, err
	}
	if n != chunk.Size || hex.EncodeToString(plainHash.Sum(nil)) != chunk.SHA256 {
		return nil, fmt.Errorf("chunk changed during upload preparation: %s", chunk.Path)
	}
	info, err = out.Stat()
	if err != nil {
		return nil, err
	}
	return fileLayer{path: path, hash: v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(compressedHash.Sum(nil))}, diff: v1.Hash{Algorithm: "sha256", Hex: chunk.SHA256}, size: info.Size()}, nil
}

// Push validates and compresses chunks to private temporary files. Uploads do
// not buffer RAM or disk snapshots in memory and never freeze a running stack.
func (c Client) Push(ctx context.Context, ref name.Reference, directory string, replace bool) (string, error) {
	return c.push(ctx, ref, directory, replace, registrychunk.PayloadSize)
}

func (c Client) push(ctx context.Context, ref name.Reference, directory string, replace bool, chunkSize int64) (_ string, resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = failure("push", ref, resultErr)
		}
	}()
	if _, ok := ref.(name.Tag); !ok {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack bundle push requires a tag"}
	}
	b, err := stackbundle.Read(ctx, directory)
	if err != nil {
		return "", err
	}
	config, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	if len(config) > maxConfig {
		return "", fmt.Errorf("bundle metadata exceeds %d bytes: got %d", maxConfig, len(config))
	}
	files, err := chunks(b)
	if err != nil {
		return "", err
	}
	staging, err := os.MkdirTemp("", "vm-stack-push-")
	if err != nil {
		return "", err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(staging)) }()
	root, err := os.OpenRoot(directory)
	if err != nil {
		return "", err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	var layers []v1.Layer
	layout := &chunkTransport{ChunkSize: chunkSize}
	split := false
	for index, f := range files {
		var layer v1.Layer
		var err error
		if b.Protection != nil {
			// Ciphertext is already compressed and authenticated; do not recompress it.
			layer, err = stageProtected(ctx, root, f, filepath.Join(staging, fmt.Sprint(index)))
		} else {
			layer, err = compressChunk(ctx, root, f, filepath.Join(staging, fmt.Sprint(index)), c.Compression)
		}
		if err != nil {
			return "", err
		}
		encoded, ok := layer.(fileLayer)
		if !ok {
			return "", fmt.Errorf("snapshot staging did not produce a file layer")
		}
		parts, err := splitLayer(ctx, encoded, chunkSize)
		if err != nil {
			return "", err
		}
		if len(layers) > registrychunk.MaximumBlobs-len(parts) {
			return "", fmt.Errorf("stack artifact requires too many physical blobs")
		}
		split = split || len(parts) > 1
		layout.EncodedSizes = append(layout.EncodedSizes, encoded.size)
		layers = append(layers, parts...)
	}
	base, err := mutate.AppendLayers(empty.Image, layers...)
	if err != nil {
		return "", err
	}
	img := checkpointImage{Image: mutate.MediaType(base, types.OCIManifestSchema1), config: config}
	if split {
		img.artifact = chunkedArtifactType
		img.config, err = json.Marshal(registryConfig{Bundle: b, Transport: layout})
		if err != nil {
			return "", err
		}
		if len(img.config) > maxConfig {
			return "", fmt.Errorf("bundle metadata exceeds %d bytes: got %d", maxConfig, len(img.config))
		}
	}
	raw, err := img.RawManifest()
	if err != nil {
		return "", err
	}
	if len(raw) > maxMetadata {
		return "", fmt.Errorf("OCI manifest exceeds %d bytes", maxMetadata)
	}
	h := digest(raw)
	existing, err := remote.Get(ref, c.options(ctx)...)
	if err == nil {
		if existing.Digest == h {
			return h.String(), nil
		}
		if !replace {
			return "", &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack bundle tag already refers to different content", Fields: []diagnostic.Field{{Label: "reference", Value: ref.Name()}}, Hint: "choose another tag or use --replace"}
		}
	} else {
		var response *transport.Error
		if !errors.As(err, &response) || response.StatusCode != http.StatusNotFound {
			return "", err
		}
	}
	if err := remote.Write(ref, img, c.options(ctx)...); err != nil {
		return "", err
	}
	return h.String(), nil
}

func copyChunk(ctx context.Context, layer v1.Layer, compressed io.ReadCloser, chunk stackbundle.File, dst io.Writer) (resultErr error) {
	defer func() { resultErr = errors.Join(resultErr, compressed.Close()) }()
	var z io.Reader = compressed
	media, err := layer.MediaType()
	if err != nil {
		return err
	}
	if media != protectedLayerType {
		format := compress.Format
		if media == legacyLayerType {
			format = compress.LegacyFormat
		}
		gz, err := compress.NewReader(compressed, format)
		if err != nil {
			return err
		}
		defer func() { resultErr = errors.Join(resultErr, gz.Close()) }()
		z = gz
	}
	n, err := io.Copy(dst, io.LimitReader(contextReader{ctx, z}, chunk.Size))
	if err != nil {
		return err
	}
	if n != chunk.Size {
		return fmt.Errorf("bundle chunk %s truncated: expected %d bytes, received %d: %w", chunk.Path, chunk.Size, n, io.ErrUnexpectedEOF)
	}
	extra, err := io.Copy(io.Discard, io.LimitReader(contextReader{ctx, z}, 1))
	if err != nil {
		return err
	}
	if extra != 0 {
		return fmt.Errorf("bundle chunk %s exceeds %d bytes", chunk.Path, chunk.Size)
	}
	return nil
}

func (c Client) extract(ctx context.Context, layer v1.Layer, chunk stackbundle.File, directory string, legacyBlob *name.Digest) (resultErr error) {
	outputRoot, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, outputRoot.Close()) }()
	if err := outputRoot.MkdirAll(filepath.Dir(chunk.Path), 0700); err != nil {
		return err
	}
	out, err := outputRoot.OpenFile(chunk.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, out.Close()) }()
	h := sha256.New()
	dst := io.MultiWriter(out, h)
	body, err := layer.Compressed()
	if err == nil {
		err = copyChunk(ctx, layer, body, chunk, dst)
	} else if legacyBlob != nil && chunk.Size > c.blobRangeSize() && blobGETRejected(err, *legacyBlob) {
		err = c.copyBlobRanges(ctx, *legacyBlob, chunk.Size, dst)
	}
	if err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != chunk.SHA256 {
		return fmt.Errorf("bundle chunk checksum does not match for %s: expected %s, received %s", chunk.Path, chunk.SHA256, got)
	}
	return out.Sync()
}

// Pull resolves a tag once, verifies every chunk, then publishes a new private
// directory. It never replaces an existing bundle or creates VM resources.
func (c Client) Pull(ctx context.Context, ref name.Reference, directory string) (_ string, resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = failure("pull", ref, resultErr)
		}
	}()
	if _, err := os.Lstat(directory); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return "", err
		}
		return "", &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "stack bundle destination already exists", Fields: []diagnostic.Field{{Label: "destination", Value: directory}}}
	}
	desc, err := remote.Get(ref, c.options(ctx)...)
	if err != nil {
		return "", err
	}
	if len(desc.Manifest) > maxMetadata || desc.MediaType != types.OCIManifestSchema1 {
		return "", fmt.Errorf("unsupported stack artifact manifest")
	}
	img, err := remote.Image(ref.Context().Digest(desc.Digest.String()), c.options(ctx)...)
	if err != nil {
		return "", err
	}
	m, err := img.Manifest()
	if err != nil {
		return "", err
	}
	if (m.ArtifactType != artifactType && m.ArtifactType != chunkedArtifactType) || m.Config.MediaType != types.MediaType(m.ArtifactType+"+json") || m.Config.Size < 0 || m.Config.Size > maxConfig || len(m.Config.URLs) != 0 {
		return "", fmt.Errorf("unsupported stack artifact config")
	}
	config, err := img.RawConfigFile()
	if err != nil {
		return "", err
	}
	if int64(len(config)) != m.Config.Size || digest(config) != m.Config.Digest {
		return "", fmt.Errorf("stack artifact config checksum or size does not match")
	}
	var envelope registryConfig
	if err := json.Unmarshal(config, &envelope); err != nil {
		return "", fmt.Errorf("invalid stack artifact config: %w", err)
	}
	b := envelope.Bundle
	if (m.ArtifactType == chunkedArtifactType) != (envelope.Transport != nil) {
		return "", fmt.Errorf("stack artifact transport metadata does not match its version")
	}
	files, err := chunks(b)
	if err != nil {
		return "", err
	}
	if !stackbundle.SupportsVersion(b.Version) || (b.Protection == nil && len(b.Machines) == 0) {
		return "", fmt.Errorf("stack artifact version or chunk count does not match")
	}
	counts, err := transportCounts(envelope.Transport, files, m.Layers)
	if err != nil {
		return "", err
	}
	expectedLayerType := layerType
	if b.Protection != nil {
		expectedLayerType = protectedLayerType
	}
	for _, l := range m.Layers {
		if (l.MediaType != expectedLayerType && !(b.Protection == nil && l.MediaType == legacyLayerType)) || l.Size < 0 || len(l.URLs) != 0 {
			return "", fmt.Errorf("unsupported stack chunk descriptor")
		}
	}
	staging, err := os.MkdirTemp(filepath.Dir(directory), ".stack-pull-")
	if err != nil {
		return "", err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(staging)) }()
	blobIndex := 0
	for index, f := range files {
		descriptor := m.Layers[blobIndex]
		layer, err := img.LayerByDigest(descriptor.Digest)
		if err != nil {
			return "", err
		}
		var legacyBlob *name.Digest
		if envelope.Transport != nil {
			layer = joinedLayer{Layer: layer, image: img, descriptors: m.Layers[blobIndex : blobIndex+counts[index]]}
		} else if b.Protection != nil {
			want := v1.Hash{Algorithm: "sha256", Hex: f.SHA256}
			if descriptor.Digest != want || descriptor.Size != f.Size {
				return "", fmt.Errorf("protected snapshot descriptor does not match %s: expected %s (%d bytes), received %s (%d bytes)", f.Path, want, f.Size, descriptor.Digest, descriptor.Size)
			}
			blob := ref.Context().Digest(descriptor.Digest.String())
			legacyBlob = &blob
		}
		blobIndex += counts[index]
		if err := c.extract(ctx, layer, f, staging, legacyBlob); err != nil {
			return "", err
		}
	}
	bundleConfig, err := json.Marshal(b)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(staging, "bundle.json"), bundleConfig, 0600); err != nil {
		return "", err
	}
	if _, err := stackbundle.Read(ctx, staging); err != nil {
		return "", err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, staging, unix.AT_FDCWD, directory, unix.RENAME_NOREPLACE); err != nil {
		return "", err
	}
	return desc.Digest.String(), nil
}

func stageProtected(ctx context.Context, root *os.Root, chunk stackbundle.File, path string) (_ v1.Layer, resultErr error) {
	in, err := root.Open(chunk.Path)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, in.Close()) }()
	outputRoot, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, outputRoot.Close()) }()
	out, err := outputRoot.OpenFile(filepath.Base(path), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, out.Close()) }()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), contextReader{ctx, in})
	if err != nil {
		return nil, err
	}
	if n != chunk.Size || hex.EncodeToString(h.Sum(nil)) != chunk.SHA256 {
		return nil, fmt.Errorf("protected snapshot changed during upload preparation")
	}
	hash := v1.Hash{Algorithm: "sha256", Hex: chunk.SHA256}
	return fileLayer{raw: true, path: path, hash: hash, diff: hash, size: n}, nil
}
