// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
)

const maximumInspectionResponseSize = 1 << 20

var (
	repositoryPattern = regexp.MustCompile(`^[a-z0-9]+(?:[._-][a-z0-9]+)*(?:/[a-z0-9]+(?:[._-][a-z0-9]+)*)*$`)
	referencePattern  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._-]{0,127}$`)
)

type inspectionLayer struct {
	SizeBytes int64 `json:"sizeBytes"`
	BlobCount int   `json:"blobCount"`
}

type inspectionResult struct {
	Schema            string            `json:"schema"`
	ChunkSizeBytes    int64             `json:"chunkSizeBytes"`
	LogicalLayerCount int               `json:"logicalLayerCount"`
	PhysicalBlobCount int               `json:"physicalBlobCount"`
	Layers            []inspectionLayer `json:"layers"`
}

type inspectionManifestV3 struct {
	Schema         string `json:"schema"`
	TopHash        string `json:"topHash"`
	ChunkSizeBytes int64  `json:"chunkSizeBytes"`
	Layers         []struct {
		Metadata  imageartifact.Layer `json:"metadata"`
		BlobCount int                 `json:"blobCount"`
	} `json:"layers"`
}

func inspectRegistry(arguments []string, stdin io.Reader, stdout io.Writer) error {
	settings := struct {
		registry      string
		repository    string
		reference     string
		username      string
		passwordStdin bool
	}{}
	flags := flag.NewFlagSet("vm-integration-registry inspect", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&settings.registry, "registry", "", "registry base URL")
	flags.StringVar(&settings.repository, "repository", "", "registry repository")
	flags.StringVar(&settings.reference, "reference", "", "manifest tag")
	flags.StringVar(&settings.username, "username", "", "basic-auth username")
	flags.BoolVar(&settings.passwordStdin, "password-stdin", false, "read the basic-auth password from stdin")
	if err := flags.Parse(arguments); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return fmt.Errorf("unexpected registry inspection argument %q", flags.Arg(0))
	}
	base, err := inspectionBaseURL(settings.registry)
	if err != nil {
		return err
	}
	if !repositoryPattern.MatchString(settings.repository) {
		return errors.New("registry inspection repository is invalid")
	}
	if !referencePattern.MatchString(settings.reference) {
		return errors.New("registry inspection reference is invalid")
	}
	if settings.username == "" || !settings.passwordStdin {
		return errors.New("registry inspection credentials are required")
	}
	password, err := inspectionPassword(stdin)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 30 * time.Second}
	manifestURL := *base
	manifestURL.Path = "/v2/" + settings.repository + "/manifests/" + settings.reference
	manifest := v1.Manifest{}
	if err := fetchRegistryJSON(client, manifestURL.String(), settings.username, password, []string{
		"application/vnd.oci.image.manifest.v1+json",
		"application/vnd.docker.distribution.manifest.v2+json",
	}, &manifest); err != nil {
		return fmt.Errorf("read registry manifest: %w", err)
	}
	configURL := *base
	configURL.Path = "/v2/" + settings.repository + "/blobs/" + manifest.Config.Digest.String()
	config := v1.ConfigFile{}
	if err := fetchRegistryJSON(client, configURL.String(), settings.username, password, nil, &config); err != nil {
		return fmt.Errorf("read registry image config: %w", err)
	}
	labels := config.Config.Labels
	if labels[ociregistry.LabelArtifactSchema] != ociregistry.ArtifactSchema {
		return fmt.Errorf("registry image schema is %q; expected %q", labels[ociregistry.LabelArtifactSchema], ociregistry.ArtifactSchema)
	}
	chain := inspectionManifestV3{}
	if err := decodeInspectionJSON([]byte(labels[ociregistry.LabelArtifactManifest]), &chain); err != nil {
		return fmt.Errorf("decode registry vm manifest: %w", err)
	}
	if chain.Schema != ociregistry.ArtifactSchema {
		return fmt.Errorf("registry vm manifest schema is %q; expected %q", chain.Schema, ociregistry.ArtifactSchema)
	}
	result := inspectionResult{
		Schema: chain.Schema, ChunkSizeBytes: chain.ChunkSizeBytes,
		LogicalLayerCount: len(chain.Layers), Layers: make([]inspectionLayer, len(chain.Layers)),
	}
	for index, layer := range chain.Layers {
		if layer.BlobCount < 1 {
			return fmt.Errorf("registry logical layer %d has invalid blob count %d", index, layer.BlobCount)
		}
		result.Layers[index] = inspectionLayer{SizeBytes: layer.Metadata.Disk.SizeBytes, BlobCount: layer.BlobCount}
		result.PhysicalBlobCount += layer.BlobCount
	}
	if len(manifest.Layers) != result.PhysicalBlobCount {
		return fmt.Errorf("registry manifest has %d blobs; vm metadata declares %d", len(manifest.Layers), result.PhysicalBlobCount)
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(result); err != nil {
		return fmt.Errorf("write registry inspection: %w", err)
	}
	return nil
}

func inspectionBaseURL(raw string) (*url.URL, error) {
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return nil, errors.New("registry inspection URL is invalid")
	}
	return parsed, nil
}

func inspectionPassword(input io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(input, 4097))
	if err != nil {
		return "", fmt.Errorf("read registry inspection password: %w", err)
	}
	if len(data) > 4096 {
		return "", errors.New("registry inspection password is too long")
	}
	password := strings.TrimSuffix(string(data), "\n")
	password = strings.TrimSuffix(password, "\r")
	if password == "" || strings.ContainsAny(password, "\r\n\x00") {
		return "", errors.New("registry inspection password must be one non-empty line")
	}
	return password, nil
}

func fetchRegistryJSON(client *http.Client, endpoint, username, password string, accept []string, target any) error {
	request, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	request.SetBasicAuth(username, password)
	if len(accept) != 0 {
		request.Header.Set("Accept", strings.Join(accept, ", "))
	}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, maximumInspectionResponseSize+1))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil {
		return errors.Join(readErr, closeErr)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("registry returned HTTP %d", response.StatusCode)
	}
	if len(data) > maximumInspectionResponseSize {
		return errors.New("registry response is too large")
	}
	return decodeInspectionJSON(data, target)
}

func decodeInspectionJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return errors.New("JSON response has trailing data")
	}
	return nil
}
