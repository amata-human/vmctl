// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package stackbundle

import (
	"archive/tar"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"filippo.io/age"
	"github.com/NVIDIA/vmctl/internal/compress"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"golang.org/x/sys/unix"
)

const protectedPayload = "snapshot.tar.zst.age"

// Protection describes only ciphertext. Stack identities, paths, YAML, and
// device secrets live inside the authenticated encrypted archive.
type Protection struct {
	Format  string `json:"format"`
	Payload File   `json:"payload"`
}

const protectionFormat = "tar+" + compress.Format + "+age-v1"

func (b Bundle) ValidateProtection() error {
	if !SupportsVersion(b.Version) || b.Protection == nil || b.Protection.Format != protectionFormat || b.Protection.Payload.Path != protectedPayload || b.Protection.Payload.Size <= 0 {
		return failure("protected snapshot metadata is invalid", nil)
	}
	hash, err := hex.DecodeString(b.Protection.Payload.SHA256)
	if err != nil || len(hash) != sha256.Size {
		return failure("protected snapshot checksum is invalid", err)
	}
	if len(b.Media) != 0 || b.SSHKey != nil || b.Stack.SSHKeyID != "" || b.Stack.Name != "" || b.StackYAML != nil || len(b.Machines) != 0 || len(b.Devices) != 0 || len(b.Networks) != 0 {
		return failure("protected snapshot contains unexpected plaintext metadata", nil)
	}
	return nil
}

// IsProtected examines metadata only; authentication happens before restore.
func IsProtected(directory string) (bool, error) {
	root, err := os.OpenRoot(directory)
	if err != nil {
		return false, failure("bundle manifest cannot be read", err)
	}
	data, readErr := root.ReadFile("bundle.json")
	err = errors.Join(readErr, root.Close())
	if err != nil {
		return false, failure("bundle manifest cannot be read", err)
	}
	var b Bundle
	if err := json.Unmarshal(data, &b); err != nil {
		return false, failure("bundle manifest is invalid", err)
	}
	if b.Protection == nil {
		return false, nil
	}
	return true, b.ValidateProtection()
}

// WriteProtected streams the entire bundle through zstd and age, verifying
// asset checksums as it reads. Callers must discard output if it returns an error.
// age generates a random file key and wraps it with a salted scrypt-derived
// password key. No bespoke cryptographic construction is used here.
func WriteProtected(ctx context.Context, directory string, output io.Writer, password string, settings ...compress.Settings) error {
	return writeProtected(ctx, directory, output, password, settings...)
}

func writeProtected(ctx context.Context, directory string, output io.Writer, password string, settings ...compress.Settings) (resultErr error) {
	b, err := readBundleManifest(ctx, directory, nil)
	if err != nil {
		return err
	}
	return writeProtectedBundle(ctx, directory, output, password, b, false, settings...)
}

