// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package ociregistry

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/NVIDIA/vmctl/internal/contentdigest"
	"github.com/NVIDIA/vmctl/internal/imageartifact"
	"golang.org/x/sync/errgroup"
)

// Whole layers are verified as they are encoded. Independently encoded parts
// must be hashed in logical order to preserve byte-stream content identities.
// Read the private encoded blobs, so verification covers exactly the bytes
// that will be uploaded even if the source disk changes during preparation.
func verifyPreparedParts(ctx context.Context, plans []physicalLayerPlan) error {
	group, groupContext := errgroup.WithContext(ctx)
	group.SetLimit(parallelLayerJobs)
	for start := 0; start < len(plans); {
		end := start + 1
		for end < len(plans) && plans[end].artifact.Hash == plans[start].artifact.Hash {
			end++
		}
		parts := plans[start:end]
		start = end
		if parts[0].whole {
			continue
		}
		group.Go(func() error { return verifyLayerParts(groupContext, parts) })
	}
	if err := group.Wait(); err != nil {
		return err
	}
	return ctx.Err()
}

func verifyLayerParts(ctx context.Context, parts []physicalLayerPlan) error {
	artifact := parts[0].artifact
	layer := imageartifact.Layer{Hash: artifact.Hash}
	algorithm, err := contentdigest.Algorithm(artifact.ContentDigest)
	if err != nil {
		return err
	}
	hasher, err := contentdigest.New(algorithm, artifact.SizeBytes)
	if err != nil {
		return err
	}
	for _, part := range parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		file, err := os.Open(part.archive) // #nosec G304 -- archive is fixed beneath the private transfer directory
		if err != nil {
			return fmt.Errorf("open prepared image layer part: %w", err)
		}
		_, readErr := imageartifact.ReadLayerPart(file, layer, part.part, part.size, hasher)
		if err := errors.Join(readErr, file.Close()); err != nil {
			return fmt.Errorf("verify prepared image layer %q part %d: %w", artifact.Hash, part.part, err)
		}
	}
	digest, err := hasher.Sum()
	if err != nil {
		return err
	}
	if digest != artifact.ContentDigest {
		return fmt.Errorf("prepared image layer digest is %s; expected %s", digest, artifact.ContentDigest)
	}
	return nil
}
