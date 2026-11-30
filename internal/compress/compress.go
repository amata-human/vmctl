// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package compress owns vmctl's artifact compression format and codec settings.
// Callers use standard io interfaces and never depend on a codec implementation.
package compress

import (
	"bufio"
	"compress/gzip"
	"fmt"
	"io"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/klauspost/compress/zstd"
)

// Format is the codec used for new artifacts. Gzip remains readable for legacy artifacts.
const Format = "zstd"
const LegacyFormat = "gzip"
const OCILayerMediaType = "application/vnd.oci.image.layer.v1.tar+" + Format
const LegacyOCILayerMediaType = "application/vnd.oci.image.layer.v1.tar+" + LegacyFormat

// Settings is a request-owned value, not process-global configuration.
// Level is a vmctl preset, independent of a third-party library's Go types.
type Settings struct {
	Level          string `json:"level"`
	Workers        int    `json:"workers"`
	ParallelBlocks bool   `json:"parallel_blocks"`
}

func Default() Settings { return Settings{Level: "fastest", Workers: 4, ParallelBlocks: true} }

func (s Settings) Validate() error {
	if s.Level != "fastest" && s.Level != "default" && s.Level != "better" && s.Level != "best" {
		return invalid("compression level is invalid", "level", s.Level, "fastest, default, better, or best")
	}
	if s.Workers < 1 || s.Workers > 32 {
		return invalid("compression worker count is invalid", "workers", fmt.Sprint(s.Workers), "an integer from 1 to 32")
	}
	return nil
}

func invalid(summary, setting, value, expected string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: summary, Fields: []diagnostic.Field{{Label: "setting", Value: "compression." + setting}, {Label: "received value", Value: value}, {Label: "expected", Value: expected}}}
}

// NewWriter writes Format. An omitted or wholly zero settings value uses defaults.
// Closing the writer flushes the stream without closing the destination.
func NewWriter(output io.Writer, settings ...Settings) (io.WriteCloser, error) {
	s := Default()
	if len(settings) > 1 {
		return nil, fmt.Errorf("compression accepts at most one settings value")
	}
	if len(settings) == 1 && settings[0] != (Settings{}) {
		s = settings[0]
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	level := zstd.SpeedFastest
	switch s.Level {
	case "default":
		level = zstd.SpeedDefault
	case "better":
		level = zstd.SpeedBetterCompression
	case "best":
		level = zstd.SpeedBestCompression
	}
	return zstd.NewWriter(output, zstd.WithEncoderLevel(level), zstd.WithEncoderConcurrency(s.Workers), zstd.WithConcurrentBlocks(s.ParallelBlocks))
}

// NewReader decodes zstd or legacy gzip. An empty format detects the stream
// header; an explicit format also verifies the header matches its descriptor.
// The decoder's memory budget does not depend on writer configuration.
func NewReader(input io.Reader, format string) (io.ReadCloser, error) {
	buffered, ok := input.(*bufio.Reader)
	if !ok {
		buffered = bufio.NewReader(input)
	}
	header, err := buffered.Peek(4)
	if err != nil {
		return nil, fmt.Errorf("read compression header: %w", err)
	}
	detected := ""
	switch {
	case header[0] == 0x1f && header[1] == 0x8b:
		detected = LegacyFormat
	case header[0] == 0x28 && header[1] == 0xb5 && header[2] == 0x2f && header[3] == 0xfd:
		detected = Format
	default:
		return nil, fmt.Errorf("unsupported compression header")
	}
	if format != "" && format != detected {
		return nil, fmt.Errorf("compression format mismatch: expected %q, received %q", format, detected)
	}
	if detected == LegacyFormat {
		reader, err := gzip.NewReader(buffered)
		if err != nil {
			return nil, err
		}
		reader.Multistream(false)
		return &gzipReader{Reader: reader, source: buffered}, nil
	}
	reader, err := zstd.NewReader(buffered, zstd.WithDecoderConcurrency(2), zstd.WithDecoderMaxMemory(256<<20))
	if err != nil {
		return nil, err
	}
	return reader.IOReadCloser(), nil
}

// gzipReader rejects bytes after the single member emitted by artifact writers.
// This preserves trailer checks even when buffering would hide those bytes
// from the caller's original reader.
type gzipReader struct {
	*gzip.Reader
	source *bufio.Reader
}

func (r *gzipReader) Read(p []byte) (int, error) {
	n, err := r.Reader.Read(p)
	if err == io.EOF {
		if _, tailErr := r.source.Peek(1); tailErr == nil {
			return n, fmt.Errorf("gzip stream has trailing data")
		} else if tailErr != io.EOF {
			return n, tailErr
		}
	}
	return n, err
}