// Fresh captures write their manifest last, after checksums have been calculated
// over the exact bytes entering the archive. Existing bundles still verify every
// expected checksum. Readers already accept either tar entry order.
func writeProtectedBundle(ctx context.Context, directory string, output io.Writer, password string, b Bundle, fresh bool, settings ...compress.Settings) (resultErr error) {
	recipient, err := age.NewScryptRecipient(password)
	if err != nil {
		return failure("snapshot password is invalid", err)
	}
	if b.Protection != nil {
		return failure("snapshot is already protected", nil)
	}
	files := map[string]File{}
	if b.StackYAML != nil {
		files[b.StackYAML.Path] = *b.StackYAML
	}
	for _, m := range b.Machines {
		for _, f := range m.Files {
			files[f.Path] = f
		}
	}
	for _, d := range b.Devices {
		for _, f := range d.Files {
			files[f.Path] = f
		}
	}
	for _, media := range b.Media {
		files[media.File.Path] = media.File
	}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	encrypted, err := age.Encrypt(output, recipient)
	if err != nil {
		return err
	}
	compressed, err := compress.NewWriter(encrypted, settings...)
	if err != nil {
		return errors.Join(err, encrypted.Close())
	}
	archive := tar.NewWriter(compressed)
	writeManifest := func() error {
		metadata, err := json.Marshal(b)
		if err != nil {
			return err
		}
		if err := archive.WriteHeader(&tar.Header{Name: "bundle.json", Mode: 0600, Size: int64(len(metadata)), Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err = archive.Write(metadata)
		return err
	}
	if !fresh {
		err = writeManifest()
	}
	for _, name := range names {
		if err != nil {
			break
		}
		expected := files[name]
		var actual File
		actual, err = archiveFileDigest(ctx, root, archive, expected, fresh && expected.SHA256 == "")
		if err == nil {
			files[name] = actual
		}
	}
	if err == nil && fresh {
		for _, m := range b.Machines {
			for name, file := range m.Files {
				m.Files[name] = files[file.Path]
			}
		}
		err = writeManifest()
	}
	return errors.Join(err, archive.Close(), compressed.Close(), encrypted.Close())
}

func archiveFile(ctx context.Context, root *os.Root, archive *tar.Writer, expected File) error {
	_, err := archiveFileDigest(ctx, root, archive, expected, false)
	return err
}

func archiveFileDigest(ctx context.Context, root *os.Root, archive *tar.Writer, expected File, calculate bool) (_ File, resultErr error) {
	name := expected.Path
	f, err := root.Open(name)
	if err != nil {
		return File{}, err
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	info, err := f.Stat()
	if err != nil {
		return File{}, err
	}
	if !info.Mode().IsRegular() {
		return File{}, fmt.Errorf("snapshot asset is not a regular file: %s", name)
	}
	if err := archive.WriteHeader(&tar.Header{Name: filepath.ToSlash(name), Mode: 0600, Size: info.Size(), Typeflag: tar.TypeReg}); err != nil {
		return File{}, err
	}
	hash := sha256.New()
	n, err := copySnapshotAsset(ctx, io.MultiWriter(archive, hash), f, snapshotReadBufferSize, true)
	if err != nil {
		return File{}, err
	}
	if n != expected.Size || (!calculate && hex.EncodeToString(hash.Sum(nil)) != expected.SHA256) {
		return File{}, failure("snapshot asset changed during protection", fmt.Errorf("%s", name))
	}
	return File{Path: name, Size: n, SHA256: hex.EncodeToString(hash.Sum(nil))}, nil
}

// Protect publishes a new directory atomically; the input bundle is untouched.
func Protect(ctx context.Context, directory, output, password string, settings ...compress.Settings) error {
	return protectWithWriter(ctx, output, password, func(w io.Writer) error {
		return WriteProtected(ctx, directory, w, password, settings...)
	})
}

func protectWithWriter(ctx context.Context, output, password string, write func(io.Writer) error) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = failure("snapshot protection failed", resultErr)
		}
	}()
	if password == "" {
		return failure("snapshot password must not be empty", nil)
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		return failure("bundle destination must not already exist", err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(output), ".stack-protect-")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(staging)) }()
	f, err := openLocalFile(filepath.Join(staging, protectedPayload), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	hash := sha256.New()
	counter := &countWriter{writer: io.MultiWriter(f, hash)}
	err = write(counter)
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		return err
	}
	b := Bundle{Version: Version, Protection: &Protection{Format: protectionFormat, Payload: File{Path: protectedPayload, Size: counter.n, SHA256: hex.EncodeToString(hash.Sum(nil))}}}
	data, err := json.Marshal(b)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(staging, "bundle.json"), data, 0600); err != nil {
		return err
	}
	if err := sealFile(filepath.Join(staging, "bundle.json")); err != nil {
		return err
	}
	if err := syncDir(staging); err != nil {
		return err
	}
	if err := unix.Renameat2(unix.AT_FDCWD, staging, unix.AT_FDCWD, output, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	return syncDir(filepath.Dir(output))
}

type countWriter struct {
	writer io.Writer
	n      int64
}

func (w *countWriter) Write(p []byte) (int, error) {
	n, err := w.writer.Write(p)
	w.n += int64(n)
	return n, err
}

