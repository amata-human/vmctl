// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package nativeqemu

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/NVIDIA/vmctl/internal/clients/runtimearchive"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

// InstallArchive accepts a self-contained tar.gz whose root is the runtime
// directory. Check the archive digest before extracting or executing anything.
func InstallArchive(ctx context.Context, root, source, digest, expected string) (_ string, resultErr error) {
	defer func() {
		if resultErr != nil {
			var structured *diagnostic.Error
			if !errors.As(resultErr, &structured) {
				resultErr = installError("QEMU runtime archive could not be installed", root, resultErr)
			}
		}
	}()
	if root == "" {
		root = Root
	}
	if !validDigest(digest) {
		return "", manifestError("prebuilt QEMU archive requires a SHA-256 digest", root, nil)
	}
	// #nosec G301 -- Shared runtime executables must be accessible to unprivileged VM users.
	if err := os.MkdirAll(root, 0755); err != nil {
		return "", installError("QEMU installation directory cannot be created", root, err)
	}
	staging, err := os.MkdirTemp(root, ".download-")
	if err != nil {
		return "", err
	}
	defer func() { resultErr = errors.Join(resultErr, os.RemoveAll(staging)) }()
	stagingRoot, err := os.OpenRoot(staging)
	if err != nil {
		return "", err
	}
	defer func() { resultErr = errors.Join(resultErr, stagingRoot.Close()) }()
	archive, err := stagingRoot.OpenFile("runtime.tar.gz", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", err
	}
	reader, err := runtimearchive.Open(ctx, source)
	if err != nil {
		return "", errors.Join(err, archive.Close())
	}
	hash := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(archive, hash), reader)
	if err := errors.Join(copyErr, reader.Close(), archive.Close()); err != nil {
		return "", installError("QEMU runtime download failed", root, err)
	}
	if hex.EncodeToString(hash.Sum(nil)) != strings.ToLower(digest) {
		return "", &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "prebuilt QEMU archive checksum does not match", Fields: []diagnostic.Field{{Label: "expected SHA-256", Value: strings.ToLower(digest)}, {Label: "actual SHA-256", Value: hex.EncodeToString(hash.Sum(nil))}}}
	}
	destination := filepath.Join(staging, "runtime")
	if err := stagingRoot.Mkdir("runtime", 0755); err != nil {
		return "", err
	}
	if err := extractArchive(ctx, filepath.Join(staging, "runtime.tar.gz"), destination); err != nil {
		return "", manifestError("QEMU runtime archive cannot be extracted", root, err)
	}
	m, err := ValidateDirectory(ctx, destination, expected)
	if err != nil {
		return "", err
	}
	installed := filepath.Join(root, m.BuildID)
	if _, err := os.Lstat(installed); errors.Is(err, os.ErrNotExist) {
		if err := os.Rename(destination, installed); err != nil {
			return "", installError("QEMU runtime cannot be installed", installed, err)
		}
	} else if err != nil {
		return "", err
	} else {
		existing, err := ValidateDirectory(ctx, installed, m.BuildID)
		if err != nil {
			return "", err
		}
		if existing.Version != m.Version || existing.HostArchitecture != m.HostArchitecture || !maps.Equal(existing.Files, m.Files) {
			return "", &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "QEMU build ID is already installed with different contents", Fields: []diagnostic.Field{{Label: "build ID", Value: m.BuildID}, {Label: "installed directory", Value: installed}}, Hint: "use an artifact with a distinct build ID; the existing runtime has been retained"}
		}
	}
	return Activate(ctx, root, installed, m.BuildID)
}

func extractArchive(ctx context.Context, archive, destination string) (resultErr error) {
	file, err := os.OpenInRoot(filepath.Dir(archive), filepath.Base(archive))
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
	zipped, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, zipped.Close()) }()
	root, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, root.Close()) }()
	reader := tar.NewReader(zipped)
	remaining := int64(8 << 30) // Bound total uncompressed regular-file data to 8 GiB.
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(header.Name)
		if name == "." && header.Typeflag == tar.TypeDir {
			continue
		}
		if !filepath.IsLocal(name) {
			return errors.New("QEMU archive contains an unsafe path")
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(name, 0755); err != nil {
				return err
			}
		case tar.TypeSymlink:
			// #nosec G305 -- This join validates the link target; all extraction writes are confined by os.Root.
			if filepath.IsAbs(header.Linkname) || !filepath.IsLocal(filepath.Join(filepath.Dir(name), header.Linkname)) {
				return errors.New("QEMU archive contains an escaping symlink")
			}
			if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
				return err
			}
			if err := root.Symlink(header.Linkname, name); err != nil {
				return err
			}
		case tar.TypeReg:
			if header.Size < 0 || header.Size > remaining {
				return errors.New("QEMU archive exceeds the 8 GiB extraction limit")
			}
			remaining -= header.Size
			if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
				return err
			}
			output, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, os.FileMode(header.Mode&0755))
			if err != nil {
				return err
			}
			_, copyErr := io.CopyN(output, reader, header.Size)
			if err := errors.Join(copyErr, output.Close()); err != nil {
				return err
			}
		default:
			return errors.New("QEMU archive contains a link or special file")
		}
	}
}
