// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package gotoolchain owns installation and discovery of the managed Go
// toolchain that compiles native devices.
package gotoolchain

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/NVIDIA/vmctl/internal/clients/godevice"
	"github.com/NVIDIA/vmctl/internal/clients/godownload"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"golang.org/x/sys/unix"
)

const Root = "/usr/local/lib/vm/go"

// Version is the Go release vm is built with. It satisfies the embedded
// device SDK's go directive; TestVersionSatisfiesDeviceSDK keeps it so.
const Version = "1.26.10"

// Archive is an official release archive pinned by size and SHA-256.
type Archive struct {
	Name   string
	SHA256 string
	Size   int64
}

var archives = map[string]Archive{
	"amd64": {Name: "go" + Version + ".linux-amd64.tar.gz", SHA256: "ccfe7ae822d2c2f41f4fe7c956199967a4dac22d0ee0d2b2bfdb440aab3b20c5", Size: 66936659},
	"arm64": {Name: "go" + Version + ".linux-arm64.tar.gz", SHA256: "3f4227ce7b206a513e794f1393adb473a07b46e94d18bd15d1c684bbb7319797", Size: 63827526},
}

// maxExtracted bounds the unpacked toolchain, which is about 250 MiB.
const maxExtracted = 1 << 30

// Downloader fetches a pinned archive and verifies it while writing.
type Downloader interface {
	Download(ctx context.Context, name, sha256Hex string, size int64, w io.Writer) error
}

type Installer struct {
	Root         string
	Architecture string
	Downloader   Downloader
	// Verify checks that executable reports this Version.
	Verify func(ctx context.Context, executable string) error
}

// Install publishes only a verified toolchain. An existing version is reused;
// a failed install never changes the current link.
func (i Installer) Install(ctx context.Context) (returnErr error) {
	root, architecture := i.Root, i.Architecture
	if root == "" {
		root = Root
	}
	if architecture == "" {
		architecture = runtime.GOARCH
	}
	archive, ok := archives[architecture]
	if !ok {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "managed Go toolchain is unavailable for this host architecture", Fields: []diagnostic.Field{{Label: "architecture", Value: architecture}}}
	}
	verify, downloader := i.Verify, i.Downloader
	if verify == nil {
		verify = verifyVersion
	}
	if downloader == nil {
		downloader = godownload.Client{}
	}
	if err := os.MkdirAll(root, 0755); err != nil { // #nosec G301 -- shared, non-secret toolchain that unprivileged device builders must traverse
		return installError("Go toolchain installation directory could not be created", root, err)
	}
	release, err := lock(root)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, release()) }()
	prefix := filepath.Join(root, Version)
	if _, err := os.Lstat(prefix); err == nil {
		if err := verify(ctx, filepath.Join(prefix, "go", "bin", "go")); err != nil {
			return err
		}
		return publish(root, prefix)
	} else if !errors.Is(err, os.ErrNotExist) {
		return installError("Go toolchain installation could not be inspected", prefix, err)
	}
	staging, err := os.MkdirTemp(root, ".staging-")
	if err != nil {
		return installError("Go toolchain staging directory could not be created", root, err)
	}
	defer func() {
		if err := os.RemoveAll(staging); err != nil {
			returnErr = errors.Join(returnErr, installError("Go toolchain staging directory could not be removed", staging, err))
		}
	}()
	download, err := os.CreateTemp(staging, "archive-")
	if err != nil {
		return installError("Go toolchain download could not be staged", staging, err)
	}
	err = downloader.Download(ctx, archive.Name, archive.SHA256, archive.Size, download)
	if err := errors.Join(err, download.Close()); err != nil {
		return err
	}
	tree := filepath.Join(staging, "tree")
	if err := extract(download.Name(), tree); err != nil {
		return installError("Go toolchain archive could not be unpacked", download.Name(), err)
	}
	if err := verify(ctx, filepath.Join(tree, "go", "bin", "go")); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return installError("Go toolchain installation was canceled", root, err)
	}
	if err := os.Rename(tree, prefix); err != nil {
		return installError("Go toolchain could not be installed", prefix, err)
	}
	return publish(root, prefix)
}

