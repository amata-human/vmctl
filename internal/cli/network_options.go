// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
)

func parseNetworkOptions(values []string) (domain.NetworkOptions, error) {
	var options domain.NetworkOptions
	seen := make(map[string]bool)
	for _, value := range values {
		key, setting, ok := strings.Cut(value, "=")
		if !ok || key == "" {
			return domain.NetworkOptions{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "network option requires a name and value",
				Hint: "use '--option forward-lldp=true' or '--option forward-lldp=false'",
			}
		}
		if key != "forward-lldp" {
			return domain.NetworkOptions{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "network option is unknown",
				Fields: []diagnostic.Field{{Label: "option", Value: key}, {Label: "supported options", Value: "forward-lldp"}},
			}
		}
		if seen[key] {
			return domain.NetworkOptions{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "network option is repeated",
				Fields: []diagnostic.Field{{Label: "option", Value: key}},
				Hint:   "specify each network option once",
			}
		}
		if setting != "true" && setting != "false" {
			return domain.NetworkOptions{}, &diagnostic.Error{
				Code: diagnostic.CodeInvalidInput, Summary: "network option value is invalid",
				Fields: []diagnostic.Field{{Label: "option", Value: key}, {Label: "expected value", Value: "true or false"}},
			}
		}
		seen[key] = true
		options.ForwardLLDP = setting == "true"
	}
	return options, nil
}
