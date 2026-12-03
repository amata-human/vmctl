// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackregistry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/NVIDIA/vmctl/internal/registrychunk"
	"github.com/NVIDIA/vmctl/internal/stackbundle"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

const chunkedArtifactType = "application/vnd.nvidia.vmctl.stack.checkpoint.v2"

// Transport describes slices of encoded files, not independent compression or
// encryption streams. Bundle checksums still authenticate the reconstructed files.
type chunkTransport struct {
	ChunkSize    int64   `json:"chunkSizeBytes"`
	EncodedSizes []int64 `json:"encodedSizes"`
}
type registryConfig struct {
	stackbundle.Bundle
	Transport *chunkTransport `json:"transport,omitempty"`
}

func splitLayer(ctx context.Context, layer fileLayer, size int64) (_ []v1.Layer, resultErr error) {
	sizes, err := registrychunk.Plan(layer.size, size, registrychunk.MaximumBlobs)
	if err != nil {
		return nil, err
	}
	if len(sizes) == 1 {
		return []v1.Layer{layer}, nil
	}
	in, err := os.Open(layer.path)
	if err != nil {
		return nil, err
	}
	defer func() { resultErr = errors.Join(resultErr, in.Close()) }()
	var layers []v1.Layer
	var offset int64
	for _, n := range sizes {
		h := sha256.New()
		copied, err := io.Copy(h, contextReader{ctx, io.NewSectionReader(in, offset, n)})
		if err != nil {
			return nil, err
		}
		if copied != n {
			return nil, fmt.Errorf("snapshot encoded file changed while slicing: expected %d bytes, received %d", n, copied)
		}
		part := layer
		part.offset, part.size, part.section = offset, n, true
		part.hash = v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(h.Sum(nil))}
		part.diff = part.hash
		layers = append(layers, part)
		offset += n
	}
	return layers, nil
}

func transportCounts(transport *chunkTransport, files []stackbundle.File, descriptors []v1.Descriptor) ([]int, error) {
	counts := make([]int, len(files))
	if transport == nil {
		if len(files) != len(descriptors) {
			return nil, fmt.Errorf("stack artifact version or chunk count does not match")
		}
		for i := range counts {
			counts[i] = 1
		}
		return counts, nil
	}
	if len(transport.EncodedSizes) != len(files) || len(descriptors) > registrychunk.MaximumBlobs {
		return nil, fmt.Errorf("stack artifact encoded file or blob count does not match")
	}
	index := 0
	for i, size := range transport.EncodedSizes {
		sizes, err := registrychunk.Plan(size, transport.ChunkSize, registrychunk.MaximumBlobs)
		if err != nil {
			return nil, err
		}
		if len(sizes) > len(descriptors)-index {
			return nil, fmt.Errorf("stack artifact has missing slices for %s", files[i].Path)
		}
		mediaType := descriptors[index].MediaType
		for _, expected := range sizes {
			if descriptors[index].MediaType != mediaType {
				return nil, fmt.Errorf("stack artifact slice media types differ for %s", files[i].Path)
			}
			if descriptors[index].Size != expected {
				return nil, fmt.Errorf("stack artifact slice size does not match for %s: expected %d, received %d", files[i].Path, expected, descriptors[index].Size)
			}
			index++
		}
		counts[i] = len(sizes)
	}
	if index != len(descriptors) {
		return nil, fmt.Errorf("stack artifact has unexpected trailing slices")
	}
	return counts, nil
}

// joinedLayer opens one blob at a time, so reconstruction remains streaming even
// for snapshots with thousands of slices. extract verifies the complete file.
type joinedLayer struct {
	v1.Layer
	image       v1.Image
	descriptors []v1.Descriptor
}

func (l joinedLayer) Compressed() (io.ReadCloser, error) {
	return &joinedReader{image: l.image, remaining: l.descriptors}, nil
}

type joinedReader struct {
	image              v1.Image
	remaining          []v1.Descriptor
	current            io.ReadCloser
	received, expected int64
}

func (r *joinedReader) Read(p []byte) (int, error) {
	for {
		if r.current == nil {
			if len(r.remaining) == 0 {
				return 0, io.EOF
			}
			descriptor := r.remaining[0]
			layer, err := r.image.LayerByDigest(descriptor.Digest)
			if err != nil {
				return 0, err
			}
			r.current, err = layer.Compressed()
			if err != nil {
				return 0, err
			}
			r.remaining = r.remaining[1:]
			r.received, r.expected = 0, descriptor.Size
		}
		n, err := r.current.Read(p)
		r.received += int64(n)
		if r.received > r.expected {
			return n, fmt.Errorf("snapshot slice exceeds declared size %d", r.expected)
		}
		if err == io.EOF {
			closeErr := r.current.Close()
			r.current = nil
			if r.received != r.expected {
				return n, errors.Join(fmt.Errorf("snapshot slice truncated: expected %d bytes, received %d", r.expected, r.received), closeErr)
			}
			if closeErr != nil {
				return n, closeErr
			}
			if n == 0 {
				continue
			}
			return n, nil
		}
		return n, err
	}
}
func (r *joinedReader) Close() error {
	if r.current != nil {
		return r.current.Close()
	}
	return nil
}

type sectionReadCloser struct {
	io.Reader
	io.Closer
}
