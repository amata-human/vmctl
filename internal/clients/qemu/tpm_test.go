// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	runtimeprocess "github.com/NVIDIA/vmctl/internal/reconcile/process"
)

func TestTPMDeviceMatchesGuestArchitecture(t *testing.T) {
	for _, tc := range []struct{ arch, device string }{{"aarch64", "tpm-tis-device,tpmdev=vm-tpm"}, {"x86_64", "tpm-crb,tpmdev=vm-tpm"}} {
		request := StartRequest{Name: "host", Architecture: tc.arch, CPUs: 1, MemoryMiB: 512, TPMStateDir: "/state/machines/host/tpm"}
		runtime := plannedRuntime(request, "/run/vm/host/gen")
		if runtime.TPMSocketPath != "/run/vm/host/gen/swtpm.sock" || runtime.TPMPIDFile != "/run/vm/host/gen/swtpm.pid" {
			t.Fatalf("unexpected TPM runtime paths: %+v", runtime)
		}
		_, args, err := commandForHostKVM(request, runtime, tc.arch, true)
		if err != nil {
			t.Fatal(err)
		}
		joined := strings.Join(args, " ")
		for _, want := range []string{"-chardev socket,id=vm-tpm-chardev,path=/run/vm/host/gen/swtpm.sock", "-tpmdev emulator,id=vm-tpm,chardev=vm-tpm-chardev", "-device " + tc.device} {
			if !strings.Contains(joined, want) {
				t.Fatalf("%s: missing %q in %s", tc.arch, want, joined)
			}
		}
	}
}

func TestNoTPMUnlessRequested(t *testing.T) {
	request := StartRequest{Name: "host", Architecture: "aarch64", CPUs: 1, MemoryMiB: 512}
	runtime := plannedRuntime(request, "/run/vm/host/gen")
	_, args, err := commandForHostKVM(request, runtime, "aarch64", true)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.TPMSocketPath != "" || runtime.TPMPIDFile != "" || strings.Contains(strings.Join(args, " "), "tpm") {
		t.Fatalf("TPM enabled without a request: %+v %v", runtime, args)
	}
}

type recordingRunner struct{ calls [][]string }

func (r *recordingRunner) Run(_ context.Context, name string, _ []*os.File, args ...string) error {
	r.calls = append(r.calls, append([]string{name}, args...))
	return nil
}

// Attestation rejects a TPM without an endorsement-key certificate, so a new
// TPM is manufactured with one, exactly once.
func TestNewTPMGetsCertificatesOnce(t *testing.T) {
	dir := t.TempDir()
	tool := filepath.Join(dir, "swtpm-localca")
	if err := os.WriteFile(tool, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	defer func(saved []string) { swtpmLocalCATools = saved }(swtpmLocalCATools)
	swtpmLocalCATools = []string{tool}
	state, ca, config := filepath.Join(dir, "tpm"), filepath.Join(dir, "tpm-ca"), filepath.Join(dir, "run")
	if err := os.Mkdir(config, 0o700); err != nil {
		t.Fatal(err)
	}
	runner := &swtpmSetupRunner{}
	if err := manufactureTPM(context.Background(), runner, state, ca, config); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 || runner.calls[0][0] != "swtpm_setup" {
		t.Fatalf("calls = %v", runner.calls)
	}
	joined := strings.Join(runner.calls[0], " ")
	for _, want := range []string{"--tpmstate " + state + tpmStagingSuffix, "--create-ek-cert", "--create-platform-cert", "--not-overwrite"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %s", want, joined)
		}
	}
	localca, err := os.ReadFile(filepath.Join(config, "swtpm-localca.conf"))
	if err != nil || !strings.Contains(string(localca), "statedir = "+ca+tpmCAStagingSuffix) {
		t.Fatalf("local CA config = %q, %v", localca, err)
	}
	if info, err := os.Stat(ca); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("CA directory = %v, %v", info, err)
	}
	assertCA(t, ca)
	assertManufactured(t, state)
	if err := manufactureTPM(context.Background(), runner, state, ca, config); err != nil || len(runner.calls) != 1 {
		t.Fatalf("existing TPM state was manufactured again: %v %v", runner.calls, err)
	}
}

type directorySetupRunner struct {
	*swtpmSetupRunner
	directory string
	stateArg  string
}