// Unprotect authenticates the complete stream and validates all original asset
// hashes before publishing plaintext. Failed decryptions leave no partial output.
func Unprotect(ctx context.Context, directory, output, password string) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = failure("snapshot decryption failed", resultErr)
		}
	}()
	if password == "" {
		return failure("snapshot password must not be empty", nil)
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		return failure("bundle destination must not already exist", err)
	}
	protected, err := IsProtected(directory)
	if err != nil {
		return err
	}
	if !protected {
		return failure("snapshot is not protected", nil)
	}
	identity, err := age.NewScryptIdentity(password)
	if err != nil {
		return err
	}
	// Bound untrusted KDF parameters to age's production encryption default.
	identity.SetMaxWorkFactor(18)
	root, err := os.OpenRoot(directory)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	f, err := root.Open(protectedPayload)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	metadata, err := root.ReadFile("bundle.json")
	if err != nil {
		return err
	}
	var envelope Bundle
	if err := json.Unmarshal(metadata, &envelope); err != nil {
		return err
	}
	if err := envelope.ValidateProtection(); err != nil {
		return err
	}
	ciphertextHash := sha256.New()
	ciphertextCount := &countWriter{writer: ciphertextHash}
	decrypted, err := age.Decrypt(io.TeeReader(&contextReader{ctx: ctx, reader: f}, ciphertextCount), identity)
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "snapshot password is incorrect or encrypted data is damaged", Cause: err, CauseSensitive: true, Hint: "check the snapshot password and retry"}
	}
	compressed, err := compress.NewReader(decrypted, compress.Format)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, compressed.Close()) }()
	staging, err := os.MkdirTemp(filepath.Dir(output), ".stack-decrypt-")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(staging)) }()
	archive := tar.NewReader(compressed)
	for {
		h, err := archive.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(h.Name) || filepath.ToSlash(filepath.Clean(h.Name)) != h.Name {
			return failure("encrypted snapshot contains an invalid asset path or type", nil)
		}
		if err := extractProtectedFile(ctx, staging, h, archive); err != nil {
			return err
		}
	}
	// tar EOF is not age EOF. Consume the compression footer and final age tag,
	// rejecting hidden trailing archive content and truncated authentication tags.
	n, err := io.Copy(io.Discard, compressed)
	if err != nil {
		return err
	}
	if n != 0 {
		return failure("encrypted snapshot has trailing archive data", nil)
	}
	if n, err := io.Copy(io.Discard, decrypted); err != nil {
		return err
	} else if n != 0 {
		return failure("encrypted snapshot has trailing compressed data", nil)
	}
	if ciphertextCount.n != envelope.Protection.Payload.Size || hex.EncodeToString(ciphertextHash.Sum(nil)) != envelope.Protection.Payload.SHA256 {
		return failure("protected snapshot checksum or size does not match", nil)
	}
	plain, err := Read(ctx, staging)
	if err != nil {
		return err
	}
	if plain.Protection != nil {
		return failure("nested protected snapshots are invalid", nil)
	}
	if err := unix.Renameat2(unix.AT_FDCWD, staging, unix.AT_FDCWD, output, unix.RENAME_NOREPLACE); err != nil {
		return err
	}
	return syncDir(filepath.Dir(output))
}

func extractProtectedFile(ctx context.Context, staging string, h *tar.Header, r io.Reader) (resultErr error) {
	root, err := os.OpenRoot(staging)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	if err := root.MkdirAll(filepath.Dir(h.Name), 0700); err != nil {
		return err
	}
	f, err := root.OpenFile(h.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, f.Close()) }()
	n, err := io.Copy(f, &contextReader{ctx: ctx, reader: r})
	if err != nil {
		return err
	}
	if n != h.Size {
		return io.ErrUnexpectedEOF
	}
	return f.Sync()
}

func (s Service) FreezeProtected(ctx context.Context, stack, output, password string) (resultErr error) {
	if password == "" {
		return failure("snapshot password must not be empty", nil)
	}
	if _, err := os.Lstat(output); !errors.Is(err, os.ErrNotExist) {
		return failure("bundle destination must not already exist", err)
	}
	staging, err := os.MkdirTemp(filepath.Dir(output), ".stack-capture-")
	if err != nil {
		return err
	}
	// Freeze retains its own incomplete staging on uncertain QEMU failures.
	plain := filepath.Join(staging, "plain")
	s.captured = &capturedBundle{}
	if err := s.freeze(ctx, stack, plain); err != nil {
		return failure("snapshot capture failed; private staging retained at "+staging, err)
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(staging)) }()
	return measureCapture(ctx, stack, "compress_encrypt", func() error {
		return protectWithWriter(ctx, output, password, func(w io.Writer) error {
			return writeProtectedBundle(ctx, s.captured.directory, w, password, s.captured.bundle, true, s.Compression)
		})
	})
}

func (s Service) RestoreProtected(ctx context.Context, directory, password string) (resultErr error) {
	staging, err := os.MkdirTemp(s.Store.Dir(), ".stack-restore-")
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(staging)) }()
	plain := filepath.Join(staging, "plain")
	if err := Unprotect(ctx, directory, plain, password); err != nil {
		return err
	}
	return s.restoreDirectory(ctx, plain, true)
}
