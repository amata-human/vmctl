// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package machineview defines the selectable fields in a machine-list view.
package machineview

import (
	"fmt"
	"strings"
)

type Column string

const (
	ColumnQEMU         Column = "qemu"
	ColumnQEMUBuild    Column = "qemu-build"
	ColumnMachineType  Column = "machine-type"
	ColumnID           Column = "id"
	ColumnName         Column = "name"
	ColumnImage        Column = "image"
	ColumnCreated      Column = "created"
	ColumnStatus       Column = "status"
	ColumnState        Column = "state"
	ColumnDesired      Column = "desired"
	ColumnReconciled   Column = "reconciled"
	ColumnHealth       Column = "health"
	ColumnCPUs         Column = "cpus"
	ColumnMemory       Column = "memory"
	ColumnDiskUsed     Column = "disk-used"
	ColumnDiskCapacity Column = "disk-capacity"
	ColumnNetworks     Column = "networks"
	ColumnIPs          Column = "ips"
)

var supportedColumns = []Column{
	ColumnID,
	ColumnName,
	ColumnImage,
	ColumnCreated,
	ColumnStatus,
	ColumnDesired, ColumnState, ColumnReconciled,
	ColumnHealth,
	ColumnCPUs,
	ColumnMemory,
	ColumnDiskUsed,
	ColumnDiskCapacity,
	ColumnNetworks,
	ColumnIPs,
	ColumnQEMU, ColumnQEMUBuild, ColumnMachineType,
}

var defaultColumns = []Column{
	ColumnID,
	ColumnName,
	ColumnImage,
	ColumnCreated,
	ColumnStatus,
	ColumnQEMU,
	ColumnHealth,
	ColumnCPUs,
	ColumnMemory,
	ColumnNetworks,
	ColumnIPs,
	ColumnDesired, ColumnState, ColumnReconciled,
}

func ParseCSV(value string) ([]Column, error) {
	return Parse(strings.Split(value, ","))
}

func Parse(values []string) ([]Column, error) {
	if len(values) == 0 {
		return nil, fmt.Errorf("at least one column is required")
	}
	known := make(map[Column]struct{}, len(supportedColumns))
	for _, column := range supportedColumns {
		known[column] = struct{}{}
	}
	seen := make(map[Column]struct{}, len(values))
	columns := make([]Column, 0, len(values))
	for _, value := range values {
		column := Column(strings.TrimSpace(value))
		if column == "" {
			return nil, fmt.Errorf("column name must not be empty")
		}
		if _, ok := known[column]; !ok {
			return nil, fmt.Errorf("column %q is not supported", column)
		}
		if _, ok := seen[column]; ok {
			return nil, fmt.Errorf("column %q is duplicated", column)
		}
		seen[column] = struct{}{}
		columns = append(columns, column)
	}
	return columns, nil
}

func Default() []Column {
	return append([]Column(nil), defaultColumns...)
}

func Supported() []Column {
	return append([]Column(nil), supportedColumns...)
}

func Names(columns []Column) []string {
	names := make([]string, len(columns))
	for index, column := range columns {
		names[index] = string(column)
	}
	return names
}

func RequiresDisk(columns []Column) bool {
	for _, column := range columns {
		if column == ColumnDiskUsed || column == ColumnDiskCapacity {
			return true
		}
	}
	return false
}