func (r *directorySetupRunner) RunInDirectory(ctx context.Context, directory, name string, files []*os.File, args ...string) error {
	r.directory = directory
	args = append([]string(nil), args...)
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--tpmstate" {
			r.stateArg = args[i+1]
			args[i+1] = filepath.Join(directory, args[i+1])
		}
	}
	return r.Run(ctx, name, files, args...)
}

func TestManufactureTPMWithCommaStatePath(t *testing.T) {
	state, ca, config := newTPMFixture(t)
	state += ",with-comma"
	runner := &directorySetupRunner{swtpmSetupRunner: &swtpmSetupRunner{}}
	if err := manufactureTPM(t.Context(), runner, state, ca, config); err != nil {
		t.Fatal(err)
	}
	if runner.directory != state+tpmStagingSuffix || runner.stateArg != "." {
		t.Fatalf("unsafe TPM setup directory=%q state argument=%q", runner.directory, runner.stateArg)
	}
	assertManufactured(t, state)
	if err := manufactureTPM(t.Context(), runner, state, ca, config); err != nil || len(runner.calls) != 1 {
		t.Fatalf("existing TPM manufactured again: calls=%v error=%v", runner.calls, err)
	}
}

// swtpmSetupRunner stands in for swtpm_setup and its swtpm-localca
// certificate tool. Like swtpm_setup, it writes the TPM state file before the
// certificate tool runs. interrupt fails the certificate step right after
// that; interruptCA fails it partway through creating a new CA.
type swtpmSetupRunner struct {
	calls       [][]string
	interrupt   bool
	interruptCA bool
	identity    string
}

func (r *swtpmSetupRunner) Run(_ context.Context, name string, _ []*os.File, args ...string) error {
	r.calls = append(r.calls, append([]string{name}, args...))
	config := ""
	for i, arg := range args {
		if i+1 >= len(args) {
			break
		}
		switch arg {
		case "--tpmstate":
			identity := r.identity
			if identity == "" {
				identity = fmt.Sprintf("ek-%d", len(r.calls))
			}
			if err := os.WriteFile(filepath.Join(args[i+1], tpmStateFile), []byte(identity), 0o600); err != nil {
				return err
			}
		case "--config":
			config = args[i+1]
		}
	}
	if r.interrupt {
		return errors.New("swtpm-localca: signal: killed")
	}
	ca, err := localCAStateDir(filepath.Dir(config))
	if err != nil {
		return err
	}
	if !regularNonEmpty(filepath.Join(ca, tpmCASigningKey)) {
		if err := os.WriteFile(filepath.Join(ca, tpmCARootPrefix+"privkey.pem"), []byte("root key"), 0o600); err != nil {
			return err
		}
		if r.interruptCA {
			return errors.New("swtpm-localca: signal: killed while creating its CA")
		}
		for _, f := range []string{tpmCARootPrefix + "cert.pem", tpmCASigningKey, tpmCAIssuerCert} {
			if err := os.WriteFile(filepath.Join(ca, f), []byte(f), 0o600); err != nil {
				return err
			}
		}
	}
	return os.WriteFile(filepath.Join(ca, tpmCACertSerial), []byte(fmt.Sprint(len(r.calls))), 0o600)
}

// localCAStateDir reads the CA directory swtpm-localca was configured with.
func localCAStateDir(configDir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(configDir, "swtpm-localca.conf"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(line, "statedir = "); ok {
			return value, nil
		}
	}
	return "", errors.New("no statedir in swtpm-localca.conf")
}

func newTPMFixture(t *testing.T) (state, ca, config string) {
	t.Helper()
	dir := t.TempDir()
	tool := filepath.Join(dir, "swtpm-localca")
	if err := os.WriteFile(tool, nil, 0o700); err != nil {
		t.Fatal(err)
	}
	saved := swtpmLocalCATools
	t.Cleanup(func() { swtpmLocalCATools = saved })
	swtpmLocalCATools = []string{tool}
	config = filepath.Join(dir, "run")
	if err := os.Mkdir(config, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "machine", "tpm"), filepath.Join(dir, "tpm-ca"), config
}

func assertManufactured(t *testing.T, state string) {
	t.Helper()
	complete, err := tpmManufactured(state)
	if err != nil || !complete {
		t.Fatalf("TPM state not complete: %v %v", complete, err)
	}
	if _, err := os.Stat(state + tpmStagingSuffix); !os.IsNotExist(err) {
		t.Fatalf("staging directory left behind: %v", err)
	}
}

