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
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/NVIDIA/vmctl/internal/action"
	"github.com/NVIDIA/vmctl/internal/architecture"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/hostcheck"
	"github.com/NVIDIA/vmctl/internal/launch"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/tpmclear"
)

const (
	tpmSocketName = "swtpm.sock"
	tpmPIDName    = "swtpm.pid"
	tpmLogName    = "swtpm.log"
	// tpmIdentityName records the PID, start time and host boot ID of the
	// emulator vmctl launched, so a later start can stop exactly that process.
	tpmIdentityName = "swtpm-process.json"
	// tpmStateFile is the swtpm TPM 2.0 state that holds the endorsement key,
	// its certificate and the NV indexes.
	tpmStateFile = "tpm2-00.permall"
	// tpmManufacturedFile marks a TPM state directory whose manufacturing
	// finished: swtpm_setup created the endorsement key and wrote both
	// certificates. swtpm writes tpmStateFile before its certificate tool
	// runs, so that file alone does not mean the TPM is complete.
	tpmManufacturedFile = "vmctl-manufactured.json"
	// tpmStagingSuffix names the sibling directory a new TPM is manufactured
	// in. It is renamed to the state directory only once complete, so the
	// state directory is either absent or fully manufactured.
	tpmStagingSuffix = ".manufacturing"
	// A CA that vmctl lets swtpm-localca create is built in a sibling staging
	// directory and committed with tpmCARecordFile only once its signing key
	// and issuer certificate exist.
	tpmCAStagingSuffix = ".creating"
	tpmCARecordFile    = "vmctl-ca.json"
	tpmCASigningKey    = "signkey.pem"
	tpmCAIssuerCert    = "issuercert.pem"
	// tpmCACertSerial is written by swtpm-localca when it issues a
	// certificate, so its presence means TPM certificates chain to this CA.
	tpmCACertSerial = "certserial"
	// tpmCARootPrefix names the root CA files swtpm-localca writes when it
	// creates a CA itself; an operator-provided CA has none of them.
	tpmCARootPrefix = "swtpm-localca-rootca-"
)

// tpmManufactureRecord is the content of tpmManufacturedFile.
type tpmManufactureRecord struct {
	Version             int  `json:"version"`
	EKCertificate       bool `json:"ek_certificate"`
	PlatformCertificate bool `json:"platform_certificate"`
}

func (r tpmManufactureRecord) complete() bool {
	return r.Version == 1 && r.EKCertificate && r.PlatformCertificate
}

// swtpmLocalCATools lists where distributions install swtpm_setup's
// certificate tool; vm doctor checks the same paths.
var swtpmLocalCATools = hostcheck.SwtpmLocalCATools

// lookTPMExecutable is replaced in tests.
var lookTPMExecutable = exec.LookPath

// tpmDevice is the TPM 2.0 front end each guest platform's firmware
// discovers: a CRB interface on x86_64 and a sysbus TIS device on Arm virt.
func tpmDevice(guestISA string) string {
	if guestISA == architecture.AArch64 {
		return "tpm-tis-device"
	}
	return "tpm-crb"
}

func tpmToolsUnavailable(missing string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "TPM emulator is not installed",
		Fields: []diagnostic.Field{{Label: "required executable", Value: missing}},
		Hint:   "install swtpm and swtpm-tools on the host, or remove tpm from the machine", Cause: cause,
	}
}

