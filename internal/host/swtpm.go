// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"context"
	"errors"
	"os"
	"regexp"
	"strings"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const swtpmProfilePath = "/etc/apparmor.d/usr.bin.swtpm"
const swtpmLocalPolicyPath = "/etc/apparmor.d/local/usr.bin.swtpm"
const swtpmRuntimeRule = "owner /run/user/[0-9]*/vm/*/*/{swtpm.log,swtpm.pid,swtpm.sock} rw,"

// The comment above the managed rule records whether host setup reloaded the
// profile after writing the rule. Setup writes the pending form, reloads, and
// only then writes the loaded form, so a setup interrupted before the reload
// leaves a rule that doctor does not treat as active. Both are comments, so
// changing the mark does not change the policy the kernel loaded.
const swtpmRuleLoadedMark = "# vm: managed TPM runtime files"
const swtpmRulePendingMark = "# vm: managed TPM runtime files (reload pending)"

var swtpmProfileHeader = regexp.MustCompile(`(?m)^profile swtpm /usr/bin/swtpm(?: flags=\([^)]*\))? \{\s*$`)
var swtpmLocalInclude = regexp.MustCompile(`(?m)^\s*#?include(?:\s+if\s+exists)?\s+<local/usr\.bin\.swtpm>\s*$`)

func validateSwtpmProfile(profile string) error {
	if !swtpmProfileHeader.MatchString(profile) || !swtpmLocalInclude.MatchString(profile) {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "swtpm AppArmor profile is not supported",
			Fields: []diagnostic.Field{{Label: "expected profile", Value: swtpmProfilePath}, {Label: "required include", Value: "local/usr.bin.swtpm"}},
			Hint:   "restore the packaged swtpm AppArmor profile and retry host setup",
		}
	}
	return nil
}

func hasSwtpmRuntimeRule(policy string) bool {
	for _, line := range strings.Split(policy, "\n") {
		if strings.TrimSpace(line) == swtpmRuntimeRule {
			return true
		}
	}
	return false
}

// swtpmRuleLoaded reports whether the managed rule is present and marked as
// loaded by a completed setup.
func swtpmRuleLoaded(policy string) bool {
	lines := strings.Split(policy, "\n")
	for index, line := range lines {
		if strings.TrimSpace(line) == swtpmRuntimeRule {
			return index > 0 && strings.TrimSpace(lines[index-1]) == swtpmRuleLoadedMark
		}
	}
	return false
}

// markSwtpmRuleLoaded replaces the pending mark above the managed rule with
// the loaded mark, or adds the loaded mark when the rule has none.
func markSwtpmRuleLoaded(policy string) string {
	lines := strings.Split(policy, "\n")
	for index, line := range lines {
		if strings.TrimSpace(line) != swtpmRuntimeRule {
			continue
		}
		if index > 0 && strings.TrimSpace(lines[index-1]) == swtpmRulePendingMark {
			lines[index-1] = swtpmRuleLoadedMark
			return strings.Join(lines, "\n")
		}
		marked := append(append(append([]string(nil), lines[:index]...), swtpmRuleLoadedMark), lines[index:]...)
		return strings.Join(marked, "\n")
	}
	return policy
}

func (m *SetupManager) ensureSwtpmPolicy(ctx context.Context) error {
	profile, err := os.ReadFile(m.target(swtpmProfilePath))
	// A distribution without this confinement profile needs no override.
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return hostPathError("swtpm AppArmor profile could not be read", swtpmProfilePath, err)
	}
	if err := validateSwtpmProfile(string(profile)); err != nil {
		return err
	}
	local, err := os.ReadFile(m.target(swtpmLocalPolicyPath))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return hostPathError("swtpm AppArmor local policy could not be read", swtpmLocalPolicyPath, err)
	}
	policy := string(local)
	if !hasSwtpmRuntimeRule(policy) {
		if policy != "" && !strings.HasSuffix(policy, "\n") {
			policy += "\n"
		}
		policy += "\n" + swtpmRulePendingMark + "\n" + swtpmRuntimeRule + "\n"
		if err := m.installFile(ctx, "configure swtpm AppArmor local policy", swtpmLocalPolicyPath, []byte(policy), 0o644); err != nil {
			return hostPathError("swtpm AppArmor local policy could not be installed", swtpmLocalPolicyPath, err)
		}
	}
	// Reload even when the file already matches: a previous setup may have
	// written the policy but failed before the kernel accepted it.
	if err := m.appArmor().Reload(ctx, m.target(swtpmProfilePath)); err != nil {
		return hostPathError("swtpm AppArmor profile could not be loaded", swtpmProfilePath, err)
	}
	if !swtpmRuleLoaded(policy) {
		if err := m.installFile(ctx, "record swtpm AppArmor local policy as loaded", swtpmLocalPolicyPath, []byte(markSwtpmRuleLoaded(policy)), 0o644); err != nil {
			return hostPathError("swtpm AppArmor local policy could not be installed", swtpmLocalPolicyPath, err)
		}
	}
	return nil
}

// This checks the installed policy and the mark setup writes after a
// successful reload, not the kernel's loaded policy (whose inspection may
// require root). Host setup always reloads the profile.
func (i Inspector) swtpmPolicyCheck() (Check, error) {
	check := Check{Name: "swtpm-apparmor", OK: true, Detail: "no packaged swtpm AppArmor profile"}
	profile, err := i.ReadFile(swtpmProfilePath)
	if errors.Is(err, os.ErrNotExist) {
		return check, nil
	}
	if err != nil {
		return Check{}, hostPathError("swtpm AppArmor profile could not be inspected", swtpmProfilePath, err)
	}
	check.Required = true
	if err := validateSwtpmProfile(string(profile)); err != nil {
		return Check{}, err
	}
	local, err := i.ReadFile(swtpmLocalPolicyPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Check{}, hostPathError("swtpm AppArmor local policy could not be inspected", swtpmLocalPolicyPath, err)
	}
	check.OK = swtpmRuleLoaded(string(local))
	switch {
	case check.OK:
		check.Detail = "vmctl runtime permissions configured in " + swtpmLocalPolicyPath
	case hasSwtpmRuntimeRule(string(local)):
		check.Detail = "vmctl runtime permissions written but not loaded; run 'sudo vm host setup --apply'"
	default:
		check.Detail = "vmctl runtime permissions missing; run 'sudo vm host setup --apply'"
	}
	return check, nil
}
