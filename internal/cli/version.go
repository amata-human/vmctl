// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/NVIDIA/vmctl/internal/buildinfo"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"github.com/NVIDIA/vmctl/internal/ociregistry"
	"github.com/NVIDIA/vmctl/internal/pairing"
	"github.com/NVIDIA/vmctl/internal/stack"
	"github.com/NVIDIA/vmctl/internal/state"
)

type supportedFormats struct {
	Stack            []string `json:"stack"`
	StateSchema      int      `json:"stateSchema"`
	ImageArtifact    []string `json:"imageArtifact"`
	ImageRegistry    []string `json:"imageRegistry"`
	ImageIdentity    []int    `json:"imageIdentity"`
	NetworkPairToken []string `json:"networkPairToken"`
}

type versionDocument struct {
	buildinfo.Info
	Formats supportedFormats `json:"formats"`
}

func currentFormats() supportedFormats {
	return supportedFormats{
		Stack:         []string{stack.FormatVersion, stack.FormatVersionV2, stack.FormatVersionV3, stack.FormatVersionV4, stack.FormatVersionV5, stack.FormatVersionV6, stack.FormatVersionV7, stack.FormatVersionV1},
		StateSchema:   state.SchemaVersion(),
		ImageArtifact: []string{imageartifact.LegacySchema, imageartifact.Schema},
		ImageRegistry: []string{
			ociregistry.LegacyRegistryArtifactSchema,
			ociregistry.RegistryV2ArtifactSchema,
			ociregistry.ArtifactSchema,
		},
		ImageIdentity: []int{imageartifact.LegacyIdentityVersion, imageartifact.LayeredIdentityVersion, imageartifact.CPUModelIdentityVersion, imageartifact.IdentityVersion},
		NetworkPairToken: []string{
			strings.TrimSuffix(pairing.OfferPrefix, ":"),
			strings.TrimSuffix(pairing.ResponsePrefix, ":"),
		},
	}
}

func (c *CLI) printVersion(format string) int {
	document := versionDocument{Info: c.BuildInfo, Formats: currentFormats()}
	switch format {
	case "text":
		dirty := "unknown"
		if document.Dirty != nil {
			dirty = fmt.Sprintf("%t", *document.Dirty)
		}
		formats := document.Formats
		c.printStdoutf("vm %s\n", document.Version)
		c.printStdoutf("revision: %s\n", document.Revision)
		c.printStdoutf("build time: %s\n", document.BuildTime)
		c.printStdoutf("dirty: %s\n", dirty)
		c.printStdoutf("stack formats: %s\n", strings.Join(formats.Stack, ", "))
		c.printStdoutf("state schema: %d\n", formats.StateSchema)
		c.printStdoutf("image artifacts: %s\n", strings.Join(formats.ImageArtifact, ", "))
		c.printStdoutf("image registries: %s\n", strings.Join(formats.ImageRegistry, ", "))
		identities := make([]string, len(formats.ImageIdentity))
		for index, identity := range formats.ImageIdentity {
			identities[index] = fmt.Sprintf("%d", identity)
		}
		c.printStdoutf("image identities: %s\n", strings.Join(identities, ", "))
		c.printStdoutf("network pair tokens: %s\n", strings.Join(formats.NetworkPairToken, ", "))
		return 0
	case "json":
		if err := json.NewEncoder(c.Stdout).Encode(document); err != nil {
			return c.fail(outputWriteError("standard output", err))
		}
		return 0
	default:
		return c.usageFail(&diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "version output format is invalid",
			Fields: []diagnostic.Field{{Label: "format", Value: format}, {Label: "supported formats", Value: "text, json"}},
		})
	}
}
