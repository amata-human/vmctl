// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package state

import (
	"embed"
	"io/fs"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

const latestSchemaVersion = 73

func SchemaVersion() int { return latestSchemaVersion }

func migrations() (fs.FS, error) {
	return fs.Sub(migrationFiles, "migrations")
}
