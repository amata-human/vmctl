// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

func (c *CLI) volumeApplicationService() app.VolumeService { return c.application.Volumes }

func (c *CLI) volumeList(ctx context.Context, args []string, format string) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm volume ls", args, "vm volume ls [--format text|json]"))
	}
	service := c.volumeApplicationService()
	if service.List == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "volume list capability is unavailable"})
	}
	response, err := service.List(ctx, app.ListVolumesRequest{})
	if err != nil {
		return c.fail(err)
	}
	if format == "json" {
		return c.writeJSON(nonNilList(response.Volumes))
	}
	if format != "text" {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "volume output format is invalid", Fields: []diagnostic.Field{{Label: "received format", Value: format}, {Label: "supported formats", Value: "text or json"}}})
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTable(w, "ID\tNAME\tTYPE\tSIZE\tSTATE\tATTACHED\tPATH")
	for _, volume := range response.Volumes {
		attached := volume.AttachedMachineName
		if attached == "" {
			attached = "-"
		}
		c.printTablef(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", shortReferenceForVolume(volume.ID), oneLine(volume.Name), volume.Type, formatIECBytes(volume.SizeBytes), volume.Phase, oneLine(attached), volume.Path)
	}
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

func shortReferenceForVolume(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

func (c *CLI) volumeInspect(ctx context.Context, args []string, format string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("volume", "vm volume inspect", "vm volume inspect [--format text|json] <volume>"))
	}
	service := c.volumeApplicationService()
	if service.Inspect == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "volume inspection capability is unavailable"})
	}
	response, err := service.Inspect(ctx, app.VolumeTargetRequest{Target: args[0]})
	if err != nil {
		return c.fail(err)
	}
	if format == "json" {
		return c.writeJSON(response.Volume)
	}
	if format != "text" {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "volume output format is invalid", Fields: []diagnostic.Field{{Label: "received format", Value: format}, {Label: "supported formats", Value: "text or json"}}})
	}
	volume := response.Volume
	attached := volume.AttachedMachineName
	if attached == "" {
		attached = "-"
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTablef(w, "ID\t%s\nNAME\t%s\nTYPE\t%s\nSIZE\t%s\nSTATE\t%s\nSTACK\t%s\nCONTENT SHA-256\t%s\nBMC OWNER\t%s\nTARGET OWNER\t%s\nATTACHED\t%s\nPATH\t%s\nCREATED\t%s\n",
		volume.ID, oneLine(volume.Name), volume.Type, formatIECBytes(volume.SizeBytes), volume.Phase, dashIfBlank(volume.Stack), dashIfBlank(volume.ContentSHA256),
		ownedMachineLabel(volume.OwnerBMCMachineName, volume.OwnerBMCMachineID), ownedMachineLabel(volume.OwnerTargetName, volume.OwnerTargetID),
		oneLine(attached), volume.Path, volume.CreatedAt.UTC().Format(time.RFC3339))
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

func ownedMachineLabel(name, id string) string {
	if name == "" || id == "" {
		return "-"
	}
	return oneLine(name) + " (" + shortReferenceForVolume(id) + ")"
}

func dashIfBlank(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return oneLine(value)
}

func (c *CLI) volumeRemove(ctx context.Context, args []string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("volume", "vm volume rm", "vm volume rm <volume> [volume...]"))
	}
	service := c.volumeApplicationService()
	if service.Remove == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "volume removal capability is unavailable"})
	}
	response, err := service.Remove(ctx, app.RemoveVolumesRequest{Targets: args})
	for _, volume := range response.Volumes {
		c.printStdout(volume.ID)
	}
	if err != nil {
		return c.fail(err)
	}
	return 0
}
