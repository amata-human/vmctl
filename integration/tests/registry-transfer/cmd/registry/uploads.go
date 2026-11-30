// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	cryptorand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	registryserver "github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

var (
	uploadIDPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	sha256HexPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type streamingDiskBlobStore struct {
	root    *os.Root
	uploads *os.Root
}

func newStreamingDiskBlobStore(storage string) (*streamingDiskBlobStore, error) {
	uploadDir := filepath.Join(storage, ".uploads")
	if err := os.MkdirAll(uploadDir, 0o700); err != nil {
		return nil, fmt.Errorf("create registry upload storage: %w", err)
	}
	root, err := os.OpenRoot(storage)
	if err != nil {
		return nil, fmt.Errorf("open registry blob storage: %w", err)
	}
	uploads, err := os.OpenRoot(uploadDir)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("open registry upload storage: %w", err), root.Close())
	}
	return &streamingDiskBlobStore{root: root, uploads: uploads}, nil
}

func (s *streamingDiskBlobStore) Close() error {
	return errors.Join(s.uploads.Close(), s.root.Close())
}

func (s *streamingDiskBlobStore) Stat(ctx context.Context, _ string, hash v1.Hash) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	path, err := registryBlobPath(hash)
	if err != nil {
		return 0, registryserver.ErrNotFound
	}
	info, err := s.root.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, registryserver.ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (s *streamingDiskBlobStore) Get(ctx context.Context, _ string, hash v1.Hash) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path, err := registryBlobPath(hash)
	if err != nil {
		return nil, registryserver.ErrNotFound
	}
	file, err := s.root.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, registryserver.ErrNotFound
	}
	return file, err
}

func (s *streamingDiskBlobStore) Put(ctx context.Context, _ string, hash v1.Hash, contents io.ReadCloser) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	uploadID, err := newUploadID()
	if err != nil {
		return err
	}
	file, err := s.uploads.OpenFile(uploadID, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create monolithic registry upload: %w", err)
	}
	hasher := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(file, hasher), contents)
	if copyErr == nil {
		copyErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr := errors.Join(copyErr, closeErr); writeErr != nil {
		removeErr := s.removeUpload(uploadID)
		return errors.Join(fmt.Errorf("write monolithic registry upload: %w", writeErr), removeErr)
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(err, s.removeUpload(uploadID))
	}
	observed := v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(hasher.Sum(nil))}
	if observed != hash {
		return errors.Join(fmt.Errorf("registry upload digest is %s; expected %s", observed, hash), s.removeUpload(uploadID))
	}
	return s.publishUpload(uploadID, hash)
}

func (s *streamingDiskBlobStore) Delete(ctx context.Context, _ string, hash v1.Hash) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := registryBlobPath(hash)
	if err != nil {
		return registryserver.ErrNotFound
	}
	if err := s.root.Remove(path); errors.Is(err, os.ErrNotExist) {
		return registryserver.ErrNotFound
	} else {
		return err
	}
}

func (s *streamingDiskBlobStore) commitUpload(ctx context.Context, uploadID string, hash v1.Hash, tail io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := s.uploads.OpenFile(uploadID, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open partial registry upload: %w", err)
	}
	_, writeErr := io.Copy(file, tail)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	closeErr := file.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return fmt.Errorf("finish registry upload: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	observed, err := s.uploadDigest(uploadID)
	if err != nil {
		return err
	}
	if observed != hash {
		return errors.Join(fmt.Errorf("registry upload digest is %s; expected %s", observed, hash), s.removeUpload(uploadID))
	}
	return s.publishUpload(uploadID, hash)
}

func (s *streamingDiskBlobStore) uploadDigest(uploadID string) (_ v1.Hash, returnErr error) {
	file, err := s.uploads.Open(uploadID)
	if err != nil {
		return v1.Hash{}, fmt.Errorf("open registry upload for verification: %w", err)
	}
	defer func() { returnErr = errors.Join(returnErr, file.Close()) }()
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return v1.Hash{}, fmt.Errorf("verify registry upload: %w", err)
	}
	return v1.Hash{Algorithm: "sha256", Hex: hex.EncodeToString(hasher.Sum(nil))}, nil
}

func (s *streamingDiskBlobStore) publishUpload(uploadID string, hash v1.Hash) error {
	path, err := registryBlobPath(hash)
	if err != nil {
		return errors.Join(err, s.removeUpload(uploadID))
	}
	if err := s.root.MkdirAll(hash.Algorithm, 0o700); err != nil {
		return fmt.Errorf("create registry blob directory: %w", err)
	}
	if err := s.root.Rename(filepath.Join(".uploads", uploadID), path); err != nil {
		return fmt.Errorf("publish registry blob: %w", err)
	}
	return nil
}

func (s *streamingDiskBlobStore) removeUpload(uploadID string) error {
	if err := s.uploads.Remove(uploadID); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove registry upload: %w", err)
	}
	return nil
}

