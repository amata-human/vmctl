<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Host dependency and setup commands

Vmctl can inspect and apply its supported Linux host prerequisites without
invoking `sudo` itself. Read-only commands print the intended work. Mutating
commands require both an explicit option and an already-root process.

The automatic installation path supports Linux on amd64 and arm64. Host setup
selects the first available package-manager executable in this order: `apt-get`,
`dnf`, then `yum`. It maps Vmctl's dependencies to that package manager's package
names and configures HashiCorp's Packer repository for the selected ecosystem.

VMs with `allow_egress` or `--allow-egress` require QEMU 8.0 or newer.
Installation support does not guarantee that a distribution supplies that
version: Ubuntu 22.04 ships QEMU 6.2, so its default emulator cannot launch
these VMs. Provide QEMU 8.0 or newer in the daemon's PATH before using egress.
Installing `--native-devices` alone does not change the emulator selected for
ordinary VMs; the managed frontend is selected only for native-device launches.

## Setup command

Review the setup plan without changing the host:

```sh
vm host setup
```

Apply setup, including packages used by checked-in image builds:

```sh
sudo vm host setup --apply --build-tools
```

The required set includes QEMU, `qemu-img`, passt, iPXE ROMs, iproute2, OpenSSH,
ACL, util-linux, WireGuard tools, Packer, the `swtpm` and `swtpm-tools`
packages that back VMs with a persistent TPM, and the host's systemd user manager
with `systemctl`. `vm doctor` requires the `swtpm` emulator and the `swtpm_setup`
and `swtpm-localca` tools it uses to manufacture a TPM; `swtpm-localca` is found
in the distribution's library directory or as `/usr/bin/swtpm_localca`. On APT hosts, `vm` installs HashiCorp's HTTPS source with a
repository-specific ASCII signing key and deb822 source. It does not use the
deprecated `apt-key` command or trust the key for unrelated repositories. On
DNF/YUM hosts, setup installs HashiCorp's RPM repository configuration. The
package names and repository configuration are selected by the detected package
manager. `--build-tools` additionally installs the distribution's `xorriso`,
QEMU user-mode emulation, and AArch64 cross-compiler packages.

Setup installs the USB redirection runtime library before activating a managed
QEMU runtime, including when using a prebuilt archive or a preinstalled runtime
directory. APT hosts install `libusbredirparser1` (provided by
`libusbredirparser1t64` on newer 64-bit distributions); DNF/YUM hosts install
`usbredir`. These runtime dependencies are separate from the development
packages required for source builds. With `--skip-deps`, the library must already
be installed.

On Rocky Linux, native QEMU build dependencies require the CRB repository. If
CRB exists but is disabled, `vm host setup --apply --native-devices` explains
that enabling it changes DNF repository configuration and asks for confirmation
before proceeding. Answer `y` to enable it, or pass `--accept-all` to accept
the repository change without a prompt. The default answer is no.

Passt is a required Vmctl-managed dependency on every supported host. Dependency
installation adds the selected distribution's compiler, `curl`, and `xz` packages, downloads
the pinned `2026_01_20.386b5f5` source archive, verifies its SHA-256 checksum,
and builds it with the host compiler. No opt-in flag is needed.

The executable is installed atomically at
`/usr/local/lib/vm/passt/2026_01_20.386b5f5/passt`; a failed build preserves an
existing executable. Both VM networking and `vm doctor` use this exact managed
path, regardless of `PATH` or any distro passt installation. This release
includes the TCP ACK fix needed for guest NAT traffic, including pod egress.

After upgrading Vmctl, run `sudo vm host setup --apply` before starting VMs.
`--skip-deps` assumes that this managed dependency is already installed; it does
not enable a fallback. Restart existing VMs through `vm` to move their running
networking processes onto the managed release. Distro packages and older
source builds are left in place for other consumers.

When the distribution installs `/etc/apparmor.d/usr.bin.swtpm`, host setup
adds owner-only access for vmctl's TPM log, PID file, and socket under
`/run/user/<uid>/vm/<machine>/<generation>/` to
`/etc/apparmor.d/local/usr.bin.swtpm` and reloads the profile. Existing local
rules and the packaged profile are preserved. Repeated setup runs do not
duplicate rules and always reload the profile, including after an interrupted
setup. Distributions without that profile need no override. A custom
`XDG_RUNTIME_DIR` outside `/run/user/<uid>` and the paths already permitted by
the distribution profile requires an administrator-provided local rule.

Setup marks the rule as reloaded only after the profile reload succeeds.
`vm doctor` checks that these permissions are configured on disk with that
mark and recommends rerunning host setup when they are missing or a setup
stopped before the reload. It does not inspect the kernel's loaded policy;
rerun host setup to reload it. A TPM launch failure includes the
launcher stderr, so AppArmor failures such as a log-file permission denial are
visible.

## Setup modes

