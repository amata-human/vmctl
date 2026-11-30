// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package installermedia

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/pierrec/lz4/v4"
)

// The lab BFB is a tar containing an integrity manifest, disk.tar.lz4, and the
// plaintext Redfish inventory consumed by DPF. The compressed tar contains only
// disk.raw. Only the image build converts QCOW2. Version 2 gzip bundles remain
// readable so an installer upgrade does not invalidate already-published BFBs.
type diskManifest struct {
	Version int    `json:"version"`
	Size    int64  `json:"size"`
	SHA256  string `json:"sha256"`
}

// CreateBFB compresses an already-converted raw image. It never invokes QEMU.
func CreateBFB(rawPath, inventoryPath, outputPath string) (result error) {
	raw, err := os.Open(rawPath) // #nosec G304 -- The local packaging CLI explicitly supplies the raw image input path.
	if err != nil {
		return failure("raw DPU image cannot be opened", err)
	}
	defer func() { result = errors.Join(result, closeResource(raw)) }()
	info, err := raw.Stat()
	if err != nil {
		return failure("raw DPU image cannot be inspected", err)
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size()%512 != 0 {
		return invalid("raw DPU image must be a nonempty sector-aligned file")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, raw); err != nil {
		return failure("raw DPU image cannot be hashed", err)
	}
	manifest, err := json.Marshal(diskManifest{Version: 3, Size: info.Size(), SHA256: hex.EncodeToString(hash.Sum(nil))})
	if err != nil {
		return failure("raw DPU manifest cannot be encoded", err)
	}
	inventory, err := os.ReadFile(inventoryPath) // #nosec G304 -- The local packaging CLI explicitly supplies the software inventory path.
	if err != nil {
		return failure("DPU software inventory cannot be read", err)
	}
	if !json.Valid(inventory) || len(inventory) > 64*1024 {
		return invalid("DPU software inventory must be JSON no larger than 64 KiB")
	}
	if _, err := raw.Seek(0, io.SeekStart); err != nil {
		return failure("raw DPU image cannot be rewound", err)
	}
	// Tar headers require the compressed size before the payload. Spool only
	// during image packaging; the DPU never stages the download on disk or in RAM.
	compressed, err := os.CreateTemp(filepath.Dir(outputPath), ".nico-disk-*.tar.lz4")
	if err != nil {
		return failure("compressed DPU disk workspace cannot be created", err)
	}
	defer func() {
		result = errors.Join(result, closeResource(compressed))
		if err := os.Remove(compressed.Name()); err != nil {
			result = errors.Join(result, failure("compressed DPU disk workspace cannot be removed", err))
		}
	}()
	if err := writeDiskArchive(compressed, raw, info.Size()); err != nil {
		return err
	}
	compressedSize, err := compressed.Seek(0, io.SeekCurrent)
	if err != nil {
		return failure("compressed DPU disk size cannot be read", err)
	}
	if _, err := compressed.Seek(0, io.SeekStart); err != nil {
		return failure("compressed DPU disk cannot be rewound", err)
	}
	output, err := os.OpenFile(outputPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644) // #nosec G302,G304 -- The operator selects a new output with O_EXCL; the BFB is a public image served to the lab, with root-only writes.
	if err != nil {
		return failure("DPU BFB cannot be created", err)
	}
	defer func() { result = errors.Join(result, closeResource(output)) }()
	archive := tar.NewWriter(output)
	defer func() { result = errors.Join(result, closeResource(archive)) }()
	for _, entry := range []struct {
		name string
		data []byte
	}{{"manifest.json", manifest}, {"software-inventory.json", inventory}} {
		if err := archive.WriteHeader(&tar.Header{Name: entry.name, Mode: 0o644, Size: int64(len(entry.data))}); err != nil {
			return failure("DPU BFB header cannot be written", err)
		}
		if _, err := archive.Write(entry.data); err != nil {
			return failure("DPU BFB metadata cannot be written", err)
		}
	}
	if err := archive.WriteHeader(&tar.Header{Name: "disk.tar.lz4", Mode: 0o644, Size: compressedSize}); err != nil {
		return failure("DPU compressed disk header cannot be written", err)
	}
	if _, err := io.CopyN(archive, compressed, compressedSize); err != nil {
		return failure("DPU compressed disk cannot be packaged", err)
	}
	return nil
}

func writeDiskArchive(output io.Writer, raw io.Reader, size int64) (result error) {
	compressed := lz4.NewWriter(output)
	defer func() { result = errors.Join(result, closeResource(compressed)) }()
	archive := tar.NewWriter(compressed)
	defer func() { result = errors.Join(result, closeResource(archive)) }()
	if err := archive.WriteHeader(&tar.Header{Name: "disk.raw", Mode: 0o644, Size: size}); err != nil {
		return failure("DPU raw disk header cannot be written", err)
	}
	if _, err := io.CopyN(archive, raw, size); err != nil {
		return failure("DPU raw disk cannot be compressed", err)
	}
	return nil
}

// WriteBFB stream-decompresses the raw disk onto a caller-validated target and
// reads it back before returning success. No archive paths are extracted.
// progress is called after each copied block, including during verification.
func WriteBFB(ctx context.Context, input io.Reader, target string, progress func()) (result error) {
	archive := tar.NewReader(input)
	header, err := archive.Next()
	if err != nil {
		return failure("DPU BFB manifest cannot be read", err)
	}
	if header.Name != "manifest.json" || header.Typeflag != tar.TypeReg || header.Size > 4096 {
		return invalid("DPU BFB must start with a raw disk manifest")
	}
	var manifest diskManifest
	if err := json.NewDecoder(archive).Decode(&manifest); err != nil {
		return failure("DPU BFB manifest is invalid", err)
	}
	digest, err := hex.DecodeString(manifest.SHA256)
	if err != nil {
		return failure("DPU BFB raw disk size, version or digest is invalid", err)
	}
	if len(digest) != sha256.Size || (manifest.Version != 2 && manifest.Version != 3) || manifest.Size <= 0 || manifest.Size%512 != 0 {
		return invalid("DPU BFB raw disk size, version or digest is invalid")
	}
	header, err = archive.Next()
	if err != nil {
		return failure("DPU BFB inventory cannot be read", err)
	}
	if header.Name != "software-inventory.json" || header.Typeflag != tar.TypeReg || header.Size > 64*1024 {
		return invalid("DPU BFB software inventory is invalid")
	}
	header, err = archive.Next()
	if err != nil {
		return failure("DPU BFB compressed disk cannot be read", err)
	}
	diskName := "disk.tar.lz4"
	if manifest.Version == 2 {
		diskName = "disk.tar.gz"
	}
	if header.Name != diskName || header.Typeflag != tar.TypeReg || header.Size <= 0 {
		return invalid("DPU BFB must contain a compressed disk archive")
	}
	compressedSource := bufio.NewReader(archive)
	compressed, err := diskArchiveReader(compressedSource, manifest.Version)
	if err != nil {
		return failure("DPU BFB disk archive cannot be decompressed", err)
	}
	defer func() { result = errors.Join(result, closeResource(compressed)) }()
	rawArchive := tar.NewReader(compressed)
	header, err = rawArchive.Next()
	if err != nil {
		return failure("DPU BFB raw disk header cannot be read", err)
	}
	if header.Name != "disk.raw" || header.Typeflag != tar.TypeReg || header.Size != manifest.Size {
		return invalid("DPU BFB raw disk does not match its manifest")
	}
	disk, err := openRawDisk(target)
	if err != nil {
		return failure("DPU installation target cannot be opened", err)
	}
	defer func() { result = errors.Join(result, closeResource(disk)) }()
	capacity, err := disk.Seek(0, io.SeekEnd)
	if err != nil {
		return failure("DPU installation target size cannot be read", err)
	}
	if manifest.Size > capacity {
		return invalid("DPU raw image exceeds the installation target")
	}
	if _, err := disk.Seek(0, io.SeekStart); err != nil {
		return failure("DPU installation target cannot be rewound", err)
	}
	hash := sha256.New()
	if err := copyRaw(ctx, io.MultiWriter(disk, hash), rawArchive, manifest.Size, progress); err != nil {
		return failure("DPU raw image cannot be written", err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != manifest.SHA256 {
		return invalid("DPU raw image checksum does not match its manifest")
	}
	if err := requireTarEnd(rawArchive); err != nil {
		return err
	}
	// A tar reader can stop before the codec's checksum/footer. Consume the end of
	// both streams so truncated trailers, bad CRCs, and extra members fail.
	if err := requireEOF(compressed); err != nil {
		return err
	}
	if err := requireEOF(compressedSource); err != nil {
		return err
	}
	if err := requireTarEnd(archive); err != nil {
		return err
	}
	if err := disk.Sync(); err != nil {
		return failure("DPU raw image cannot be synchronized", err)
	}
	if _, err := disk.Seek(0, io.SeekStart); err != nil {
		return failure("DPU raw image cannot be opened for verification", err)
	}
	hash.Reset()
	if err := copyRaw(ctx, hash, disk, manifest.Size, progress); err != nil {
		return failure("DPU raw image cannot be verified", err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != manifest.SHA256 {
		return invalid("DPU installed disk checksum does not match its manifest")
	}
	return nil
}

func diskArchiveReader(input *bufio.Reader, version int) (io.ReadCloser, error) {
	if version == 3 {
		// Default concurrency is one: interruption/cancellation leaves no decoder
		// goroutines behind. The frame content checksum remains enabled.
		return io.NopCloser(lz4.NewReader(input)), nil
	}
	compressed, err := gzip.NewReader(input)
	if err != nil {
		return nil, err
	}
	compressed.Multistream(false)
	return compressed, nil
}

func requireTarEnd(archive *tar.Reader) error {
	if _, err := archive.Next(); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return failure("DPU BFB archive cannot be completed", err)
	}
	return invalid("DPU BFB archive has unexpected trailing content")
}

func requireEOF(input io.Reader) error {
	if _, err := io.CopyN(io.Discard, input, 1); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return failure("DPU BFB compressed disk cannot be completed", err)
	}
	return invalid("DPU BFB compressed disk has unexpected trailing content")
}

func copyRaw(ctx context.Context, output io.Writer, input io.Reader, size int64, progress func()) error {
	// Linux direct block I/O requires aligned addresses as well as aligned
	// lengths/offsets. Keep the final sector-sized chunk aligned too.
	backing := make([]byte, 1024*1024+4095)
	offset := int((4096 - uintptr(unsafe.Pointer(&backing[0]))%4096) % 4096) // #nosec G103 -- Only the address modulo 4096 is inspected; the aligned slice remains within the live backing allocation.
	buffer := backing[offset : offset+1024*1024]
	for remaining := size; remaining > 0; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := io.ReadFull(input, buffer[:min(int64(len(buffer)), remaining)])
		if err != nil {
			return fmt.Errorf("read raw disk bytes: %w", err)
		}
		written, err := output.Write(buffer[:n])
		if err != nil {
			return fmt.Errorf("write raw disk bytes: %w", err)
		}
		if written != n {
			return io.ErrShortWrite
		}
		remaining -= int64(n)
		progress()
	}
	return nil
}
