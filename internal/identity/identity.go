// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package identity

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

type Identity struct {
	PrivateKeyPath string
	PublicKey      string
	// KnownHostsPath is set only when strict host key checking is enabled. It
	// is then the managed known_hosts file, and guest SSH verifies host keys
	// strictly against it. Empty keeps guest host keys unverified.
	KnownHostsPath string
}

// KnownHostsFile is the file of trusted guest host keys beside the managed
// identity. vm reads it only when strict host key checking is enabled and
// never writes it.
const KnownHostsFile = "identity.known_hosts"

// EnsureForGuestSSH returns the managed identity for guest SSH. Unless strict is
// set, guest host keys stay unverified and the known_hosts file is ignored even
// when it exists. With strict set, the known_hosts file must exist as a regular
// file; it then becomes the only source of trusted guest host keys.
func EnsureForGuestSSH(ctx context.Context, dir string, strict bool) (Identity, error) {
	id, err := Ensure(ctx, dir)
	if err != nil || !strict {
		return id, err
	}
	path, err := knownHostsPath(dir)
	if err != nil {
		return Identity{}, err
	}
	id.KnownHostsPath = path
	return id, nil
}

func Ensure(ctx context.Context, dir string) (Identity, error) {
	privatePath := filepath.Join(dir, "identity")
	publicPath := privatePath + ".pub"
	public, publicErr := os.ReadFile(publicPath) // #nosec G304 -- publicPath is fixed beneath the caller-provided identity state directory
	_, privateErr := os.Stat(privatePath)
	if publicErr == nil && privateErr == nil {
		return Identity{PrivateKeyPath: privatePath, PublicKey: string(public)}, nil
	}
	publicMissing, privateMissing := os.IsNotExist(publicErr), os.IsNotExist(privateErr)
	if publicErr != nil && !publicMissing {
		return Identity{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "managed SSH identity cannot be read", Fields: []diagnostic.Field{{Label: "expected path", Value: publicPath}}, Cause: publicErr}
	}
	if privateErr != nil && !privateMissing {
		return Identity{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "managed SSH identity cannot be inspected", Fields: []diagnostic.Field{{Label: "expected path", Value: privatePath}}, Cause: privateErr}
	}
	if publicMissing != privateMissing {
		missing := publicPath
		if privateMissing {
			missing = privatePath
		}
		return Identity{}, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "managed SSH identity is incomplete", Fields: []diagnostic.Field{{Label: "expected private key", Value: privatePath}, {Label: "expected public key", Value: publicPath}, {Label: "missing file", Value: missing}}, Hint: "restore the missing file or remove both files to generate a new identity"}
	}
	if err := action.Do(ctx, "create managed SSH identity directory", func() error {
		return os.MkdirAll(dir, 0o700)
	}); err != nil {
		return Identity{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "managed SSH identity directory cannot be written", Fields: []diagnostic.Field{{Label: "expected path", Value: dir}}, Hint: "verify ownership and permissions for the state directory", Cause: err}
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return Identity{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "managed SSH identity could not be generated", Cause: err}
	}
	encoded, err := marshalPrivate(public, private)
	if err != nil {
		return Identity{}, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "managed SSH identity could not be generated", Cause: err}
	}
	privatePEM := pem.EncodeToMemory(&pem.Block{Type: "OPENSSH PRIVATE KEY", Bytes: encoded})
	publicSSH := marshalPublic(public) + " vm-managed\n"
	if err := action.Do(ctx, "publish managed SSH private key", func() error {
		return writeAtomic(privatePath, privatePEM, 0o600)
	}); err != nil {
		matched, inspectErr := publishedFileMatches(privatePath, privatePEM, 0o600)
		if !matched {
			return Identity{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "managed SSH identity could not be installed", Fields: []diagnostic.Field{{Label: "expected path", Value: privatePath}}, Cause: diagnostic.WithRelated(err, inspectErr)}
		}
	}
	if err := action.Do(ctx, "publish managed SSH public key", func() error {
		return writeAtomic(publicPath, []byte(publicSSH), 0o644)
	}); err != nil {
		matched, inspectErr := publishedFileMatches(publicPath, []byte(publicSSH), 0o644)
		if !matched {
			return Identity{}, &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "managed SSH identity could not be installed", Fields: []diagnostic.Field{{Label: "expected path", Value: publicPath}}, Cause: diagnostic.WithRelated(err, inspectErr)}
		}
	}
	return Identity{PrivateKeyPath: privatePath, PublicKey: publicSSH}, nil
}

