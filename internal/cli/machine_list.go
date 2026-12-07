// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/machineview"
	urfavecli "github.com/urfave/cli/v3"
)

type machineListJSON struct {
	Machines []domain.Machine `json:"machines"`
}

func (c *CLI) list(ctx context.Context, command *urfavecli.Command) int {
	args := command.Args().Slice()
	if len(args) > 1 {
		return c.usageFail(unexpectedArguments(command.FullName(), args, command.FullName()+" [machine] [-a] [-q] [--columns <columns>] [--format text|json]"))
	}
	quiet := command.Bool("quiet")
	format := command.String("format")
	columnsSet := command.IsSet("columns")
	if format != "text" && format != "json" {
		return c.usageFail(&diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "machine list output format is invalid",
			Fields: []diagnostic.Field{{Label: "command", Value: command.FullName()}, {Label: "received format", Value: format}, {Label: "expected", Value: "text or json"}},
		})
	}
	if quiet && columnsSet {
		return c.usageFail(incompatibleMachineListOptions(command.FullName(), "--quiet", "--columns"))
	}
	if quiet && format == "json" {
		return c.usageFail(incompatibleMachineListOptions(command.FullName(), "--quiet", "--format json"))
	}
	if format == "json" && columnsSet {
		return c.usageFail(incompatibleMachineListOptions(command.FullName(), "--format json", "--columns"))
	}

	columns := machineview.Default()
	if columnsSet {
		parsed, err := machineview.ParseCSV(command.String("columns"))
		if err != nil {
			return c.usageFail(invalidMachineListColumns(command.FullName(), command.String("columns"), err))
		}
		columns = parsed
	} else if len(c.psColumns) != 0 && !quiet && format == "text" {
		columns = append([]machineview.Column(nil), c.psColumns...)
	}

	service := c.machineApplicationService()
	if service.List == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine list capability is unavailable"})
	}
	observeDisks := (format == "json" && !command.Bool("no-disk")) || (format == "text" && machineview.RequiresDisk(columns))
	var target string
	if len(args) == 1 {
		target = args[0]
	}
	response, err := service.List(ctx, app.ListMachinesRequest{Target: target, OnlyActive: target == "" && !command.Bool("all"), ObserveDisks: observeDisks})
	if err != nil {
		return c.fail(err)
	}
	if quiet {
		for _, machine := range response.Machines {
			c.printStdout(machine.ID)
		}
		return 0
	}
	if format == "json" {
		machines := response.Machines
		if machines == nil {
			machines = []domain.Machine{}
		}
		return c.writeJSON(machineListJSON{Machines: machines})
	}
	return c.printMachineTable(response.Machines, columns)
}

func incompatibleMachineListOptions(command, first, second string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "machine list options are incompatible",
		Fields: []diagnostic.Field{{Label: "command", Value: command}, {Label: "first option", Value: first}, {Label: "incompatible option", Value: second}},
		Hint:   "remove one of the incompatible options and retry",
	}
}

func invalidMachineListColumns(command, received string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "machine list columns are invalid",
		Fields: []diagnostic.Field{
			{Label: "command", Value: command},
			{Label: "received columns", Value: received},
			{Label: "problem", Value: cause.Error()},
			{Label: "supported columns", Value: strings.Join(machineview.Names(machineview.Supported()), ",")},
		},
		Hint: "provide a comma-separated list of unique supported columns", Cause: cause,
	}
}

func (c *CLI) printMachineTable(machines []domain.Machine, columns []machineview.Column) int {
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	headings := make([]string, len(columns))
	for index, column := range columns {
		headings[index] = machineColumnHeading(column)
	}
	c.printTable(w, strings.Join(headings, "\t"))
	now := c.now()
	for _, machine := range machines {
		values := make([]string, len(columns))
		for index, column := range columns {
			values[index] = machineColumnValue(machine, column, now)
		}
		c.printTable(w, strings.Join(values, "\t"))
	}
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

func machineColumnHeading(column machineview.Column) string {
	switch column {
	case machineview.ColumnID:
		return "ID"
	case machineview.ColumnName:
		return "NAME"
	case machineview.ColumnImage:
		return "IMAGE"
	case machineview.ColumnCreated:
		return "CREATED"
	case machineview.ColumnStatus:
		return "STATUS"
	case machineview.ColumnState:
		return "LAST KNOWN"
	case machineview.ColumnDesired:
		return "DESIRED"
	case machineview.ColumnReconciled:
		return "RECONCILED"
	case machineview.ColumnHealth:
		return "HEALTH"
	case machineview.ColumnCPUs:
		return "CPUS"
	case machineview.ColumnMemory:
		return "MEMORY"
	case machineview.ColumnDiskUsed:
		return "DISK USED"
	case machineview.ColumnDiskCapacity:
		return "DISK CAPACITY"
	case machineview.ColumnNetworks:
		return "NETWORKS"
	case machineview.ColumnIPs:
		return "IPS"
	default:
		return strings.ToUpper(string(column))
	}
}

func machineColumnValue(machine domain.Machine, column machineview.Column, now time.Time) string {
	if column == machineview.ColumnMachineType {
		return machine.MachineType
	}
	if column == machineview.ColumnQEMU || column == machineview.ColumnQEMUBuild {
		identity := machine.QEMU
		if machine.Runtime != nil {
			identity = machine.Runtime.QEMU
		}
		if identity == nil {
			return "unknown"
		}
		if column == machineview.ColumnQEMU {
			return identity.Version
		}
		return identity.BuildID
	}
	switch column {
	case machineview.ColumnID:
		return shortID(machine.ID)
	case machineview.ColumnName:
		return machine.Name
	case machineview.ColumnImage:
		return valueOrDash(machine.Image)
	case machineview.ColumnCreated:
		if machine.CreatedAt.IsZero() {
			return "-"
		}
		return machine.CreatedAt.UTC().Format(time.RFC3339)
	case machineview.ColumnStatus:
		return machineStatus(machine, now)
	case machineview.ColumnState:
		if machine.LastObservedState != "" {
			return string(machine.LastObservedState)
		}
		return string(machine.State)
	case machineview.ColumnDesired:
		return valueOrDash(string(machine.DesiredState))
	case machineview.ColumnReconciled:
		age := "never"
		if machine.LastReconciledAt != nil {
			age = conciseDuration(now.Sub(*machine.LastReconciledAt)) + " ago"
		}
		if machine.ReconcileFailures > 0 {
			return fmt.Sprintf("%s (retrying, failures=%d)", age, machine.ReconcileFailures)
		}
		return age
	case machineview.ColumnHealth:
		if machine.HealthObservation == nil {
			return "unknown"
		}
		return fmt.Sprintf("%s (%s ago)", machine.HealthObservation.Status, now.Sub(machine.HealthObservation.ObservedAt).Round(time.Second))
	case machineview.ColumnCPUs:
		return strconv.Itoa(machine.CPUs)
	case machineview.ColumnMemory:
		return strconv.Itoa(machine.MemoryMiB) + "MiB"
	case machineview.ColumnDiskUsed:
		if machine.Disk == nil {
			return "-"
		}
		return formatIECBytes(machine.Disk.AllocatedSizeBytes)
	case machineview.ColumnDiskCapacity:
		if machine.Disk == nil {
			return "-"
		}
		return formatIECBytes(machine.Disk.VirtualSizeBytes)
	case machineview.ColumnNetworks:
		return machineNetworks(machine)
	case machineview.ColumnIPs:
		return machineIPs(machine)
	default:
		return "-"
	}
}
