// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"text/tabwriter"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	vmnetwork "github.com/NVIDIA/vmctl/internal/network"
)

type networkLinkView struct {
	domain.NetworkLink
	Network       string                         `json:"network"`
	Runtime       domain.NetworkLinkRuntimeState `json:"runtime"`
	HostInterface string                         `json:"host_interface,omitempty"`
}

func (c *CLI) networkLink(_ context.Context, args []string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("network link command", "vm network link", "vm network link <create|list|inspect|reconcile|remove> [options]"))
	}
	return c.usageFail(unknownSubcommand("network link", args[0], "create, list, inspect, reconcile, or remove"))
}

func (c *CLI) networkLinkCreate(ctx context.Context, args []string, externalInterface, format string) int {
	if len(args) != 1 || externalInterface == "" || !validLinkFormat(format) {
		return c.usageFail(requiredInput("network and external interface", "vm network link create", "vm network link create --interface <interface> [--format text|json] <network>"))
	}
	service := c.networkApplicationService().Links
	if service.Create == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network link create capability is unavailable"})
	}
	response, err := service.Create(ctx, app.CreateNetworkLinkRequest{Network: args[0], Interface: externalInterface})
	if err != nil {
		return c.networkLinkFailure(err, "create", args[0], externalInterface)
	}
	return c.printNetworkLink(response.Observation, format)
}

func (c *CLI) networkLinkList(ctx context.Context, args []string, format string) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm network link list", args, "vm network link list"))
	}
	service := c.networkApplicationService().Links
	if service.List == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network link list capability is unavailable"})
	}
	response, err := service.List(ctx, app.ListNetworkLinksRequest{})
	if err != nil {
		return c.fail(err)
	}
	if format == "json" {
		links := make([]networkLinkView, 0, len(response.Observations))
		for _, observation := range response.Observations {
			links = append(links, linkView(observation))
		}
		return c.writeJSON(links)
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTable(w, "ID\tNETWORK\tINTERFACE\tBRIDGE\tSTATE\tRUNTIME")
	for _, observation := range response.Observations {
		c.printTablef(w, "%s\t%s\t%s\t%s\t%s\t%s\n", shortID(observation.Link.ID), observation.Network.Name,
			observation.Link.ExternalInterface, observation.Link.Bridge, observation.Link.DesiredState, observation.Observed)
	}
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) networkLinkInspect(ctx context.Context, args []string, format string) int {
	if len(args) != 1 || !validLinkFormat(format) {
		return c.usageFail(requiredInput("network link", "vm network link inspect", "vm network link inspect [--format text|json] <link|network>"))
	}
	service := c.networkApplicationService().Links
	if service.Inspect == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network link inspect capability is unavailable"})
	}
	response, err := service.Inspect(ctx, app.NetworkLinkTargetRequest{Target: args[0]})
	if err != nil {
		return c.fail(err)
	}
	return c.printNetworkLink(response.Observation, format)
}

func (c *CLI) networkLinkReconcile(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("network link", "vm network link reconcile", "vm network link reconcile <link|network>"))
	}
	service := c.networkApplicationService().Links
	if service.Reconcile == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network link reconcile capability is unavailable"})
	}
	response, err := service.Reconcile(ctx, app.NetworkLinkTargetRequest{Target: args[0]})
	if err != nil {
		return c.networkLinkFailure(err, "reconcile", args[0], "")
	}
	return c.printNetworkLink(response.Observation, "text")
}

func (c *CLI) networkLinkRemove(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("network link", "vm network link remove", "vm network link remove <link|network>"))
	}
	service := c.networkApplicationService().Links
	if service.Remove == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network link remove capability is unavailable"})
	}
	response, err := service.Remove(ctx, app.NetworkLinkTargetRequest{Target: args[0]})
	if err != nil {
		return c.networkLinkFailure(err, "remove", args[0], "")
	}
	c.printStdout(response.Observation.Network.Name)
	return 0
}

func validLinkFormat(format string) bool { return format == "text" || format == "json" }

func linkView(observation app.NetworkLinkObservation) networkLinkView {
	view := networkLinkView{NetworkLink: observation.Link, Network: observation.Network.Name, Runtime: observation.Observed}
	if observation.Export != nil {
		view.HostInterface = observation.Export.HostInterface
	}
	return view
}

func (c *CLI) printNetworkLink(observation app.NetworkLinkObservation, format string) int {
	view := linkView(observation)
	if format == "json" {
		return c.writeJSON(view)
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTablef(w, "NETWORK\t%s\nID\t%s\nSTATE\t%s\nRUNTIME\t%s\nEXTERNAL INTERFACE\t%s\nBRIDGE\t%s\nHOST INTERFACE\t%s\nMTU\t%d\n",
		observation.Network.Name, observation.Link.ID, observation.Link.DesiredState, observation.Observed,
		observation.Link.ExternalInterface, observation.Link.Bridge, valueOrDash(view.HostInterface), observation.Link.MTU)
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) networkLinkFailure(err error, command, target, externalInterface string) int {
	if structured := diagnostic.Primary(err); structured != nil && len(structured.Related) != 0 {
		return c.fail(err)
	}
	var privilege *vmnetwork.HostPrivilegeError
	if !errors.As(err, &privilege) {
		return c.fail(err)
	}
	executable, executableErr := os.Executable()
	if executableErr != nil {
		executable = "vm"
	}
	arguments := fmt.Sprintf("sudo %s --state-dir %s network link %s", shellArgument(executable), shellArgument(c.stateDirectory()), command)
	if command == "create" {
		arguments += " --interface " + shellArgument(externalInterface)
	}
	arguments += " " + shellArgument(target)
	return c.fail(&diagnostic.Error{
		Code: diagnostic.CodePermission, Summary: "host privileges are required to manage the network link",
		Fields: []diagnostic.Field{{Label: "network link", Value: target}, {Label: "required capability", Value: privilege.RequiredCapability()}},
		Hint:   "retry with '" + arguments + "'", Cause: err, Related: []error{executableErr},
	})
}
