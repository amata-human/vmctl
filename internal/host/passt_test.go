// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"strings"
	"testing"
)

func TestPasstPolicyPreservesPackagedRulesAndExistingFlags(t *testing.T) {
	for _, flags := range []string{"", " flags=(mediate_deleted)", " flags=(attach_disconnected)"} {
		original := "profile passt /usr/bin/passt{,.avx2}" + flags + " {\n  include <abstractions/passt>\n  owner /tmp/** w,\n}\n"
		policy, err := passtAppArmorPolicy(original)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"attach_disconnected", appArmorEgressRuntimeRule, "include <abstractions/passt>", "owner /tmp/** w,"} {
			if !strings.Contains(policy, want) {
				t.Errorf("missing %q in %s", want, policy)
			}
		}
		if strings.Contains(flags, "mediate_deleted") && !strings.Contains(policy, "mediate_deleted") {
			t.Fatal("removed existing flag")
		}
		twice, err := passtAppArmorPolicy(policy)
		if err != nil {
			t.Fatal(err)
		}
		if twice != policy {
			t.Fatalf("not idempotent: %q != %q", twice, policy)
		}
	}
}
func TestPasstPolicyRejectsUnknownProfile(t *testing.T) {
	if _, err := passtAppArmorPolicy("profile custom /usr/bin/passt {\n}\n"); err == nil {
		t.Fatal("modified unrecognized administrator policy")
	}
}

func TestPasstPolicyAddsLogAccessToPreviouslyManagedProfile(t *testing.T) {
	original := "profile passt /usr/bin/passt{,.avx2} flags=(attach_disconnected) {\n" + appArmorEgressRuntimeRule + "\n}\n"
	policy, err := passtAppArmorPolicy(original)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(policy, "owner @{run}/user/[0-9]*/vm/**/passt.log rw,") {
		t.Fatalf("missing private runtime log permission: %s", policy)
	}
	if strings.Count(policy, appArmorEgressRuntimeRule) != 1 {
		t.Fatal("existing socket and PID rule duplicated")
	}
	twice, err := passtAppArmorPolicy(policy)
	if err != nil {
		t.Fatal(err)
	}
	if twice != policy {
		t.Fatal("log policy is not idempotent")
	}
}
