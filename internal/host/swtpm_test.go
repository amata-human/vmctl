// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package host

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	toolapparmor "github.com/NVIDIA/vmctl/internal/clients/apparmor"
	apparmordry "github.com/NVIDIA/vmctl/internal/clients/apparmor/dryrun"
)

const packagedSwtpmProfile = "#include <tunables/global>\nprofile swtpm /usr/bin/swtpm {\n  #include <local/usr.bin.swtpm>\n  owner @{HOME}/** rwk,\n}\n"

func TestSetupConfiguresSwtpmAppArmor(t *testing.T) {
	root := t.TempDir()
	manager, tools := testSetupManager(t, root, &bytes.Buffer{})
	profile := filepath.Join(root, "etc/apparmor.d/usr.bin.swtpm")
	local := filepath.Join(root, "etc/apparmor.d/local/usr.bin.swtpm")
	if err := os.WriteFile(profile, []byte(packagedSwtpmProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(local), 0o755); err != nil {
		t.Fatal(err)
	}
	original := "# administrator additions\nowner /srv/custom-tpm/** rwk,\n"
	if err := os.WriteFile(local, []byte(original), 0o644); err != nil {
		t.Fatal(err)
	}
	options := SetupOptions{Apply: true, SkipDeps: true, Development: true, UserID: 1000}
	if err := manager.Setup(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(local)
	if err != nil {
		t.Fatal(err)
	}
	want := original + "\n# vm: managed TPM runtime files\nowner /run/user/[0-9]*/vm/*/*/{swtpm.log,swtpm.pid,swtpm.sock} rw,\n"
	if string(first) != want {
		t.Fatalf("local policy = %q, want %q", first, want)
	}
	if !tools.apparmor.Loaded()[profile] {
		t.Fatal("swtpm policy was not reloaded")
	}
	if err := manager.Setup(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(local)
	if err != nil {
		t.Fatal(err)
	}
	if string(second) != string(first) {
		t.Fatal("setup duplicated the local policy")
	}
	content, err := os.ReadFile(profile)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != packagedSwtpmProfile {
		t.Fatal("changed the distribution profile")
	}
	loads := 0
	for _, action := range tools.apparmor.Actions() {
		if action.Profile == profile {
			loads++
		}
	}
	if loads != 2 {
		t.Fatalf("swtpm reload count = %d, want 2", loads)
	}
}

func TestSetupSwtpmPolicyDryRunAndAbsentProfile(t *testing.T) {
	for _, apply := range []bool{false, true} {
		root := t.TempDir()
		manager, tools := testSetupManager(t, root, &bytes.Buffer{})
		if !apply {
			if err := os.WriteFile(filepath.Join(root, "etc/apparmor.d/usr.bin.swtpm"), []byte(packagedSwtpmProfile), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := manager.Setup(t.Context(), SetupOptions{Apply: apply, SkipDeps: true, UserID: 1000}); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(root, "etc/apparmor.d/local/usr.bin.swtpm")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unexpected local policy: %v", err)
		}
		for _, action := range tools.apparmor.Actions() {
			if strings.HasSuffix(action.Profile, "usr.bin.swtpm") {
				t.Fatal("reloaded absent profile")
			}
		}
	}
}

func TestSetupSwtpmPolicyRejectsUnknownProfile(t *testing.T) {
	root := t.TempDir()
	manager, _ := testSetupManager(t, root, &bytes.Buffer{})
	if err := os.WriteFile(filepath.Join(root, "etc/apparmor.d/usr.bin.swtpm"), []byte("profile custom /usr/bin/swtpm {\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := manager.Setup(t.Context(), SetupOptions{Apply: true, SkipDeps: true, UserID: 1000})
	const want = "swtpm AppArmor profile is not supported\n  expected profile: /etc/apparmor.d/usr.bin.swtpm\n  required include: local/usr.bin.swtpm\n  hint: restore the packaged swtpm AppArmor profile and retry host setup"
	if err == nil || err.Error() != want {
		t.Fatalf("Setup error = %v", err)
	}
}

func TestSetupSwtpmPolicyReloadFailurePreservesCause(t *testing.T) {
	root := t.TempDir()
	manager, tools := testSetupManager(t, root, &bytes.Buffer{})
	if err := os.WriteFile(filepath.Join(root, "etc/apparmor.d/usr.bin.swtpm"), []byte(packagedSwtpmProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	tools.apparmor.AddFault(apparmordry.Fault{Occurrence: 2, Err: toolapparmor.ErrPermissionDenied})
	err := manager.Setup(t.Context(), SetupOptions{Apply: true, SkipDeps: true, UserID: 1000})
	if !errors.Is(err, toolapparmor.ErrPermissionDenied) {
		t.Fatalf("Setup error = %v", err)
	}
}

func TestDoctorDetectsMissingSwtpmPolicy(t *testing.T) {
	const rule = "owner /run/user/[0-9]*/vm/*/*/{swtpm.log,swtpm.pid,swtpm.sock} rw,"
	const missing = "vmctl runtime permissions missing; run 'sudo vm host setup --apply'"
	const unloaded = "vmctl runtime permissions written but not loaded; run 'sudo vm host setup --apply'"
	for _, test := range []struct {
		policy string
		ready  bool
		detail string
	}{
		{policy: "", detail: missing},
		{policy: "# " + rule, detail: missing},
		{policy: rule, detail: unloaded},
		{policy: "# vm: managed TPM runtime files (reload pending)\n" + rule + "\n", detail: unloaded},
		{policy: "# vm: managed TPM runtime files\n" + rule + "\n", ready: true, detail: "vmctl runtime permissions configured in /etc/apparmor.d/local/usr.bin.swtpm"},
	} {
		inspector := testInspector(availableCommands())
		inspector.ReadFile = func(path string) ([]byte, error) {
			if path == "/etc/apparmor.d/usr.bin.swtpm" {
				return []byte(packagedSwtpmProfile), nil
			}
			if test.policy == "" {
				return nil, os.ErrNotExist
			}
			return []byte(test.policy), nil
		}
		checks := requireChecks(t, inspector)
		if Ready(checks) != test.ready {
			t.Fatalf("policy %q: readiness = %v, want %v", test.policy, Ready(checks), test.ready)
		}
		if check := swtpmPolicyCheckFrom(t, checks); check.Detail != test.detail {
			t.Fatalf("policy %q: check = %+v, want detail %q", test.policy, check, test.detail)
		}
	}
}

func TestDoctorSwtpmPolicyAbsenceAndReadFailure(t *testing.T) {
	inspector := testInspector(availableCommands())
	inspector.ReadFile = func(string) ([]byte, error) { return nil, os.ErrNotExist }
	if !Ready(requireChecks(t, inspector)) {
		t.Fatal("absent distribution profile requires no override")
	}
	inspector.ReadFile = func(string) ([]byte, error) { return nil, os.ErrPermission }
	if _, err := inspector.Checks(t.Context()); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("lost inspection failure: %v", err)
	}
}

func rootedInspector(root string) Inspector {
	inspector := testInspector(availableCommands())
	inspector.ReadFile = func(path string) ([]byte, error) { return os.ReadFile(filepath.Join(root, path)) } // #nosec G304 -- test root
	return inspector
}

func swtpmPolicyCheckFrom(t *testing.T, checks []Check) Check {
	t.Helper()
	for _, check := range checks {
		if check.Name == "swtpm-apparmor" {
			return check
		}
	}
	t.Fatal("missing swtpm-apparmor check")
	return Check{}
}

// Setup writes the local rule and then reloads the profile. A setup that
// stopped between the two left a rule on disk that the kernel never loaded,
// and doctor reported the host ready. The rule is marked loaded only after
// the reload succeeds, and doctor requires that mark.
func TestDoctorRequiresSwtpmPolicyReloadAfterInterruptedSetup(t *testing.T) {
	root := t.TempDir()
	manager, tools := testSetupManager(t, root, &bytes.Buffer{})
	if err := os.WriteFile(filepath.Join(root, "etc/apparmor.d/usr.bin.swtpm"), []byte(packagedSwtpmProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	tools.apparmor.AddFault(apparmordry.Fault{Occurrence: 2, Err: toolapparmor.ErrPermissionDenied})
	options := SetupOptions{Apply: true, SkipDeps: true, UserID: 1000}
	if err := manager.Setup(t.Context(), options); !errors.Is(err, toolapparmor.ErrPermissionDenied) {
		t.Fatalf("Setup error = %v, want the injected reload failure", err)
	}
	checks := requireChecks(t, rootedInspector(root))
	if check := swtpmPolicyCheckFrom(t, checks); check.OK || check.Detail != "vmctl runtime permissions written but not loaded; run 'sudo vm host setup --apply'" {
		t.Fatalf("check after interrupted reload = %+v", check)
	}
	if Ready(checks) {
		t.Fatal("doctor reported ready before the swtpm profile was reloaded")
	}
	if err := manager.Setup(t.Context(), options); err != nil {
		t.Fatal(err)
	}
	checks = requireChecks(t, rootedInspector(root))
	if check := swtpmPolicyCheckFrom(t, checks); !check.OK || !Ready(checks) {
		t.Fatalf("check after completed setup = %+v", check)
	}
	local, err := os.ReadFile(filepath.Join(root, "etc/apparmor.d/local/usr.bin.swtpm"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(local), swtpmRuntimeRule) != 1 || strings.Contains(string(local), "reload pending") {
		t.Fatalf("local policy after retry = %q", local)
	}
}