// manufactureTPM gives a new TPM the endorsement-key and platform
// certificates real TPMs ship with, signed by the CA in caDir. Attestation
// refuses a TPM whose endorsement key has no certificate.
//
// A TPM is manufactured in a sibling staging directory. Only after
// swtpm_setup and its certificate tool succeed is the completion record
// written there (atomically) and the staging directory renamed to stateDir.
// An interrupted run therefore leaves no stateDir, and the next call starts
// over from a fresh staging directory. A stateDir with a valid completion
// record is never manufactured again, so the TPM keeps its identity.
//
// A stateDir without the record can only come from manufacturing that never
// finished, including state written before this record existed. Its
// endorsement key may lack certificates and nothing cheap can tell, so it is
// discarded and the TPM manufactured again. A record that exists but cannot
// be read is not discarded: that is damage to a completed TPM, and replacing
// it would silently change the TPM's identity.
func manufactureTPM(ctx context.Context, runner Runner, stateDir, caDir, configDir string) error {
	complete, err := tpmManufactured(stateDir)
	if err != nil || complete {
		return err
	}
	if _, err := os.Lstat(stateDir); err == nil {
		if err := action.Do(ctx, "discard incomplete TPM state", func() error {
			return discardTPMDir(stateDir)
		}); err != nil {
			return fmt.Errorf("discard incomplete TPM state: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect TPM state: %w", err)
	}
	tool := ""
	for _, candidate := range swtpmLocalCATools {
		if _, err := os.Stat(candidate); err == nil {
			tool = candidate
			break
		}
	}
	if tool == "" {
		return tpmToolsUnavailable("swtpm-localca", nil)
	}
	// Every TPM in a state directory shares caDir. Hold its lock while the CA
	// may be created and a TPM is signed with it, so two machines starting at
	// once cannot both create (and one discard) the CA.
	unlock, err := lockTPMCA(ctx, caDir)
	if err != nil {
		return err
	}
	defer unlock()
	caComplete, err := inspectTPMCA(caDir)
	if err != nil {
		return err
	}
	// signingDir is where swtpm-localca reads (or, for a new CA, creates) the
	// CA for this run: caDir itself, or a staging directory committed below.
	signingDir, caStaging := caDir, ""
	if !caComplete {
		if err := discardTPMDir(caDir); err != nil {
			return fmt.Errorf("discard incomplete TPM CA: %w", err)
		}
		caStaging = caDir + tpmCAStagingSuffix
		if err := discardTPMDir(caStaging); err != nil {
			return fmt.Errorf("discard interrupted TPM CA creation: %w", err)
		}
		if err := os.MkdirAll(caStaging, 0o700); err != nil {
			return fmt.Errorf("create TPM CA staging directory: %w", err)
		}
		signingDir = caStaging
	}
	staging := stateDir + tpmStagingSuffix
	if err := discardTPMDir(staging); err != nil {
		return fmt.Errorf("discard interrupted TPM manufacturing: %w", err)
	}
	if err := os.MkdirAll(staging, 0o700); err != nil {
		return fmt.Errorf("create TPM staging directory: %w", err)
	}
	// swtpm-localca creates its own CA in signingDir when it holds none.
	files := map[string]string{
		"swtpm-localca.conf":    fmt.Sprintf("statedir = %[1]s\nsigningkey = %[1]s/signkey.pem\nissuercert = %[1]s/issuercert.pem\ncertserial = %[1]s/certserial\n", signingDir),
		"swtpm-localca.options": "--platform-manufacturer vmctl\n--platform-version 2.1\n--platform-model vmctl\n",
		"swtpm_setup.conf": fmt.Sprintf("create_certs_tool = %s\ncreate_certs_tool_config = %s\ncreate_certs_tool_options = %s\n",
			tool, filepath.Join(configDir, "swtpm-localca.conf"), filepath.Join(configDir, "swtpm-localca.options")),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(configDir, name), []byte(content), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	if err := action.Do(ctx, "manufacture TPM", func() error {
		state, directory := staging, ""
		if strings.Contains(staging, ",") {
			state, directory = ".", staging
		}
		return runTPMCommand(ctx, runner, directory, "swtpm_setup", "--tpm2", "--tpmstate", state,
			"--config", filepath.Join(configDir, "swtpm_setup.conf"),
			"--create-ek-cert", "--create-platform-cert", "--lock-nvram", "--not-overwrite")
	}); err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "TPM could not be manufactured", Fields: launcherFields("swtpm_setup", err), Cause: err}
	}
	if info, err := os.Stat(filepath.Join(staging, tpmStateFile)); err != nil || !info.Mode().IsRegular() {
		return fmt.Errorf("manufacture TPM: swtpm_setup left no %s", tpmStateFile)
	}
	if caStaging != "" {
		if err := commitTPMCA(caStaging, caDir); err != nil {
			return err
		}
	}
	record, err := json.Marshal(tpmManufactureRecord{Version: 1, EKCertificate: true, PlatformCertificate: true})
	if err != nil {
		return err
	}
	if err := writeFileSynced(staging, tpmManufacturedFile, record); err != nil {
		return fmt.Errorf("record TPM manufacturing: %w", err)
	}
	if err := os.Rename(staging, stateDir); err != nil {
		return fmt.Errorf("commit manufactured TPM: %w", err)
	}
	if err := syncDir(filepath.Dir(stateDir)); err != nil {
		return fmt.Errorf("commit manufactured TPM: %w", err)
	}
	return nil
}