// swtpm writes tpm2-00.permall before its certificate tool runs. An
// interruption there must leave no state the next start treats as a
// finished TPM; the next start manufactures it again.
func TestInterruptedTPMManufacturingIsRetried(t *testing.T) {
	state, ca, config := newTPMFixture(t)
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	interrupted := &swtpmSetupRunner{interrupt: true}
	if err := manufactureTPM(context.Background(), interrupted, state, ca, config); err == nil {
		t.Fatal("interrupted manufacturing reported success")
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatalf("interrupted manufacturing left TPM state: %v", err)
	}
	if _, err := os.Stat(filepath.Join(state+tpmStagingSuffix, tpmStateFile)); err != nil {
		t.Fatalf("fixture did not simulate a partial state file: %v", err)
	}
	retry := &swtpmSetupRunner{}
	if err := manufactureTPM(context.Background(), retry, state, ca, config); err != nil {
		t.Fatal(err)
	}
	if len(retry.calls) != 1 {
		t.Fatalf("retry calls = %v", retry.calls)
	}
	assertManufactured(t, state)
}

// State left by an interrupted run before the completion record existed has
// a state file and no record. It is discarded and manufactured again rather
// than started without certificates.
func TestTPMStateWithoutCompletionRecordIsRemanufactured(t *testing.T) {
	state, ca, config := newTPMFixture(t)
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, tpmStateFile), []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &swtpmSetupRunner{identity: "fresh"}
	if err := manufactureTPM(context.Background(), runner, state, ca, config); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 {
		t.Fatalf("incomplete TPM state was not manufactured again: %v", runner.calls)
	}
	assertManufactured(t, state)
	if got, _ := os.ReadFile(filepath.Join(state, tpmStateFile)); string(got) != "fresh" {
		t.Fatalf("state file = %q", got)
	}
}

// A completed TPM keeps its identity across restarts.
func TestManufacturedTPMKeepsItsIdentity(t *testing.T) {
	state, ca, config := newTPMFixture(t)
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := manufactureTPM(context.Background(), &swtpmSetupRunner{identity: "ek-original"}, state, ca, config); err != nil {
		t.Fatal(err)
	}
	again := &swtpmSetupRunner{}
	for range 2 {
		if err := manufactureTPM(context.Background(), again, state, ca, config); err != nil {
			t.Fatal(err)
		}
	}
	if len(again.calls) != 0 {
		t.Fatalf("manufactured TPM was manufactured again: %v", again.calls)
	}
	if got, _ := os.ReadFile(filepath.Join(state, tpmStateFile)); string(got) != "ek-original" {
		t.Fatalf("TPM identity changed: %q", got)
	}
}