// knownHostsPath returns the managed known_hosts file that strict host key
// checking requires. It fails closed when the file is missing, is not a
// regular file, or cannot be inspected.
func knownHostsPath(dir string) (string, error) {
	path := filepath.Join(dir, KnownHostsFile)
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return "", &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "strict host key checking requires managed SSH known hosts", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Hint: "add the guests' host keys to that OpenSSH known_hosts file, or set ssh.strict-host-key-checking to false in .vm.cfg"}
	}
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "managed SSH known hosts cannot be inspected", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	if !info.Mode().IsRegular() {
		return "", &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "managed SSH known hosts is not a regular file", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Hint: "replace it with a regular OpenSSH known_hosts file"}
	}
	return path, nil
}

func marshalPublic(key ed25519.PublicKey) string {
	return "ssh-ed25519 " + base64.StdEncoding.EncodeToString(publicBlob(key))
}

func publicBlob(key ed25519.PublicKey) []byte {
	const name = "ssh-ed25519"
	wire := make([]byte, 4+len(name)+4+len(key))
	binary.BigEndian.PutUint32(wire[0:4], uint32(len(name)))
	copy(wire[4:], name)
	offset := 4 + len(name)
	binary.BigEndian.PutUint32(wire[offset:offset+4], uint32(len(key))) // #nosec G115 -- Ed25519 public keys have a fixed, small size
	copy(wire[offset+4:], key)
	return wire
}

func marshalPrivate(public ed25519.PublicKey, private ed25519.PrivateKey) ([]byte, error) {
	var checkBytes [4]byte
	if _, err := rand.Read(checkBytes[:]); err != nil {
		return nil, err
	}
	check := binary.BigEndian.Uint32(checkBytes[:])
	privateBlock := &bytes.Buffer{}
	for _, value := range []uint32{check, check} {
		if err := writeUint32(privateBlock, value); err != nil {
			return nil, err
		}
	}
	for _, value := range [][]byte{[]byte("ssh-ed25519"), public, private, []byte("vm-managed")} {
		if err := writeString(privateBlock, value); err != nil {
			return nil, err
		}
	}
	for padding := byte(1); privateBlock.Len()%8 != 0; padding++ {
		if err := privateBlock.WriteByte(padding); err != nil {
			return nil, err
		}
	}

	result := &bytes.Buffer{}
	if _, err := result.WriteString("openssh-key-v1\x00"); err != nil {
		return nil, err
	}
	for _, value := range [][]byte{[]byte("none"), []byte("none"), nil} {
		if err := writeString(result, value); err != nil {
			return nil, err
		}
	}
	if err := writeUint32(result, 1); err != nil {
		return nil, err
	}
	for _, value := range [][]byte{publicBlob(public), privateBlock.Bytes()} {
		if err := writeString(result, value); err != nil {
			return nil, err
		}
	}
	return result.Bytes(), nil
}

func writeString(buffer *bytes.Buffer, value []byte) error {
	length, err := uint32Length(len(value))
	if err != nil {
		return err
	}
	if err := writeUint32(buffer, length); err != nil {
		return err
	}
	_, err = buffer.Write(value)
	return err
}

func uint32Length(length int) (uint32, error) {
	if length < 0 {
		return 0, fmt.Errorf("ssh key field has a negative size: %d bytes", length)
	}
	if uint64(length) > uint64(^uint32(0)) { // #nosec G115 -- length is nonnegative after the check above
		return 0, fmt.Errorf("ssh key field is too large: %d bytes", length)
	}
	return uint32(length), nil // #nosec G115 -- the range checks above guarantee this conversion
}

func writeUint32(buffer *bytes.Buffer, value uint32) error {
	var encoded [4]byte
	binary.BigEndian.PutUint32(encoded[:], value)
	_, err := buffer.Write(encoded[:])
	return err
}

func writeAtomic(path string, data []byte, mode os.FileMode) (returnErr error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".identity-*")
	if err != nil {
		return fmt.Errorf("create temporary identity: %w", err)
	}
	name := tmp.Name()
	defer func() {
		if cleanupErr := os.Remove(name); cleanupErr != nil && !os.IsNotExist(cleanupErr) {
			if returnErr == nil {
				returnErr = fmt.Errorf("remove temporary identity: %w", cleanupErr)
			} else {
				returnErr = diagnostic.WithRelated(returnErr, cleanupErr)
			}
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		return diagnostic.WithRelated(err, tmp.Close())
	}
	if _, err := tmp.Write(data); err != nil {
		return diagnostic.WithRelated(err, tmp.Close())
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("install identity: %w", err)
	}
	return nil
}

func publishedFileMatches(path string, data []byte, mode os.FileMode) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != mode.Perm() {
		return false, nil
	}
	contents, err := os.ReadFile(path) // #nosec G304 -- path is the managed identity file whose type and mode were just validated
	if err != nil {
		return false, err
	}
	return bytes.Equal(contents, data), nil
}
