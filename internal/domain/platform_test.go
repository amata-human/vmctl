// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package domain

import "testing"

func TestPlatformConstraintsDistinguishIntentAndConcreteVersions(t *testing.T) {
	for _, tc := range []struct {
		arch, machine, selector string
		want                    bool
	}{
		{"arm64", "virt-11.1,gic-version=3", "virt", true},
		{"aarch64", "virt-11.1", "virt-11.1", true},
		{"arm64", "virt-11.1", "virt-11.0", false},
		{"arm64", "virt", "virt-11.1", false},
		{"amd64", "pc-q35-11.1", "q35", true},
		{"amd64", "pc-q35-11.1", "pc-q35-11.0", false},
		{"aarch64", "q35", "q35", false},
		{"amd64", "virt-11.1", "virt", false},
		{"arm64", "", "virt", true},
	} {
		t.Run(tc.arch+"/"+tc.machine+"/"+tc.selector, func(t *testing.T) {
			p, err := ParseRequestedPlatform(tc.arch, tc.machine)
			if err != nil {
				t.Fatal(err)
			}
			constraints, err := ParsePlatformConstraints([]string{tc.arch}, []string{tc.selector})
			if err != nil {
				t.Fatal(err)
			}
			if got := constraints.Accepts(p); got != tc.want {
				t.Fatalf("accepts = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRestorePlatformIdentityIsExact(t *testing.T) {
	requested, err := ParseRequestedPlatform("arm64", "virt,gic-version=3")
	if err != nil {
		t.Fatal(err)
	}
	captured := ResolvedPlatform{Requested: requested, Machine: "virt-11.1,gic-version=3", Runtime: QEMURuntime{BuildID: "build-a", Version: "11.1.0", Directory: "/source"}}
	relocated := captured
	relocated.Runtime.Directory = "/destination"
	if !captured.SameIdentity(relocated) {
		t.Fatal("installation path changed hardware identity")
	}
	for _, change := range []func(*ResolvedPlatform){
		func(p *ResolvedPlatform) { p.Machine = "virt-11.0,gic-version=3" },
		func(p *ResolvedPlatform) { p.Machine = "virt-11.1,gic-version=2" },
		func(p *ResolvedPlatform) { p.Runtime.BuildID = "build-b" },
		func(p *ResolvedPlatform) { p.Runtime.Version = "11.2.0" },
		func(p *ResolvedPlatform) { p.Requested.Architecture = "x86_64" },
	} {
		candidate := captured
		change(&candidate)
		if captured.SameIdentity(candidate) {
			t.Fatalf("different identity accepted: %+v", candidate)
		}
	}
}

func TestRequestedPlatformDefersOnlyPossibleExactVersions(t *testing.T) {
	for _, tc := range []struct {
		arch, machine string
		want          bool
	}{
		{"arm64", "virt", true}, {"arm64", "virt-11.1", true},
		{"arm64", "virt-11.0", false}, {"arm64", "q35", false}, {"amd64", "virt", false},
	} {
		p, err := ParseRequestedPlatform(tc.arch, tc.machine)
		if err != nil {
			t.Fatal(err)
		}
		constraints, err := ParsePlatformConstraints([]string{"arm64"}, []string{"virt-11.1"})
		if err != nil {
			t.Fatal(err)
		}
		if got := constraints.MayAccept(p); got != tc.want {
			t.Errorf("%s/%s: may accept = %v", tc.arch, tc.machine, got)
		}
	}
}