// A damaged completion record, or a record whose state file is gone, is not
// silently replaced: that would change a provisioned TPM's identity.
func TestDamagedTPMStateIsReportedNotReplaced(t *testing.T) {
	for _, tc := range []struct {
		name, record string
		stateFile    bool
	}{
		{"truncated record", `{"version":1,"ek_cert`, true},
		{"incomplete record", `{"version":1,"ek_certificate":true}`, true},
		{"missing state file", `{"version":1,"ek_certificate":true,"platform_certificate":true}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, ca, config := newTPMFixture(t)
			if err := os.MkdirAll(state, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(state, tpmManufacturedFile), []byte(tc.record), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.stateFile {
				if err := os.WriteFile(filepath.Join(state, tpmStateFile), []byte("ek"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			runner := &swtpmSetupRunner{}
			err := manufactureTPM(context.Background(), runner, state, ca, config)
			var diag *diagnostic.Error
			if !errors.As(err, &diag) || diag.Code != diagnostic.CodeConflict {
				t.Fatalf("err = %v", err)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("damaged TPM state was replaced: %v", runner.calls)
			}
			if tc.stateFile {
				if got, _ := os.ReadFile(filepath.Join(state, tpmStateFile)); string(got) != "ek" {
					t.Fatalf("damaged TPM state was modified: %q", got)
				}
			}
		})
	}
}

func TestTPMWithoutSwtpmIsUnavailable(t *testing.T) {
	defer func(saved func(string) (string, error)) { lookTPMExecutable = saved }(lookTPMExecutable)
	lookTPMExecutable = func(name string) (string, error) { return "", errors.New(name + " not found") }
	dir := t.TempDir()
	directory, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = directory.Close() }()
	request := StartRequest{ID: "host", TPMStateDir: filepath.Join(dir, "tpm"), TPMCADir: filepath.Join(dir, "tpm-ca")}
	runner := &recordingRunner{}
	live := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner}
	_, err = live.startTPM(context.Background(), request, plannedRuntime(request, dir), directory, dir)
	var diag *diagnostic.Error
	if !errors.As(err, &diag) || diag.Code != diagnostic.CodeUnavailable {
		t.Fatalf("err = %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("ran %v without swtpm", runner.calls)
	}
	if _, statErr := os.Stat(request.TPMStateDir); !os.IsNotExist(statErr) {
		t.Fatalf("TPM state created without swtpm: %v", statErr)
	}
}

func TestStartTPMLaunchesPersistentEmulator(t *testing.T) {
	defer func(saved func(string) (string, error)) { lookTPMExecutable = saved }(lookTPMExecutable)
	lookTPMExecutable = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	dir := t.TempDir()
	state := filepath.Join(dir, "machine", "tpm")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	// An already-manufactured TPM keeps its identity: only swtpm runs.
	if err := os.WriteFile(filepath.Join(state, tpmStateFile), []byte("ek"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, tpmManufacturedFile), []byte(`{"version":1,"ek_certificate":true,"platform_certificate":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = directory.Close() }()
	for _, stale := range []string{tpmSocketName, tpmPIDName} {
		if err := os.WriteFile(filepath.Join(dir, stale), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	request := StartRequest{ID: "host", TPMStateDir: state, TPMCADir: filepath.Join(dir, "tpm-ca")}
	runtime := plannedRuntime(request, dir)
	runner := &swtpmDaemonRunner{t: t}
	sockets := 0
	live := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner, Stat: func(path string) (os.FileInfo, error) {
		if path == runtime.TPMSocketPath && len(runner.calls) == 1 {
			sockets++
			return os.Stat(dir)
		}
		return nil, os.ErrNotExist
	}}
	stop, err := live.startTPM(context.Background(), request, runtime, directory, dir)
	if err != nil || stop == nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 1 || runner.calls[0][0] != "swtpm" || sockets != 1 {
		t.Fatalf("calls = %v sockets = %d", runner.calls, sockets)
	}
	joined := strings.Join(runner.calls[0], " ")
	for _, want := range []string{"socket --tpm2", "--tpmstate dir=" + state, "--ctrl type=unixio,path=" + runtime.TPMSocketPath, "--pid file=" + runtime.TPMPIDFile, "--terminate"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in %s", want, joined)
		}
	}
	if got, err := os.ReadFile(filepath.Join(state, tpmStateFile)); err != nil || string(got) != "ek" {
		t.Fatalf("TPM state replaced: %q %v", got, err)
	}
	daemon := runner.daemons[0].Process.Pid
	if pid, err := readPID(runtime.TPMPIDFile); err != nil || pid != daemon {
		t.Fatalf("TPM PID file names %d (%v), want the launched emulator %d", pid, err, daemon)
	}
	if _, err := os.Stat(filepath.Join(dir, tpmIdentityName)); err != nil {
		t.Fatalf("TPM emulator identity not recorded: %v", err)
	}
	stop()
	if processRunning(t, daemon) {
		t.Fatal("stop left the launched TPM emulator running")
	}
}

// An emulator from an interrupted start keeps the TPM state locked. The next
// start stops exactly that recorded process and keeps the TPM state.
func TestStartTPMStopsRecordedEmulatorFromInterruptedStart(t *testing.T) {
	directory, request, runtime, config := newTPMStartFixture(t)
	runner := &swtpmDaemonRunner{t: t}
	live := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner, Stat: func(string) (os.FileInfo, error) { return os.Stat(config) }}
	if _, err := live.startTPM(t.Context(), request, runtime, directory, config); err != nil {
		t.Fatal(err)
	}
	original := runner.daemons[0].Process.Pid
	if _, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner, Stat: live.Stat}).startTPM(t.Context(), request, runtime, directory, config); err != nil {
		t.Fatal(err)
	}
	if processRunning(t, original) {
		t.Fatal("the emulator from the interrupted start is still running")
	}
	if len(runner.daemons) != 2 || !processRunning(t, runner.daemons[1].Process.Pid) {
		t.Fatalf("launched %d emulators, want a running replacement", len(runner.daemons))
	}
	assertManufactured(t, request.TPMStateDir)
}

