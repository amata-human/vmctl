// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// File identifies an immutable, verified bundle chunk. Paths are relative to
// the bundle root, never paths from the source host.
type File struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func validateFileDescriptor(file File) error {
	digest, err := hex.DecodeString(file.SHA256)
	if !filepath.IsLocal(file.Path) || filepath.Clean(file.Path) != file.Path || file.Size < 0 || err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != file.SHA256 {
		return failure("bundle file descriptor is invalid", fmt.Errorf("%s", file.Path))
	}
	return nil
}

func validName(name string) bool {
	return name != "" && name != "." && name != ".." && filepath.Base(name) == name && !strings.ContainsAny(name, "\\\x00")
}

func describeFile(ctx context.Context, root, name string) (_ File, resultErr error) {
	if !filepath.IsLocal(name) {
		return File{}, fmt.Errorf("invalid bundle chunk path %q", name)
	}
	directory, err := os.OpenRoot(root)
	if err != nil {
		return File{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, directory.Close()) }()
	f, err := directory.Open(name)
	if err != nil {
		return File{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return File{}, err
	}
	if !info.Mode().IsRegular() {
		return File{}, fmt.Errorf("bundle chunk %q is not a regular file", name)
	}
	hash := sha256.New()
	n, err := io.Copy(hash, &contextReader{ctx: ctx, reader: f})
	if err != nil {
		return File{}, err
	}
	return File{Path: name, SHA256: hex.EncodeToString(hash.Sum(nil)), Size: n}, nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}

// copyFile copies a vmctl-managed file (machine, TPM or device state, or a
// bundle member) into staging. Both ends stay confined to their parent
// directory, so a substituted final-component symlink cannot redirect them.
func copyFile(ctx context.Context, source, destination string) error {
	input, err := openLocalFile(source, os.O_RDONLY, 0)
	if err != nil {
		return err
	}
	return copyOpenedFile(ctx, input, source, destination)
}

// copyOperatorFile copies a file the operator chose, such as a deployed stack
// manifest, into staging. The source may be a symlink to another directory;
// the destination remains confined.
func copyOperatorFile(ctx context.Context, source, destination string) error {
	input, err := os.Open(source) // #nosec G304 -- operator-selected stack manifest.
	if err != nil {
		return err
	}
	return copyOpenedFile(ctx, input, source, destination)
}

func copyOpenedFile(ctx context.Context, input *os.File, source, destination string) (resultErr error) {
	defer func() { resultErr = errors.Join(resultErr, input.Close()) }()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("source %q is not a regular file", source)
	}
	output, err := openLocalFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, output.Close()) }()
	if _, err := io.Copy(output, &contextReader{ctx: ctx, reader: input}); err != nil {
		return err
	}
	return output.Sync()
}

// syncDir flushes a directory entry. Callers pass directories the operator or
// vmctl chose (the output parent, the state directory, staging), which may be
// symlinks to another file system; fsync reads and writes no file data.
func syncDir(path string) (resultErr error) {
	f, err := os.Open(path) // #nosec G304 -- directory chosen by the operator or vmctl, opened only to fsync.
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	return f.Sync()
}

// copyChunk verifies the bytes actually copied, using a rooted descriptor so
// symlink substitution cannot read outside the bundle after preflight.
func copyChunk(ctx context.Context, root *os.Root, chunk File, destination string) (resultErr error) {
	input, err := root.Open(chunk.Path)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, input.Close()) }()
	info, err := input.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("chunk is not a regular file: %s", chunk.Path)
	}
	output, err := openLocalFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, output.Close()) }()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(output, hash), &contextReader{ctx: ctx, reader: input})
	if err != nil {
		return err
	}
	if n != chunk.Size || hex.EncodeToString(hash.Sum(nil)) != chunk.SHA256 {
		return fmt.Errorf("chunk changed after verification: %s", chunk.Path)
	}
	return output.Sync()
}

// sealFile makes hypervisor-created chunks private and durable before publication.
func sealFile(path string) (resultErr error) {
	f, err := openLocalFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	if err := f.Chmod(0600); err != nil {
		return err
	}
	return f.Sync()
}

// openLocalFile confines the final path component to its selected parent.
func openLocalFile(path string, flags int, mode os.FileMode) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	file, openErr := root.OpenFile(filepath.Base(path), flags, mode)
	if err := errors.Join(openErr, root.Close()); err != nil {
		if file != nil {
			err = errors.Join(err, file.Close())
		}
		return nil, err
	}
	return file, nil
}
