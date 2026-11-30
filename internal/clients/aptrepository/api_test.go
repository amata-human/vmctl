// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package aptrepository

import (
	"strings"
	"testing"
)

func testRepository() Repository {
	return Repository{
		Name: "hashicorp", KeyURL: "https://apt.releases.hashicorp.com/gpg",
		KeyPath: "/etc/apt/keyrings/hashicorp.asc", SourcePath: "/etc/apt/sources.list.d/hashicorp.sources",
		URI: "https://apt.releases.hashicorp.com", Suite: "noble", Component: "main", Architecture: "amd64",
	}
}

func TestRepositoryRendersScopedDeb822Source(t *testing.T) {
	document, err := testRepository().SourceDocument()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Types: deb\n", "URIs: https://apt.releases.hashicorp.com\n", "Suites: noble\n",
		"Architectures: amd64\n", "Signed-By: /etc/apt/keyrings/hashicorp.asc\n",
	} {
		if !strings.Contains(document, want) {
			t.Fatalf("source document %q is missing %q", document, want)
		}
	}
}

func TestRepositoryRejectsUnsafeConfiguration(t *testing.T) {
	tests := []func(*Repository){
		func(repository *Repository) { repository.KeyURL = "http://apt.releases.hashicorp.com/gpg" },
		func(repository *Repository) { repository.URI = "https://user@example.com" },
		func(repository *Repository) { repository.Suite = "noble main" },
		func(repository *Repository) { repository.KeyPath = "hashicorp.asc" },
		func(repository *Repository) { repository.SourcePath = "/etc/apt/sources.list.d/hashicorp.list" },
	}
	for index, mutate := range tests {
		repository := testRepository()
		mutate(&repository)
		if err := repository.Validate(); err == nil {
			t.Fatalf("case %d accepted unsafe repository: %#v", index, repository)
		}
	}
}