// A recorded identity whose PID now belongs to another process (a reused PID)
// is not signaled.
func TestStartTPMDoesNotSignalReusedPID(t *testing.T) {
	directory, request, runtime, config := newTPMStartFixture(t)
	unrelated := startSleepingProcess(t)
	identity, err := runtimeprocess.Live().Identity(unrelated.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	identity.StartTime++
	record, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, tpmIdentityName), record, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(runtime.TPMPIDFile, []byte(strconv.Itoa(unrelated.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &swtpmDaemonRunner{t: t}
	live := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner, Stat: func(string) (os.FileInfo, error) { return os.Stat(config) }}
	if _, err := live.startTPM(t.Context(), request, runtime, directory, config); err != nil {
		t.Fatal(err)
	}
	if !processRunning(t, unrelated.Process.Pid) {
		t.Fatal("a process with a reused PID was signaled")
	}
}

// A PID file without a recorded identity can name any process. Starting does
// not signal it and does not launch a second emulator over the same state.
func TestStartTPMRefusesUnrecordedLiveEmulator(t *testing.T) {
	directory, request, runtime, config := newTPMStartFixture(t)
	unrelated := startSleepingProcess(t)
	if err := os.WriteFile(runtime.TPMPIDFile, []byte(strconv.Itoa(unrelated.Process.Pid)), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &swtpmDaemonRunner{t: t}
	_, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner}).startTPM(t.Context(), request, runtime, directory, config)
	var diagnosticErr *diagnostic.Error
	if !errors.As(err, &diagnosticErr) || diagnosticErr.Code != diagnostic.CodeConflict ||
		diagnosticErr.Summary != "TPM emulator from an earlier start could not be stopped" {
		t.Fatalf("error = %v, want a TPM emulator conflict", err)
	}
	if len(runner.daemons) != 0 {
		t.Fatalf("launched %d emulators over an unrecorded live process", len(runner.daemons))
	}
	if !processRunning(t, unrelated.Process.Pid) {
		t.Fatal("an unrecorded process was signaled")
	}
}

func newTPMStartFixture(t *testing.T) (*os.File, StartRequest, Runtime, string) {
	t.Helper()
	saved := lookTPMExecutable
	t.Cleanup(func() { lookTPMExecutable = saved })
	lookTPMExecutable = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	state, ca, config := newTPMFixture(t)
	if err := manufactureTPM(t.Context(), &swtpmSetupRunner{}, state, ca, config); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := directory.Close(); err != nil {
			t.Error(err)
		}
	})
	request := StartRequest{ID: "host", TPMStateDir: state, TPMCADir: ca}
	return directory, request, plannedRuntime(request, config), config
}

// swtpmDaemonRunner stands in for a daemonizing swtpm: it starts a real,
// long-running process and publishes its PID where swtpm --pid would.
type swtpmDaemonRunner struct {
	t       *testing.T
	calls   [][]string
	daemons []*exec.Cmd
}

func (r *swtpmDaemonRunner) Run(_ context.Context, name string, _ []*os.File, args ...string) error {
	r.calls = append(r.calls, append([]string{name}, args...))
	pidFile := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--pid" {
			pidFile = strings.TrimPrefix(args[i+1], "file=")
		}
	}
	if pidFile == "" {
		return errors.New("swtpm launched without --pid")
	}
	daemon := startSleepingProcess(r.t)
	r.daemons = append(r.daemons, daemon)
	return os.WriteFile(pidFile, []byte(strconv.Itoa(daemon.Process.Pid)), 0o600)
}

func startSleepingProcess(t *testing.T) *exec.Cmd {
	t.Helper()
	command := exec.Command("sleep", "300")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
		// The process was killed above, so Wait reports that signal.
		_ = command.Wait()
	})
	return command
}

// processRunning reports whether pid names a process that has not exited.
// Test children are reaped only at cleanup, so an exited child is a zombie.
func processRunning(t *testing.T, pid int) bool {
	t.Helper()
	identity, err := runtimeprocess.Live().Identity(pid)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		t.Fatal(err)
	}
	return identity.State != 'Z' && identity.State != 'X' && identity.State != 'x'
}

type tpmLauncherFailure struct {
	cause  error
	output string
}

func (e tpmLauncherFailure) Error() string       { return "exit status 1" }
func (e tpmLauncherFailure) Unwrap() error       { return e.cause }
func (e tpmLauncherFailure) DebugOutput() string { return e.output }

