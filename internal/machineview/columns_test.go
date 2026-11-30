// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package machineview

import (
	"reflect"
	"testing"
)

func TestParseColumnsPreservesSelectionOrder(t *testing.T) {
	columns, err := ParseCSV("name, status, disk-used,disk-capacity")
	if err != nil {
		t.Fatal(err)
	}
	want := []Column{ColumnName, ColumnStatus, ColumnDiskUsed, ColumnDiskCapacity}
	if !reflect.DeepEqual(columns, want) {
		t.Fatalf("columns = %#v, want %#v", columns, want)
	}
	if !RequiresDisk(columns) {
		t.Fatal("disk columns did not request disk observation")
	}
}

func TestParseColumnsRejectsInvalidSelections(t *testing.T) {
	for name, testCase := range map[string]struct {
		value string
		want  string
	}{
		"empty":     {value: "", want: "column name must not be empty"},
		"unknown":   {value: "name,size", want: `column "size" is not supported`},
		"duplicate": {value: "name,name", want: `column "name" is duplicated`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := ParseCSV(testCase.value)
			if err == nil || err.Error() != testCase.want {
				t.Fatalf("ParseCSV(%q) error = %v, want %q", testCase.value, err, testCase.want)
			}
		})
	}
}