// inspectTPMCA reports whether caDir holds a usable CA: its signing key and
// issuer certificate, whether vmctl had swtpm-localca create them or the
// operator placed them there. A usable CA is never modified.
//
// Anything else is an incomplete CA. vmctl creates its CA in a staging
// directory and commits it whole, so a partial caDir comes either from
// swtpm-localca writing into caDir directly (an interruption under an earlier
// revision) or from an operator who has staged only part of their own CA. It
// is safe to rebuild only when swtpm-localca created it and it never issued a
// certificate: no TPM certificate chains to it. Otherwise it is reported,
// since replacing it would orphan existing TPM certificates or an operator's
// key.
func inspectTPMCA(caDir string) (bool, error) {
	entries, err := os.ReadDir(caDir)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect TPM CA: %w", err)
	}
	present := map[string]bool{}
	created := false
	for _, entry := range entries {
		present[entry.Name()] = entry.Type().IsRegular()
		if strings.HasPrefix(entry.Name(), tpmCARootPrefix) {
			created = true
		}
	}
	key, cert := regularNonEmpty(filepath.Join(caDir, tpmCASigningKey)), regularNonEmpty(filepath.Join(caDir, tpmCAIssuerCert))
	if key && cert {
		return true, nil
	}
	if present[tpmCACertSerial] {
		return false, damagedTPMCA(caDir, "its signing key or issuer certificate is missing, but it has issued TPM certificates")
	}
	if (present[tpmCASigningKey] || present[tpmCAIssuerCert]) && !created {
		return false, damagedTPMCA(caDir, "it holds only part of a CA; provide both "+tpmCASigningKey+" and "+tpmCAIssuerCert)
	}
	return false, nil
}

// lockTPMCA takes an exclusive lock on caDir's lock file, next to caDir.
func lockTPMCA(ctx context.Context, caDir string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(caDir), 0o700); err != nil {
		return nil, fmt.Errorf("create TPM CA parent directory: %w", err)
	}
	lock, err := os.OpenFile(caDir+".lock", os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- fixed lock file next to the managed TPM CA directory
	if err != nil {
		return nil, fmt.Errorf("open TPM CA lock: %w", err)
	}
	for {
		err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) {
			_ = lock.Close()
			return nil, fmt.Errorf("lock TPM CA: %w", err)
		}
		select {
		case <-ctx.Done():
			_ = lock.Close()
			return nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	return func() {
		_ = unix.Flock(int(lock.Fd()), unix.LOCK_UN)
		_ = lock.Close()
	}, nil
}

func regularNonEmpty(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// commitTPMCA moves a CA swtpm-localca created in staging into caDir once
// its signing key and issuer certificate exist.
func commitTPMCA(staging, caDir string) error {
	if !regularNonEmpty(filepath.Join(staging, tpmCASigningKey)) || !regularNonEmpty(filepath.Join(staging, tpmCAIssuerCert)) {
		return fmt.Errorf("create TPM CA: swtpm-localca left no %s and %s", tpmCASigningKey, tpmCAIssuerCert)
	}
	record, err := json.Marshal(struct {
		Version int    `json:"version"`
		Creator string `json:"creator"`
	}{1, "swtpm-localca"})
	if err != nil {
		return err
	}
	if err := writeFileSynced(staging, tpmCARecordFile, record); err != nil {
		return fmt.Errorf("record TPM CA: %w", err)
	}
	if err := os.Rename(staging, caDir); err != nil {
		return fmt.Errorf("commit TPM CA: %w", err)
	}
	if err := syncDir(filepath.Dir(caDir)); err != nil {
		return fmt.Errorf("commit TPM CA: %w", err)
	}
	return nil
}

func damagedTPMCA(caDir, reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "TPM CA is incomplete: " + reason,
		Fields: []diagnostic.Field{{Label: "TPM CA", Value: caDir}},
		Hint:   "restore the CA's " + tpmCASigningKey + " and " + tpmCAIssuerCert + "; replacing the CA invalidates the certificates of every TPM it signed",
	}
}

// tpmManufactured reports whether stateDir holds a completely manufactured
// TPM. A missing directory is not an error.
func tpmManufactured(stateDir string) (bool, error) {
	data, err := os.ReadFile(filepath.Join(stateDir, tpmManufacturedFile)) // #nosec G304 -- fixed record name in the machine's managed TPM state directory
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect TPM state: %w", err)
	}
	var record tpmManufactureRecord
	if err := json.Unmarshal(data, &record); err != nil || !record.complete() {
		return false, damagedTPM(stateDir, "its manufacturing record is unreadable")
	}
	if info, err := os.Stat(filepath.Join(stateDir, tpmStateFile)); err != nil || !info.Mode().IsRegular() {
		return false, damagedTPM(stateDir, "its state file is missing")
	}
	return true, nil
}