func TestStartTPMReportsLauncherStderrAndPreservesCause(t *testing.T) {
	defer func(saved func(string) (string, error)) { lookTPMExecutable = saved }(lookTPMExecutable)
	lookTPMExecutable = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	state, ca, config := newTPMFixture(t)
	if err := manufactureTPM(t.Context(), &swtpmSetupRunner{}, state, ca, config); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := directory.Close(); err != nil {
			t.Error(err)
		}
	})
	request := StartRequest{ID: "host", TPMStateDir: state, TPMCADir: ca}
	cause := errors.New("launcher failure")
	live := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: failingRunner{err: tpmLauncherFailure{cause: cause, output: "swtpm: Could not open logfile for writing: Permission denied\n"}}}
	_, err = live.startTPM(t.Context(), request, plannedRuntime(request, config), directory, config)
	const want = "TPM emulator could not be started\n  executable: swtpm\n  launcher stderr:\n    swtpm: Could not open logfile for writing: Permission denied\n  system error: exit status 1"
	if err == nil || err.Error() != want || !errors.Is(err, cause) {
		t.Fatalf("error = %v, want %q with preserved cause", err, want)
	}
}

func assertCA(t *testing.T, ca string) {
	t.Helper()
	complete, err := inspectTPMCA(ca)
	if err != nil || !complete {
		t.Fatalf("TPM CA not complete: %v %v", complete, err)
	}
	if _, err := os.Stat(ca + tpmCAStagingSuffix); !os.IsNotExist(err) {
		t.Fatalf("CA staging directory left behind: %v", err)
	}
}

