// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package loginctl

import (
	"context"
	"fmt"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/subprocess"
)

type Live struct{}

func NewLive() *Live { return &Live{} }

func (*Live) LingerEnabled(ctx context.Context, username string) (bool, error) {
	output, err := subprocess.Output(ctx, subprocess.Spec{
		Operation: "inspect user lingering", Executable: "loginctl",
		Arguments: []string{"show-user", username, "-p", "Linger", "--value"},
	})
	if err != nil {
		return false, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "login session lingering cannot be inspected", Fields: []diagnostic.Field{{Label: "user", Value: username}, {Label: "property", Value: "Linger"}}, Cause: err}
	}
	switch strings.TrimSpace(string(output)) {
	case "yes":
		return true, nil
	case "no":
		return false, nil
	default:
		return false, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "login session manager returned an invalid lingering status", Fields: []diagnostic.Field{{Label: "user", Value: username}, {Label: "property", Value: "Linger"}}, Cause: fmt.Errorf("unexpected value %q", strings.TrimSpace(string(output)))}
	}
}
