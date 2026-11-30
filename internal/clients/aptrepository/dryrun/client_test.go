// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package dryrun

import (
	"errors"
	"testing"

	"github.com/NVIDIA/vmctl/internal/clients/aptrepository"
)

func repository() aptrepository.Repository {
	return aptrepository.Repository{
		Name: "hashicorp", KeyURL: "https://apt.releases.hashicorp.com/gpg",
		KeyPath: "/etc/apt/keyrings/hashicorp.asc", SourcePath: "/etc/apt/sources.list.d/hashicorp.sources",
		URI: "https://apt.releases.hashicorp.com", Suite: "noble", Component: "main", Architecture: "amd64",
	}
}

func TestConfigureRecordsEverySemanticEffect(t *testing.T) {
	client := New()
	if err := client.Configure(t.Context(), repository()); err != nil {
		t.Fatal(err)
	}
	actions := client.Actions()
	if len(actions) != 3 || actions[0].Operation != aptrepository.OperationDownloadKey ||
		actions[1].Operation != aptrepository.OperationInstallKey || actions[2].Operation != aptrepository.OperationInstallSource {
		t.Fatalf("actions = %#v", actions)
	}
	if _, configured := client.Configured()["hashicorp"]; !configured {
		t.Fatalf("configured repositories = %#v", client.Configured())
	}
}

func TestConfigureStopsAtInjectedFailure(t *testing.T) {
	client := New()
	client.AddFault(Fault{Operation: aptrepository.OperationInstallKey, Err: errors.New("injected")})

	err := client.Configure(t.Context(), repository())

	if !errors.Is(err, aptrepository.ErrFailure) || len(client.Actions()) != 2 || len(client.Configured()) != 0 {
		t.Fatalf("error = %v, actions = %#v, configured = %#v", err, client.Actions(), client.Configured())
	}
}