// swtpm-localca creates the CA during the first TPM's certificate step. An
// interruption there must not leave a half-built CA that later TPMs are
// signed with; the next start creates the CA again.
func TestInterruptedTPMCACreationIsRetried(t *testing.T) {
	state, ca, config := newTPMFixture(t)
	if err := manufactureTPM(context.Background(), &swtpmSetupRunner{interruptCA: true}, state, ca, config); err == nil {
		t.Fatal("interrupted CA creation reported success")
	}
	if _, err := os.Stat(ca); !os.IsNotExist(err) {
		t.Fatalf("interrupted CA creation left a CA: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ca+tpmCAStagingSuffix, tpmCARootPrefix+"privkey.pem")); err != nil {
		t.Fatalf("fixture did not simulate a partial CA: %v", err)
	}
	if err := manufactureTPM(context.Background(), &swtpmSetupRunner{}, state, ca, config); err != nil {
		t.Fatal(err)
	}
	assertCA(t, ca)
	assertManufactured(t, state)
}

// A CA left half-built by swtpm-localca writing into the CA directory
// directly, before it issued any certificate, is rebuilt.
func TestPartialUnusedTPMCAIsRebuilt(t *testing.T) {
	state, ca, config := newTPMFixture(t)
	if err := os.MkdirAll(ca, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ca, tpmCARootPrefix+"privkey.pem"), []byte("root key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := manufactureTPM(context.Background(), &swtpmSetupRunner{}, state, ca, config); err != nil {
		t.Fatal(err)
	}
	assertCA(t, ca)
}

// A completed CA signs every later TPM; it is never recreated.
func TestCompletedTPMCAIsKept(t *testing.T) {
	state, ca, config := newTPMFixture(t)
	if err := manufactureTPM(context.Background(), &swtpmSetupRunner{}, state, ca, config); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ca, tpmCASigningKey), []byte("original signing key"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := filepath.Join(filepath.Dir(filepath.Dir(state)), "machine-2", "tpm")
	if err := manufactureTPM(context.Background(), &swtpmSetupRunner{}, second, ca, config); err != nil {
		t.Fatal(err)
	}
	localca, _ := os.ReadFile(filepath.Join(config, "swtpm-localca.conf"))
	if !strings.Contains(string(localca), "statedir = "+ca+"\n") {
		t.Fatalf("second TPM not signed by the existing CA: %q", localca)
	}
	if got, _ := os.ReadFile(filepath.Join(ca, tpmCASigningKey)); string(got) != "original signing key" {
		t.Fatalf("CA signing key replaced: %q", got)
	}
	assertManufactured(t, second)
}

// An operator-provided CA (signing key and issuer certificate, no vmctl
// record) is used as is.
func TestOperatorTPMCAIsUsedAsIs(t *testing.T) {
	state, ca, config := newTPMFixture(t)
	if err := os.MkdirAll(ca, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{tpmCASigningKey, tpmCAIssuerCert} {
		if err := os.WriteFile(filepath.Join(ca, f), []byte("operator "+f), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := manufactureTPM(context.Background(), &swtpmSetupRunner{}, state, ca, config); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{tpmCASigningKey, tpmCAIssuerCert} {
		if got, _ := os.ReadFile(filepath.Join(ca, f)); string(got) != "operator "+f {
			t.Fatalf("operator CA %s replaced: %q", f, got)
		}
	}
	if _, err := os.Stat(filepath.Join(ca, tpmCARecordFile)); !os.IsNotExist(err) {
		t.Fatalf("operator CA was marked as vmctl's: %v", err)
	}
}

// A CA that is incomplete but has signed TPMs, or an operator CA staged only
// in part, is reported and left as it is.
func TestDamagedTPMCAIsReportedNotReplaced(t *testing.T) {
	for _, tc := range []struct {
		name  string
		files []string
	}{
		{"issued certificates, signing key lost", []string{tpmCARootPrefix + "cert.pem", tpmCAIssuerCert, tpmCACertSerial}},
		{"operator CA without its issuer certificate", []string{tpmCASigningKey}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, ca, config := newTPMFixture(t)
			if err := os.MkdirAll(ca, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, f := range tc.files {
				if err := os.WriteFile(filepath.Join(ca, f), []byte(f), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			runner := &swtpmSetupRunner{}
			err := manufactureTPM(context.Background(), runner, state, ca, config)
			var diag *diagnostic.Error
			if !errors.As(err, &diag) || diag.Code != diagnostic.CodeConflict {
				t.Fatalf("err = %v", err)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("manufactured with a damaged CA: %v", runner.calls)
			}
			for _, f := range tc.files {
				if got, _ := os.ReadFile(filepath.Join(ca, f)); string(got) != f {
					t.Fatalf("damaged CA file %s modified: %q", f, got)
				}
			}
		})
	}
}

// tpmGeneration is one runtime generation directory of a machine. Every
// start of a machine runs in a new generation under the machine's runtime
// directory.
type tpmGeneration struct {
	request   StartRequest
	runtime   Runtime
	directory *os.File
	path      string
}

func openTPMGeneration(t *testing.T, machineRoot string, request StartRequest, generation string) tpmGeneration {
	t.Helper()
	path := filepath.Join(machineRoot, generation)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	directory, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := directory.Close(); err != nil {
			t.Error(err)
		}
	})
	request.Generation = generation
	return tpmGeneration{request: request, runtime: plannedRuntime(request, path), directory: directory, path: path}
}

// A retried start runs in a new runtime generation. The emulator that an
// interrupted start left in the earlier generation still holds the TPM state
// lock, so the new start stops exactly that recorded process.
func TestStartTPMStopsRecordedEmulatorFromEarlierGeneration(t *testing.T) {
	_, request, _, machineRoot := newTPMStartFixture(t)
	first := openTPMGeneration(t, machineRoot, request, "first")
	second := openTPMGeneration(t, machineRoot, request, "second")
	runner := &swtpmDaemonRunner{t: t}
	stat := func(string) (os.FileInfo, error) { return os.Stat(machineRoot) }
	if _, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner, Stat: stat}).startTPM(t.Context(), first.request, first.runtime, first.directory, first.path); err != nil {
		t.Fatal(err)
	}
	original := runner.daemons[0].Process.Pid
	if _, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner, Stat: stat}).startTPM(t.Context(), second.request, second.runtime, second.directory, second.path); err != nil {
		t.Fatal(err)
	}
	if processRunning(t, original) {
		t.Fatal("the emulator from the earlier generation is still running")
	}
	if len(runner.daemons) != 2 || !processRunning(t, runner.daemons[1].Process.Pid) {
		t.Fatalf("launched %d emulators, want a running replacement", len(runner.daemons))
	}
	assertManufactured(t, request.TPMStateDir)
}