func damagedTPM(stateDir, reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "TPM state is damaged: " + reason,
		Fields: []diagnostic.Field{{Label: "TPM state", Value: stateDir}},
		Hint:   "remove the TPM state directory to manufacture a new TPM; the machine's TPM identity changes",
	}
}

// discardTPMDir removes a TPM state or staging directory that does not hold
// a completed TPM. Only that one directory is removed.
func discardTPMDir(path string) error {
	if path == "" || filepath.Clean(path) == string(filepath.Separator) {
		return fmt.Errorf("refusing to remove %q", path)
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := os.RemoveAll(path); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func writeFileSynced(dir, name string, data []byte) error {
	temp, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer func() { _ = os.Remove(tempName) }()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempName, filepath.Join(dir, name)); err != nil {
		return err
	}
	return syncDir(dir)
}

func syncDir(path string) error {
	directory, err := os.Open(path) // #nosec G304 -- path is a managed TPM state directory or its parent being durably synchronized
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

// startTPM launches a TPM 2.0 emulator whose state persists in
// request.TPMStateDir. With --terminate, swtpm exits once QEMU disconnects,
// so it follows the QEMU lifetime. The returned function stops an emulator
// that QEMU never took over.
//
// The launch records the emulator's process identity next to its PID file.
// An emulator from an interrupted start has no QEMU to disconnect from, so it
// keeps running and holds the TPM state lock; the next start stops exactly
// that recorded process before it launches a new one. The TPM state itself is
// left as it is, so the TPM keeps its identity.
func (c *Live) startTPM(ctx context.Context, request StartRequest, runtime Runtime, directory *os.File, directoryPath string) (func(), error) {
	noop := func() {}
	if request.TPMStateDir == "" || runtime.TPMSocketPath == "" {
		return noop, nil
	}
	for _, executable := range []string{"swtpm", "swtpm_setup"} {
		if _, err := lookTPMExecutable(executable); err != nil {
			return noop, tpmToolsUnavailable(executable, err)
		}
	}
	identityPath := filepath.Join(directoryPath, tpmIdentityName)
	// Only a process that matches the recorded identity is signaled. A PID
	// file without a record that names a live process is reported, never
	// signaled, because its PID may have been reused.
	if err := action.Do(ctx, "stop interrupted TPM emulator", func() error {
		if err := launch.ValidateExisting(identityPath, runtime.TPMPIDFile); err != nil {
			return err
		}
		return launch.Stop(ctx, identityPath)
	}); err != nil {
		if ctx.Err() != nil {
			return noop, err
		}
		return noop, tpmEmulatorStopError(runtime.TPMPIDFile, err)
	}
	if err := c.stopEarlierTPMEmulators(ctx, request, directoryPath); err != nil {
		return noop, err
	}
	// swtpm publishes its own PID file; launch removes a stale one under its lock.
	for _, stale := range []struct{ name, artifact string }{{tpmSocketName, "TPM socket"}, {tpmLogName, "TPM log"}} {
		if err := action.Do(ctx, "remove stale "+stale.artifact, func() error {
			return removeRuntimeArtifact(directory, directoryPath, stale.name, stale.artifact)
		}); err != nil {
			return noop, err
		}
	}
	// The state directory itself appears only once its TPM is manufactured.
	if err := os.MkdirAll(filepath.Dir(request.TPMStateDir), 0o700); err != nil {
		return noop, fmt.Errorf("create TPM state parent directory: %w", err)
	}
	runner := c.Runner
	if runner == nil {
		runner = execRunner{}
	}
	if err := manufactureTPM(ctx, runner, request.TPMStateDir, request.TPMCADir, directoryPath); err != nil {
		return noop, err
	}
	// Restoring saved execution must preserve the TPM state the guest froze
	// against. Leave its clear request pending until a subsequent cold boot.
	if request.RestoreExecution == "" {
		if err := tpmclear.ApplyPendingClear(ctx, request.TPMStateDir); err != nil {
			return noop, err
		}
	}
	arguments := []string{"socket", "--tpm2",
		"--tpmstate", "dir=" + request.TPMStateDir,
		"--ctrl", "type=unixio,path=" + runtime.TPMSocketPath,
		"--pid", "file=" + runtime.TPMPIDFile,
		"--log", "file=" + filepath.Join(directoryPath, tpmLogName),
		"--daemon", "--terminate"}
	workingDirectory := ""
	if strings.Contains(request.TPMStateDir, ",") {
		// swtpm has no escaping for commas in its state option. Use the
		// state directory as cwd while keeping runtime paths absolute.
		workingDirectory = request.TPMStateDir
		arguments[3] = "dir=."
	}
	if err := action.Do(ctx, "start TPM emulator", func() error {
		return launch.Launch(ctx, launch.Spec{
			Operation: "swtpm start", Executable: "swtpm", Arguments: arguments,
			PIDFile: runtime.TPMPIDFile, IdentityPath: identityPath,
			Run: func(ctx context.Context) error {
				if err := runTPMCommand(ctx, runner, workingDirectory, "swtpm", arguments...); err != nil {
					return err
				}
				return waitForTPMPID(ctx, runtime.TPMPIDFile)
			},
		})
	}); err != nil {
		return noop, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "TPM emulator could not be started", Fields: launcherFields("swtpm", err), Cause: err}
	}
	stop := func() {
		// Cleanup also runs after cancellation; launch.Stop bounds its own wait.
		if err := launch.Stop(context.WithoutCancel(ctx), identityPath); err != nil {
			logging.Warn(ctx, "TPM emulator could not be stopped after a failed start; the next start stops it", "identity_path", identityPath, "error", err)
		}
	}
	stat := c.Stat
	if stat == nil {
		stat = os.Stat
	}
	for deadline := time.Now().Add(10 * time.Second); ; {
		if _, err := stat(runtime.TPMSocketPath); err == nil {
			return stop, nil
		}
		if err := ctx.Err(); err != nil {
			stop()
			return noop, err
		}
		if time.Now().After(deadline) {
			stop()
			return noop, errors.New("swtpm socket did not appear")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func runTPMCommand(ctx context.Context, runner Runner, directory, executable string, args ...string) error {
	if directory == "" {
		return runner.Run(ctx, executable, nil, args...)
	}
	directoryRunner, ok := runner.(DirectoryRunner)
	if !ok {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "TPM launcher cannot set a working directory",
			Fields: []diagnostic.Field{{Label: "executable", Value: executable}, {Label: "working directory", Value: directory}},
			Hint:   "use a launcher that supports per-process working directories",
		}
	}
	return directoryRunner.RunInDirectory(ctx, directory, executable, nil, args...)
}

// stopEarlierTPMEmulators stops the emulators that interrupted starts left in
// the machine's earlier runtime generations. Every start runs in a new
// generation directory, so a retried start never finds such an emulator in
// its own directory, but the emulator still holds the TPM state lock and the
// new emulator cannot start. An emulator is stopped only through its recorded
// identity, and never while the QEMU of its generation runs.
func (c *Live) stopEarlierTPMEmulators(ctx context.Context, request StartRequest, directoryPath string) error {
	if request.Generation == "" || request.Generation == "legacy" {
		return nil
	}
	machineRoot := filepath.Dir(directoryPath)
	entries, err := os.ReadDir(machineRoot)
	if err != nil {
		return runtimeValidationError(machineRoot, "machine runtime directory cannot be read", err)
	}
	for _, entry := range entries {
		// ReadDir does not follow symbolic links, so IsDir excludes them.
		if !entry.IsDir() || entry.Name() == request.Generation {
			continue
		}
		generationPath := filepath.Join(machineRoot, entry.Name())
		identityPath := filepath.Join(generationPath, tpmIdentityName)
		pidFile := filepath.Join(generationPath, tpmPIDName)
		if _, err := os.Lstat(identityPath); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return tpmEmulatorStopError(pidFile, err)
		}
		running, err := c.process().Alive(filepath.Join(generationPath, "qemu.pid"))
		if err != nil {
			return tpmEmulatorStopError(pidFile, err)
		}
		if running {
			return &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "TPM state is in use by another runtime of this machine",
				Fields: []diagnostic.Field{{Label: "TPM state", Value: request.TPMStateDir}, {Label: "runtime directory", Value: generationPath}},
				Hint:   "stop the machine's running QEMU process, then start the machine again",
			}
		}
		if err := action.Do(ctx, "stop TPM emulator from an earlier runtime", func() error {
			return launch.Stop(ctx, identityPath)
		}); err != nil {
			if ctx.Err() != nil {
				return err
			}
			return tpmEmulatorStopError(pidFile, err)
		}
	}
	return nil
}

// stopTPMEmulator stops the recorded emulator of a runtime whose QEMU has
// exited. swtpm --terminate exits on its own once QEMU disconnects, but only
// some time later; waiting here keeps a restart from racing it for the TPM
// state lock and a delete from removing state it may still write. A runtime
// without a TPM has no record and needs nothing.
func (c *Live) stopTPMEmulator(ctx context.Context, directoryPath string) error {
	identityPath := filepath.Join(directoryPath, tpmIdentityName)
	pidFile := filepath.Join(directoryPath, tpmPIDName)
	if _, err := os.Lstat(identityPath); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return tpmEmulatorStopError(pidFile, err)
	}
	if err := action.Do(ctx, "stop TPM emulator", func() error {
		return launch.Stop(ctx, identityPath)
	}); err != nil {
		if ctx.Err() != nil {
			return err
		}
		return tpmEmulatorStopError(pidFile, err)
	}
	return nil
}