func lock(root string) (func() error, error) {
	file, err := os.OpenFile(filepath.Join(root, ".install.lock"), os.O_CREATE|os.O_RDWR, 0600) // #nosec G304 -- fixed lock file in the managed root
	if err != nil {
		return nil, installError("Go toolchain installation could not be locked", root, err)
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		closeErr := file.Close()
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return nil, errors.Join(installError("Go toolchain installation could not be locked", root, err), closeErr)
		}
		return nil, errors.Join(&diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "Go toolchain installation could not be locked", Fields: []diagnostic.Field{{Label: "installation directory", Value: root}}, Hint: "wait for the other host setup command to finish, then retry", Cause: err}, closeErr)
	}
	return func() error {
		if err := errors.Join(unix.Flock(int(file.Fd()), unix.LOCK_UN), file.Close()); err != nil {
			return installError("Go toolchain installation lock could not be released", root, err)
		}
		return nil
	}, nil
}

// extract unpacks the official archive's regular files and directories into
// destination through os.Root, rejecting links, special files and escapes.
func extract(archive, destination string) (returnErr error) {
	file, err := os.Open(archive) // #nosec G304 -- staged, checksum-verified download
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, compressed.Close()) }()
	if err := os.Mkdir(destination, 0755); err != nil { // #nosec G301 -- shared, non-secret toolchain
		return err
	}
	tree, err := os.OpenRoot(destination)
	if err != nil {
		return err
	}
	defer func() { returnErr = errors.Join(returnErr, tree.Close()) }()
	reader := tar.NewReader(compressed)
	var total int64
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		name := path.Clean(header.Name)
		if name != "go" && !strings.HasPrefix(name, "go/") {
			return fmt.Errorf("archive entry %q is outside the go directory", header.Name)
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if err := tree.MkdirAll(name, 0755); err != nil {
				return err
			}
		case tar.TypeReg:
			total += header.Size
			if header.Size < 0 || total > maxExtracted {
				return fmt.Errorf("archive exceeds %d bytes", maxExtracted)
			}
			if err := tree.MkdirAll(path.Dir(name), 0755); err != nil {
				return err
			}
			if err := writeEntry(tree, name, header, reader); err != nil {
				return err
			}
		default:
			return fmt.Errorf("archive entry %q is not a regular file or directory", header.Name)
		}
	}
}

func writeEntry(tree *os.Root, name string, header *tar.Header, content io.Reader) error {
	mode := os.FileMode(0644)
	if header.FileInfo().Mode().Perm()&0111 != 0 {
		mode = 0755
	}
	file, err := tree.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	copied, err := io.Copy(file, io.LimitReader(content, header.Size))
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if copied != header.Size {
		return fmt.Errorf("archive entry %q is truncated", header.Name)
	}
	return nil
}

func publish(root, prefix string) (returnErr error) {
	// A private temporary directory keeps concurrent or stale names from
	// redirecting the rename, which switches the version atomically.
	stage, err := os.MkdirTemp(root, ".activate-")
	if err != nil {
		return installError("Go toolchain activation could not be prepared", root, err)
	}
	defer func() {
		if err := os.RemoveAll(stage); err != nil {
			returnErr = errors.Join(returnErr, installError("Go toolchain activation directory could not be removed", stage, err))
		}
	}()
	link := filepath.Join(stage, "current")
	if err := os.Symlink(filepath.Base(prefix), link); err != nil {
		return installError("Go toolchain activation could not be prepared", link, err)
	}
	if err := os.Rename(link, filepath.Join(root, "current")); err != nil {
		return installError("Go toolchain could not be activated", root, err)
	}
	return nil
}

func verifyVersion(ctx context.Context, executable string) error {
	reported, err := godevice.Version(ctx, executable)
	if err != nil {
		return err
	}
	if reported != "go"+Version {
		return &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "Go toolchain reports an unexpected version",
			Fields: []diagnostic.Field{{Label: "executable", Value: executable}, {Label: "expected version", Value: "go" + Version}, {Label: "reported version", Value: reported}}}
	}
	return nil
}

// Resolve returns the managed go executable, or "" when none is installed so
// that device builds fall back to go on PATH.
func Resolve() (string, error) { return resolve(Root) }

func resolve(root string) (string, error) {
	current := filepath.Join(root, "current")
	if _, err := os.Lstat(current); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", installError("Go toolchain installation could not be inspected", current, err)
	}
	executable := filepath.Join(current, "go", "bin", "go")
	info, err := os.Stat(executable)
	if err != nil {
		return "", installError("managed Go toolchain is unavailable", executable, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return "", installError("managed Go toolchain is not runnable", executable, nil)
	}
	return executable, nil
}

func installError(summary, path string, cause error) error {
	code := diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		code = diagnostic.CodePermission
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Hint: "rerun 'sudo vm host setup --apply --device-builds'", Cause: cause}
}
