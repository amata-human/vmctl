// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package buildinfo

import "strings"

const developmentVersion = "1.0.0-dev"

var (
	Version   = developmentVersion
	Revision  = "unknown"
	BuildTime = "unknown"
	Dirty     = "unknown"
)

type Info struct {
	Version   string `json:"version"`
	Revision  string `json:"revision"`
	BuildTime string `json:"buildTime"`
	Dirty     *bool  `json:"dirty"`
}

func Current() Info {
	dirty := parseDirty(Dirty)
	return Info{
		Version:   normalized(Version),
		Revision:  normalized(Revision),
		BuildTime: normalized(BuildTime),
		Dirty:     dirty,
	}
}

func normalized(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "unknown"
	}
	return value
}

func parseDirty(value string) *bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true":
		result := true
		return &result
	case "false":
		result := false
		return &result
	default:
		return nil
	}
}