func registryBlobPath(hash v1.Hash) (string, error) {
	if hash.Algorithm != "sha256" || !sha256HexPattern.MatchString(hash.Hex) {
		return "", errors.New("registry blob digest is invalid")
	}
	return filepath.Join(hash.Algorithm, hash.Hex), nil
}

func newUploadID() (string, error) {
	random := make([]byte, 16)
	if _, err := cryptorand.Read(random); err != nil {
		return "", fmt.Errorf("allocate registry upload identity: %w", err)
	}
	return hex.EncodeToString(random), nil
}

type streamingUploadHandler struct {
	next  http.Handler
	store *streamingDiskBlobStore
}

func newStreamingUploadHandler(next http.Handler, store *streamingDiskBlobStore) *streamingUploadHandler {
	return &streamingUploadHandler{next: next, store: store}
}

func (h *streamingUploadHandler) Close() error {
	return h.store.Close()
}

func (h *streamingUploadHandler) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	repository, uploadID, ok := registryUpload(request.URL.Path)
	if !ok {
		h.next.ServeHTTP(response, request)
		return
	}
	var err error
	switch request.Method {
	case http.MethodPatch:
		err = h.patch(response, request, uploadID)
	case http.MethodPut:
		err = h.commit(response, request, repository, uploadID)
	case http.MethodDelete:
		err = h.cancel(response, uploadID)
	default:
		h.next.ServeHTTP(response, request)
		return
	}
	if err != nil {
		http.Error(response, err.Error(), http.StatusInternalServerError)
	}
}

func (h *streamingUploadHandler) patch(response http.ResponseWriter, request *http.Request, uploadID string) error {
	flags := os.O_CREATE | os.O_EXCL | os.O_WRONLY
	start := int64(0)
	if contentRange := request.Header.Get("Content-Range"); contentRange != "" {
		var err error
		start, err = uploadRangeStart(contentRange)
		if err != nil {
			return err
		}
		info, err := h.store.uploads.Stat(uploadID)
		if err != nil {
			return fmt.Errorf("inspect partial registry upload: %w", err)
		}
		if info.Size() != start {
			return fmt.Errorf("registry upload range starts at %d; expected %d", start, info.Size())
		}
		flags = os.O_APPEND | os.O_WRONLY
	}
	file, err := h.store.uploads.OpenFile(uploadID, flags, 0o600)
	if err != nil {
		return fmt.Errorf("open registry upload: %w", err)
	}
	written, copyErr := io.Copy(file, request.Body)
	if copyErr == nil {
		copyErr = file.Sync()
	}
	closeErr := file.Close()
	if writeErr := errors.Join(copyErr, closeErr); writeErr != nil {
		return fmt.Errorf("write registry upload: %w", writeErr)
	}
	end := start + written - 1
	if end < 0 {
		end = 0
	}
	response.Header().Set("Location", request.URL.Path)
	response.Header().Set("Range", fmt.Sprintf("0-%d", end))
	response.WriteHeader(http.StatusAccepted)
	return nil
}

func (h *streamingUploadHandler) commit(response http.ResponseWriter, request *http.Request, repository, uploadID string) error {
	wanted, err := v1.NewHash(request.URL.Query().Get("digest"))
	if err != nil || wanted.Algorithm != "sha256" {
		return errors.New("registry upload digest is invalid")
	}
	if err := h.store.commitUpload(request.Context(), uploadID, wanted, request.Body); err != nil {
		return err
	}
	response.Header().Set("Docker-Content-Digest", wanted.String())
	response.Header().Set("Location", "/v2/"+repository+"/blobs/"+wanted.String())
	response.WriteHeader(http.StatusCreated)
	return nil
}

func (h *streamingUploadHandler) cancel(response http.ResponseWriter, uploadID string) error {
	if err := h.store.removeUpload(uploadID); err != nil {
		return fmt.Errorf("remove canceled registry upload: %w", err)
	}
	response.WriteHeader(http.StatusAccepted)
	return nil
}

func registryUpload(path string) (repository, uploadID string, ok bool) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 5 || parts[0] != "v2" || parts[len(parts)-3] != "blobs" || parts[len(parts)-2] != "uploads" {
		return "", "", false
	}
	uploadID = parts[len(parts)-1]
	if !uploadIDPattern.MatchString(uploadID) {
		return "", "", false
	}
	repository = strings.Join(parts[1:len(parts)-3], "/")
	return repository, uploadID, repository != ""
}

func uploadRangeStart(contentRange string) (int64, error) {
	startText, endText, ok := strings.Cut(contentRange, "-")
	if !ok || startText == "" || endText == "" {
		return 0, errors.New("registry upload content range is invalid")
	}
	start, err := strconv.ParseInt(startText, 10, 64)
	if err != nil || start < 0 {
		return 0, errors.New("registry upload content range is invalid")
	}
	end, err := strconv.ParseInt(endText, 10, 64)
	if err != nil || end < start {
		return 0, errors.New("registry upload content range is invalid")
	}
	return start, nil
}