// launcherFields names a failed swtpm tool and keeps the stderr it captured,
// which holds the reason, such as an AppArmor permission denial.
func launcherFields(executable string, err error) []diagnostic.Field {
	fields := []diagnostic.Field{{Label: "executable", Value: executable}}
	var detail interface{ DebugOutput() string }
	if errors.As(err, &detail) {
		if output := strings.TrimSpace(detail.DebugOutput()); output != "" {
			fields = append(fields, diagnostic.Field{Label: "launcher stderr", Lines: strings.Split(output, "\n")})
		}
	}
	return fields
}

func tpmEmulatorStopError(pidFile string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "TPM emulator from an earlier start could not be stopped",
		Fields: []diagnostic.Field{{Label: "TPM PID file", Value: pidFile}},
		Hint:   "stop the swtpm process that uses this PID file, then start the machine again", Cause: cause,
	}
}

// waitForTPMPID waits for swtpm to publish its PID file. A daemonized swtpm
// writes it from the child process, which can finish after the launcher exits.
func waitForTPMPID(ctx context.Context, pidFile string) error {
	for deadline := time.Now().Add(10 * time.Second); ; {
		_, err := readPID(pidFile)
		if err == nil {
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, ErrInvalidPIDFile) {
			return fmt.Errorf("read swtpm PID file: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("swtpm did not publish its PID file %s", pidFile)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