Production setup installs the currently running executable as
`/usr/local/bin/vm`, installs the required dependency set including Packer,
configures Packer's signed package repository, installs a persistent
udev ACL rule, and writes `/etc/modules-load.d/vmctl.conf` so `vhost_vsock`
loads on every boot. It also loads the module immediately when module loading
is available and grants read/write access to existing `/dev/kvm` and
`/dev/vhost-vsock` devices. On hosts that provide AppArmor policy ABI 4.0,
setup also writes and reloads the executable-specific `userns` profile required
by Ubuntu 24.04 and newer. AppArmor 3 hosts such as Ubuntu 22.04 do not mediate unprivileged user
namespaces with this policy language, so setup skips the profile and removes a
stale setup-owned copy if an earlier installation left one behind. If the host
restriction is enabled but ABI 4.0 is missing, setup stops with package-repair
guidance instead of claiming success without the required exemption.

KVM is an optional acceleration capability: `vm doctor` reports it, but a
missing or inaccessible `/dev/kvm` does not make the host unready because
native guests can use QEMU software emulation. The vhost-vsock device remains
required.

Development mode authorizes the absolute path of the currently running binary
without replacing `/usr/local/bin/vm`:

```sh
sudo vm host setup --apply --development
```

Use `--skip-deps` when packages are managed separately. Setup derives the
device ACL user from `SUDO_UID`; direct root automation must pass an explicit
nonzero `--user-id`.

Vmctl never invokes `sudo`, prompts for credentials, or elevates itself. A
read-only invocation performs no package, filesystem, AppArmor, udev, module,
ACL, or database mutation.

### Repair vsock access after reboot

Older versions loaded `vhost_vsock` during setup without configuring it to
load at boot. After a reboot, `/dev/vhost-vsock` could exist without the
invoking user's ACL, causing `vm doctor` to report missing vsock access and
QEMU to exit with `failed to open vhost device: Permission denied`.

After updating `vm`, reapply setup once to install the boot configuration and
restore access immediately:

```sh
sudo vm host setup --apply --development --skip-deps
vm doctor
```

This keeps the current executable location and skips package installation.
No reboot is needed. On subsequent boots, the module loads automatically and
the installed udev rule grants device access again.

## Native PCI device runtime

Every VM uses a managed QEMU runtime, including VMs without native devices.
There is no implicit fallback to the daemon's `PATH`. Host setup installs the
pinned QEMU 11.1.0 frontend for both x86_64 and aarch64 guests:

```sh
vm host setup
sudo vm host setup --apply
vm setup
```

With no runtime configuration, setup builds from the pinned source and QMP wheel.
The existing `--native-devices` flag remains accepted. `--skip-deps` skips package
installation, but still verifies or installs QEMU. Source build prerequisites
must already be installed when using that flag.

Build without activating, or select a previously built directory:

```sh
vm host qemu-build /var/tmp/qemu-builds
sudo vm host qemu-use /opt/vmctl/qemu/BUILD_ID BUILD_ID
```

`qemu-build` prints the completed runtime directory to stdout and sends build
output to stderr. It does not change the active runtime. Each directory includes
`vmctl-runtime.json`: the build ID, QEMU version, host architecture, and SHA-256
inventory of its files and internal relative links. The build ID identifies the
source inputs, frontend, recipe, manifest format, and host architecture. The
inventory verifies the installed artifact; it is not a signature.

To use a preinstalled directory, set these daemon options in `.vm.cfg`:

```yaml
qemu_runtime_path: /opt/vmctl/qemu/BUILD_ID
qemu_runtime_build_id: BUILD_ID
```

The path must be absolute. Setup verifies the full inventory, both emulators'
versions, and frontend capabilities before registering the directory. It skips
compilation and compiler dependency installation. Keep registered directories
immutable and available for as long as VMs or checkpoints reference them.

Alternatively, distribute a tar.gz containing the runtime directory's contents
(`bin/`, `share/`, and `vmctl-runtime.json` at the archive root):

```yaml
native-qemu:
  prebuilt-url: https://mirror.example/qemu-linux-amd64-ubuntu24.04.tar.gz
  prebuilt-sha256: "<archive SHA-256>"
```

Use an artifact built for the host architecture and OS; a build for Ubuntu 22.04
is not assumed to work on Ubuntu 24.04 or vice versa. HTTPS, HTTP, and absolute
`file://` archive URLs are supported. The archive hash is required and checked
before extraction or execution. Invalid downloads fail without falling back to
a source build. Omit both prebuilt settings to select source builds. A configured
preinstalled directory and a prebuilt URL are mutually exclusive.

Activation atomically changes `/usr/local/lib/vm/qemu/current`. Older runtime
directories stay installed. Running VMs keep their original executable; later
starts use the selected default. `vm inspect` records the runtime identity and
machine type. Use `vm ps -a --columns name,qemu,qemu-build,machine-type`
to see the QEMU version and machine type for every VM. A stopped VM retains
its last runtime identity. Existing processes whose launch predates
identity recording display `unknown` until restarted.

Machine creation resolves aliases such as `q35` and `virt` to versioned machine
types. Existing unpinned machines are pinned on their next launch. Runtime
upgrades preserve that hardware version. To explicitly change a stopped VM:

```sh
vm machine-type node pc-q35-11.1
```

New checkpoints record the running QEMU version and runtime build ID. Restore
selects that installed build, even when another build is active. Missing builds
produce an error naming the required version and ID. Legacy bundles without an
ID require a unique installed build matching their version.

Older device-less bundles may have recorded the managed version even though the
VM used distro QEMU. An explicit compatibility override is available:

```sh
vm stack restore /path/to/bundle --allow-legacy-qemu-version
```

It uses the active runtime and accepts the version mismatch only for device-less
bundles without a build ID. This does not guarantee QEMU migration compatibility;
restore still fails if QEMU cannot load the saved execution state. The override
is off by default and never bypasses build-ID checks in new bundles.

## Native device build tools

Hosts that compile native devices, with `vm device package build` or a stack `build`
declaration, need Go and a C compiler. Hosts that only run published device
packages need neither. Opt in when reviewing or applying host setup:

```sh
vm host setup --device-builds
sudo vm host setup --apply --device-builds
```

Applying it installs `build-essential` for the C compiler and a managed Go
toolchain. Setup downloads the pinned Go 1.26.10 release,
verifies its pinned size and SHA-256, unpacks only its regular
files and directories, confirms the toolchain reports that version, and
atomically activates it through `/usr/local/lib/vm/go/current`. Reapplying
reuses a verified installation; a failed installation leaves the active one
unchanged. `--skip-deps` skips `build-essential` but still installs Go. Combine
the flag with `--native-devices` to set up both at once.

Device builds use the managed toolchain with `GOTOOLCHAIN=local`, so they never
download another toolchain. Without it they use `go` from the daemon's PATH,
which must satisfy the embedded device SDK; a `go` older than the SDK's Go
version is rejected before the build starts, naming the executable and both
versions. `vm doctor` reports optional `cc`
and `go` checks, including the Go version device builds expect and the version
the selected `go` reports.

## Owned host artifacts

Depending on mode, setup owns these administrator-visible paths:

```text
/usr/local/bin/vm
/usr/local/lib/vm/qemu/
/usr/local/lib/vm/go/
/etc/apparmor.d/usr.local.bin.vm
/etc/apparmor.d/vm-dev
/etc/udev/rules.d/99-vm-device-acl-<uid>.rules
/etc/modules-load.d/vmctl.conf
/etc/apt/keyrings/hashicorp.asc
/etc/apt/sources.list.d/hashicorp.sources
```

Reapplying setup reconciles those exact paths and operations. The AppArmor
profile path is absent on AppArmor 3 hosts. There is no host teardown command;
removing or customizing administrator-owned policy remains a manual operation.

The repository's `just install-host` recipe is the one-command production
installation entrypoint. It builds `vm`, then delegates dependency installation
and production policy setup to the executable-owned `vm host` commands. Those
commands remain the direct interface for inspecting and applying production or
development host setup.

Per-user runtime service registration is deliberately separate. After host or
development setup, run `vm setup` without `sudo` to install and start
`vm-daemon.service`; see [runtime-daemon.md](runtime-daemon.md).
Use `vm setup --uninstall` to unregister only that user service. It does not
undo administrator-owned host setup or remove VM state and storage.

## Verification boundary

CLI dispatch, privilege refusal, package-manager selection, dependency ordering,
filesystem isolation, production/development modes, AppArmor, udev, module, and
ACL effects are covered with deterministic tests and dry tool clients. Clean-host
installation and reboot persistence across every supported distribution are not
recorded as live acceptance in this repository.

### Mirrored native QEMU downloads

Configure the nearest `.vm.cfg` before running host setup:

```yaml
native-qemu:
  source-url: https://mirror.example/qemu-11.1.0.tar.xz
  source-sha256: "6ee1d1a61f68212476b27108c26da5f449dc09b626d42f8279ba0dc2e08fa858"
  qmp-wheel-url: https://mirror.example/qemu_qmp-0.0.6-py3-none-any.whl
  qmp-wheel-sha256: "5d7c5af0e9de427696e3bf72e333965c3a697929f77f6b7ddc30c989fc7b539b"
```

Then run `sudo vm host setup --apply --native-devices` from that project.
Omitted or empty values use the upstream URLs. Both artifacts must match their configured SHA-256 hashes. Omitted or empty
hashes use the pinned release hashes shown above. Custom hashes select a distinct
installation cache entry; URL-only changes preserve cache reuse. The build
recipe still requires QEMU 11.1.0 and the expected wheel filename.

For pre-staged artifacts, both settings accept `file:///absolute/path` URLs
readable by the build process. Other prerequisites must already be available
for an offline build.

For container builds, pass the configuration file as the fourth argument:
`scripts/build-native-qemu-container.sh ubuntu-24.04 OUTPUT both /path/to/.vm.cfg`.
The helper copies it into the container and runs host dependency installation
from that directory. Use mirror URLs reachable from the container; host-local
`file://` paths are not automatically mounted.