// An earlier generation whose QEMU still runs owns its emulator: the guest
// uses that TPM. The new start reports the conflict and signals nothing.
func TestStartTPMKeepsEmulatorOfRunningEarlierGeneration(t *testing.T) {
	_, request, _, machineRoot := newTPMStartFixture(t)
	first := openTPMGeneration(t, machineRoot, request, "first")
	second := openTPMGeneration(t, machineRoot, request, "second")
	runner := &swtpmDaemonRunner{t: t}
	stat := func(string) (os.FileInfo, error) { return os.Stat(machineRoot) }
	if _, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner, Stat: stat}).startTPM(t.Context(), first.request, first.runtime, first.directory, first.path); err != nil {
		t.Fatal(err)
	}
	live := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner, Stat: stat, Process: fixedProcess{alive: true}}
	_, err := live.startTPM(t.Context(), second.request, second.runtime, second.directory, second.path)
	const want = "TPM state is in use by another runtime of this machine\n  TPM state: " + "%s" + "\n  runtime directory: %s\n  hint: stop the machine's running QEMU process, then start the machine again"
	if err == nil || err.Error() != fmt.Sprintf(want, request.TPMStateDir, first.path) {
		t.Fatalf("error = %v, want a TPM state conflict", err)
	}
	var diagnosticErr *diagnostic.Error
	if !errors.As(err, &diagnosticErr) || diagnosticErr.Code != diagnostic.CodeConflict {
		t.Fatalf("error = %#v, want a conflict diagnostic", err)
	}
	if len(runner.daemons) != 1 || !processRunning(t, runner.daemons[0].Process.Pid) {
		t.Fatal("the emulator of a running generation was signaled or replaced")
	}
}

// swtpm_setup reports why manufacturing failed on stderr, for example an
// AppArmor denial on the TPM state directory. Keep it in the diagnostic.
func TestManufactureTPMReportsSetupStderrAndPreservesCause(t *testing.T) {
	state, ca, config := newTPMFixture(t)
	if err := os.MkdirAll(filepath.Dir(state), 0o700); err != nil {
		t.Fatal(err)
	}
	cause := errors.New("launcher failure")
	runner := failingRunner{err: tpmLauncherFailure{cause: cause, output: "swtpm_setup: Could not open TPM state: Permission denied\n"}}
	err := manufactureTPM(t.Context(), runner, state, ca, config)
	const want = "TPM could not be manufactured\n  executable: swtpm_setup\n  launcher stderr:\n    swtpm_setup: Could not open TPM state: Permission denied\n  system error: exit status 1"
	if err == nil || err.Error() != want || !errors.Is(err, cause) {
		t.Fatalf("error = %v, want %q with preserved cause", err, want)
	}
	if _, statErr := os.Stat(state); !os.IsNotExist(statErr) {
		t.Fatalf("failed manufacturing left TPM state: %v", statErr)
	}
}

// swtpm --terminate exits only some time after QEMU disconnects. Stop and Kill
// wait for that recorded emulator too, so a restart does not race it for the
// TPM state lock and deleting the machine does not remove state it may still
// write.
func TestStopAndKillStopTheRecordedTPMEmulator(t *testing.T) {
	for _, operation := range []string{"stop", "kill", "already exited"} {
		t.Run(operation, func(t *testing.T) {
			directory, request, runtime, config := newTPMStartFixture(t)
			runner := &swtpmDaemonRunner{t: t}
			stat := func(string) (os.FileInfo, error) { return os.Stat(config) }
			if _, err := (&Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Runner: runner, Stat: stat}).startTPM(t.Context(), request, runtime, directory, config); err != nil {
				t.Fatal(err)
			}
			emulator := runner.daemons[0].Process.Pid
			client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Monitor: &recordingControlMonitor{}, Process: fixedProcess{}}
			target := Target{ID: "host", Runtime: runtime}
			stop := client.Stop
			if operation == "kill" {
				stop = client.Kill
			} else if operation == "already exited" {
				stop = client.CleanupExitedRuntime
			}
			if err := stop(t.Context(), target); err != nil {
				t.Fatal(err)
			}
			if processRunning(t, emulator) {
				t.Fatalf("%s returned while the TPM emulator still runs", operation)
			}
			assertManufactured(t, request.TPMStateDir)
		})
	}
}

// A machine without a TPM has no emulator record; Stop does nothing more.
func TestStopWithoutTPMEmulatorRecord(t *testing.T) {
	dir := t.TempDir()
	client := &Live{NativeExecutable: func(name string) (string, error) { return name, nil }, Monitor: &recordingControlMonitor{}, Process: fixedProcess{}}
	target := Target{ID: "host", Runtime: Runtime{PIDFile: filepath.Join(dir, "qemu.pid"), QMPPath: filepath.Join(dir, "qmp.sock")}}
	if err := client.Stop(t.Context(), target); err != nil {
		t.Fatal(err)
	}
}
