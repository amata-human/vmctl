// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package compress

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"testing"
)

func TestRoundTripSettingsAndFormat(t *testing.T) {
	input := bytes.Repeat([]byte("vmctl snapshot disk memory and device state\n"), 4096)
	for _, level := range []string{"fastest", "default", "better", "best"} {
		t.Run(level, func(t *testing.T) {
			var out bytes.Buffer
			writer, err := NewWriter(&out, Settings{Level: level, Workers: 2, ParallelBlocks: true})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := writer.Write(input); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			if !bytes.HasPrefix(out.Bytes(), []byte{0x28, 0xb5, 0x2f, 0xfd}) {
				t.Fatal("writer did not emit zstd")
			}
			for _, format := range []string{"", Format} {
				reader, err := NewReader(bytes.NewReader(out.Bytes()), format)
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(reader)
				if err := errors.Join(err, reader.Close()); err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, input) {
					t.Fatal("round trip changed content")
				}
			}
			if _, err := NewReader(bytes.NewReader(out.Bytes()), LegacyFormat); err == nil {
				t.Fatal("accepted wrong declared codec")
			}
			damaged := append([]byte(nil), out.Bytes()...)
			damaged[len(damaged)-1] ^= 1
			reader, err := NewReader(bytes.NewReader(damaged), Format)
			if err == nil {
				_, readErr := io.ReadAll(reader)
				err = errors.Join(readErr, reader.Close())
			}
			if err == nil {
				t.Fatal("accepted corrupt stream")
			}
		})
	}
}

func TestReadLegacyGzip(t *testing.T) {
	var out bytes.Buffer
	writer := gzip.NewWriter(&out)
	if _, err := writer.Write([]byte("legacy artifact")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, format := range []string{"", LegacyFormat} {
		reader, err := NewReader(bytes.NewReader(out.Bytes()), format)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(reader)
		if err := errors.Join(err, reader.Close()); err != nil {
			t.Fatal(err)
		}
		if string(data) != "legacy artifact" {
			t.Fatalf("decoded %q", data)
		}
	}
}

func TestInvalidSettingsWriteNothing(t *testing.T) {
	for _, settings := range []Settings{{Level: "unknown", Workers: 4}, {Level: "fastest", Workers: 0}, {Level: "fastest", Workers: 33}} {
		var out bytes.Buffer
		if _, err := NewWriter(&out, settings); err == nil {
			t.Fatalf("accepted %+v", settings)
		}
		if out.Len() != 0 {
			t.Fatal("invalid settings wrote data")
		}
	}
	want := "compression worker count is invalid\n  setting: compression.workers\n  received value: 0\n  expected: an integer from 1 to 32"
	err := (Settings{Level: "fastest"}).Validate()
	if err == nil || err.Error() != want {
		t.Fatalf("got %v, want %s", err, want)
	}
}

func TestReaderRejectsTrailingAndTruncatedData(t *testing.T) {
	for _, format := range []string{Format, LegacyFormat} {
		t.Run(format, func(t *testing.T) {
			var out bytes.Buffer
			var writer io.WriteCloser
			if format == LegacyFormat {
				writer = gzip.NewWriter(&out)
			} else {
				var err error
				writer, err = NewWriter(&out)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := writer.Write([]byte("snapshot bytes")); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			for _, data := range [][]byte{append(append([]byte(nil), out.Bytes()...), []byte("invalid trailer")...), out.Bytes()[:out.Len()-2]} {
				reader, err := NewReader(bytes.NewReader(data), format)
				if err == nil {
					_, readErr := io.ReadAll(reader)
					err = errors.Join(readErr, reader.Close())
				}
				if err == nil {
					t.Fatal("accepted damaged stream")
				}
			}
		})
	}
}
