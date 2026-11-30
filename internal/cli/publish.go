// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func (c *CLI) publish(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "publication is required", Fields: []diagnostic.Field{{Label: "command", Value: "vm publish"}, {Label: "usage", Value: "vm publish " + publishUsage}}})
	}
	if !strings.Contains(args[0], ":") {
		return c.networkExport(ctx, args, "text")
	}
	publication, target, err := parsePublication(args[0], true)
	if err != nil {
		return c.fail(err)
	}
	service := c.machineApplicationService()
	if service.Publish == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine publish capability is unavailable"})
	}
	response, err := service.Publish(ctx, app.PublishMachinePortRequest{Target: target, Publication: publication})
	if err != nil {
		return c.fail(err)
	}
	result := response.Result
	c.printStdoutf("%s -> %s:%d/%s\n", result.Publication.Endpoint().HostPort(), result.Machine.Name, result.Publication.GuestPort, result.Publication.Protocol)
	return 0
}

func (c *CLI) unpublish(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network or host endpoint is required", Fields: []diagnostic.Field{{Label: "command", Value: "vm unpublish"}, {Label: "usage", Value: "vm unpublish " + unpublishUsage}}})
	}
	if _, err := strconv.Atoi(args[0]); err != nil && !strings.ContainsAny(args[0], ":/") {
		return c.networkHide(ctx, args)
	}
	value, protocol, err := splitPublicationProtocol(args[0])
	if err != nil {
		return c.fail(err)
	}
	endpoint, err := parsePublicationEndpoint(value, protocol)
	if err != nil {
		return c.fail(err)
	}
	service := c.machineApplicationService()
	if service.Unpublish == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine unpublish capability is unavailable"})
	}
	response, err := service.Unpublish(ctx, app.UnpublishMachinePortRequest{Endpoint: endpoint})
	if err != nil {
		return c.fail(err)
	}
	result := response.Result
	c.printStdoutf("%s/%s\n", result.Publication.Endpoint().HostPort(), result.Publication.Protocol)
	return 0
}

type publicationView struct {
	Machine   string `json:"machine"`
	MachineID string `json:"machine_id"`
	domain.PortPublication
}

func (c *CLI) publishList(ctx context.Context, args []string, format string) int {
	if len(args) > 1 {
		return c.usageFail(unexpectedArguments("vm publish list", args[1:], "vm publish list [--format text|json] [machine]"))
	}
	target := ""
	if len(args) == 1 {
		target = args[0]
	}
	service := c.machineApplicationService()
	if service.ListPublications == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine publication list capability is unavailable"})
	}
	response, err := service.ListPublications(ctx, app.ListMachinePublicationsRequest{Target: target})
	if err != nil {
		return c.fail(err)
	}
	if format == "json" {
		rows := make([]publicationView, 0, len(response.Results))
		for _, result := range response.Results {
			rows = append(rows, publicationView{Machine: result.Machine.Name, MachineID: result.Machine.ID, PortPublication: result.Publication})
		}
		return c.writeJSON(rows)
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTable(w, "HOST\tMACHINE\tGUEST\tPROTOCOL")
	for _, result := range response.Results {
		publication := result.Publication
		c.printTablef(w, "%s\t%s\t%d\t%s\n", publication.Endpoint().HostPort(), result.Machine.Name, publication.GuestPort, publication.Protocol)
	}
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}
