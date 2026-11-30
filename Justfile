# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set shell := ["bash", "-euo", "pipefail", "-c"]

go_version := "1.26.10"
actionlint_version := "v1.7.12"
gosec_version := "v2.28.0"
staticcheck_version := "v0.8.0-rc.1"
go_os := "linux"
go_arch := "amd64"
go_archive := "go" + go_version + "." + go_os + "-" + go_arch + ".tar.gz"
# Native devices are separate Go modules compiled against the embedded device SDK.
device_modules := `find devices integration pkg -name go.mod -not -path '*/.work/*' -exec dirname {} \; | sort | tr '\n' ' '`

import 'examples/.Just'
import 'integration/.Just'
import 'library/.Just'

# List the available repository operations.
[group("general")]
default:
    @just --list

# Prune unused image versions from example, integration, and library state.
[group("cleanup")]
prune-all: prune-examples prune-integration prune-library

# Compile every Go package and write local executables to build/bin.
[group("build")]
build: _require-go
    mkdir -p build/bin
    go build -o build/bin/ ./...
    go -C tools/builder build -o ../../build/bin/library-builder .

# Format every Go source file in the repository.
[group("format")]
fmt: _require-go
    find "{{ justfile_directory() }}" \
        \( -path "{{ justfile_directory() }}/.git" \
            -o -path "{{ justfile_directory() }}/.state" \
            -o -path "{{ justfile_directory() }}/build" \
            -o -path "{{ justfile_directory() }}/integration/.work" \) -prune \
        -o -type f -name '*.go' -print0 \
        | xargs -0 gofmt -w

# Build one reusable-library image with vm from PATH and its default configuration.
[group("build")]
library-build image: build
    @"{{ justfile_directory() }}/build/bin/library-builder" \
        --library-dir "{{ justfile_directory() }}/library" build "{{ image }}"

# Build, publish, or build and publish one reusable-library image through the integration workflow.
[group("build")]
library-publish image action="build-push":
    just --justfile "{{ justfile_directory() }}/integration/Justfile" library-build "{{ image }}" "{{ action }}"

# List reusable-library images from the validated build graph.
[group("build")]
library-list: build
    @"{{ justfile_directory() }}/build/bin/library-builder" \
        --library-dir "{{ justfile_directory() }}/library" tree

# Install a versioned Go toolchain under the current user's ~/.local directory.
[group("install")]
install-golang:
    #!/usr/bin/env bash
    set -euo pipefail

    archive="{{ go_archive }}"
    download_url="https://go.dev/dl/${archive}"
    install_parent="${HOME:?HOME is not set}/.local"
    install_dir="${install_parent}/go"

    command -v curl >/dev/null || { echo "curl is required to install Go." >&2; exit 1; }
    command -v tar >/dev/null || { echo "tar is required to install Go." >&2; exit 1; }

    mkdir -p -- "$install_parent"
    staging_dir="$(mktemp -d "${install_parent}/.go-install.XXXXXX")"
    backup_dir="${staging_dir}/previous-go"
    installed=0
    cleanup() {
        status=$?
        trap - EXIT
        if [[ "$installed" -eq 0 && ( -e "$backup_dir" || -L "$backup_dir" ) && ! -e "$install_dir" && ! -L "$install_dir" ]]; then
            if ! mv -- "$backup_dir" "$install_dir"; then
                echo "Go installation failed and the previous installation could not be restored." >&2
                echo "Previous installation: $backup_dir" >&2
                exit 1
            fi
        fi
        rm -rf -- "$staging_dir"
        exit "$status"
    }
    trap cleanup EXIT

    echo "Downloading Go {{ go_version }} for {{ go_os }}/{{ go_arch }}..."
    curl --fail --location --show-error --silent --retry 3 \
        --output "${staging_dir}/${archive}" "$download_url"
    tar -C "$staging_dir" -xzf "${staging_dir}/${archive}"
    if [[ ! -x "${staging_dir}/go/bin/go" ]]; then
        echo "Downloaded archive does not contain an executable Go toolchain." >&2
        exit 1
    fi

    if [[ -e "$install_dir" || -L "$install_dir" ]]; then
        mv -- "$install_dir" "$backup_dir"
    fi
    mv -- "${staging_dir}/go" "$install_dir"
    installed=1

    echo "Installed Go {{ go_version }} in $install_dir."
    echo "Add Go to PATH by placing this line in your shell startup file:"
    echo
    echo '  export PATH="$HOME/.local/go/bin:$PATH"'

# Install the current vm command into GOBIN for example and CI workflows.
[group("install")]
install-vm: _require-go
    go install ./cmd/vm

# Run the short Go suite in the normal production build.
[group("test")]
test-short: _require-go
    go test ./...
    go -C tools/builder test ./...
    for module in {{ device_modules }}; do go -C "{{ justfile_directory() }}/$module" test ./...; done

# Run every host-safe Go test, including the recovery-instrumented build.
[group("test")]
test: test-short test-recovery

# Run the host-safe Go suite with recovery instrumentation enabled.
[group("test")]
test-recovery: _require-go
    go test -p 2 -timeout 15m -tags recoverytest ./...

# List the available functional acceptance test keys.
[group("test")]
test-acceptance-list:
    @just --justfile "{{ justfile_directory() }}/integration/Justfile" list-tests

# Run one complex acceptance test, or all default tests, on a prepared VM test host.
[group("test")]
test-acceptance key:
    @if [[ "{{ key }}" == all ]]; then \
        just --justfile "{{ justfile_directory() }}/integration/Justfile" acceptance; \
    else \
        VM_INTEGRATION_TESTS="{{ key }}" just --justfile "{{ justfile_directory() }}/integration/Justfile" acceptance; \
    fi

# List the available L1 host compatibility operating-system bases.
[group("test")]
test-compat-list:
    @just --justfile "{{ justfile_directory() }}/integration/Justfile" list-bases

# Run host compatibility in one L1 base, or across the complete OS matrix.
[group("test")]
test-compat base:
    @if [[ "{{ base }}" == all ]]; then \
        just --justfile "{{ justfile_directory() }}/integration/Justfile" compat; \
    else \
        VM_INTEGRATION_BASES="{{ base }}" just --justfile "{{ justfile_directory() }}/integration/Justfile" compat; \
    fi

# Run the host-safe Go suite with the race detector.
[group("test")]
test-race: _require-go
    go test -race -timeout 30m ./...
    for module in {{ device_modules }}; do go -C "{{ justfile_directory() }}/$module" test -race -timeout 30m ./...; done

# List the available reusable-library test keys.
[group("test")]
test-library-list:
    @bash "{{ justfile_directory() }}/library/run-test.sh" --list

# Run one reusable-library stack test against the selected VM test-host image catalog.
[group("test")]
test-library key: build
    bash "{{ justfile_directory() }}/library/run-test.sh" "{{ key }}"

# Run every reusable-library stack test against the selected VM test-host image catalog.
[group("test")]
test-library-all: build
    bash "{{ justfile_directory() }}/library/run-test.sh" --all

# Require hardware acceleration before starting a reusable-library image build.
[group("check")]
require-library-kvm:
    "{{ justfile_directory() }}/scripts/require-library-kvm.sh"

# Run Go's static analysis.
[group("check")]
vet: _require-go
    go vet ./...
    go -C tools/builder vet ./...
    for module in {{ device_modules }}; do go -C "{{ justfile_directory() }}/$module" vet ./...; done

# Run Go's static analysis with recovery instrumentation enabled.
[group("check")]
vet-recovery: _require-go
    go vet -tags recoverytest ./...

# Run every configured Go static-analysis check.
[group("check")]
check-static: gosec vet vet-recovery staticcheck

# Install the pinned third-party static analysis tools under build/tools.
[group("install")]
install-check-tools: _require-go
    just install-actionlint
    mkdir -p "{{ justfile_directory() }}/build/tools"
    GOBIN="{{ justfile_directory() }}/build/tools" GOTOOLCHAIN=go{{ go_version }} \
        go install github.com/securego/gosec/v2/cmd/gosec@{{ gosec_version }}
    touch "{{ justfile_directory() }}/build/tools/.gosec-{{ gosec_version }}"
    GOBIN="{{ justfile_directory() }}/build/tools" GOTOOLCHAIN=go{{ go_version }} \
        go install honnef.co/go/tools/cmd/staticcheck@{{ staticcheck_version }}
    touch "{{ justfile_directory() }}/build/tools/.staticcheck-{{ staticcheck_version }}"

# Install the pinned GitHub Actions workflow linter under build/tools.
[group("install")]
install-actionlint: _require-go
    mkdir -p "{{ justfile_directory() }}/build/tools"
    GOBIN="{{ justfile_directory() }}/build/tools" GOTOOLCHAIN=go{{ go_version }} \
        go install github.com/rhysd/actionlint/cmd/actionlint@{{ actionlint_version }}
    touch "{{ justfile_directory() }}/build/tools/.actionlint-{{ actionlint_version }}"

# Validate every GitHub Actions workflow and expression context.
[group("check")]
actionlint: _require-actionlint
    "{{ justfile_directory() }}/build/tools/actionlint"

# Scan Go code for security problems. Suppressions must be narrow and justified.
[group("check")]
gosec: _require-go _require-gosec
    "{{ justfile_directory() }}/build/tools/gosec" \
        -quiet -nosec-require-rules -nosec-require-justification ./...
    cd tools/builder && "{{ justfile_directory() }}/build/tools/gosec" \
        -quiet -nosec-require-rules -nosec-require-justification ./...
    for module in {{ device_modules }}; do (cd "{{ justfile_directory() }}/$module" && "{{ justfile_directory() }}/build/tools/gosec" -quiet -nosec-require-rules -nosec-require-justification ./...); done

# Run the full configured Staticcheck suite.
[group("check")]
staticcheck: _require-go _require-staticcheck
    "{{ justfile_directory() }}/build/tools/staticcheck" ./...
    cd tools/builder && "{{ justfile_directory() }}/build/tools/staticcheck" ./...
    for module in {{ device_modules }}; do (cd "{{ justfile_directory() }}/$module" && "{{ justfile_directory() }}/build/tools/staticcheck" ./...); done

# Verify that every Go source file has canonical formatting.
[group("check")]
check-fmt: _require-go
    #!/usr/bin/env bash
    set -euo pipefail

    unformatted="$(
        find "{{ justfile_directory() }}" \
            \( -path "{{ justfile_directory() }}/.git" \
                -o -path "{{ justfile_directory() }}/.state" \
                -o -path "{{ justfile_directory() }}/build" \
                -o -path "{{ justfile_directory() }}/integration/.work" \) -prune \
            -o -type f -name '*.go' -print0 \
            | xargs -0 gofmt -l
    )"
    if [[ -z "$unformatted" ]]; then
        echo "Go source formatting is complete."
        exit 0
    fi

    echo "Go source formatting is incomplete" >&2
    while IFS= read -r file; do
        echo "  source file: ${file#"{{ justfile_directory() }}/"}" >&2
    done <<<"$unformatted"
    echo "  hint: run 'just fmt', then retry the check" >&2
    exit 1

# Validate the repository's GitHub Actions workflow contracts.
[group("check")]
check-workflows:
    bash "{{ justfile_directory() }}/integration/scripts/check-l1-image-packages.sh"
    bash "{{ justfile_directory() }}/scripts/check-l1-pr-workflow.sh"
    bash "{{ justfile_directory() }}/scripts/check-ci-vm-install.sh"
    "{{ justfile_directory() }}/scripts/check-library-workflow.sh"
    "{{ justfile_directory() }}/scripts/check-race-workflow.sh"
    bash "{{ justfile_directory() }}/integration/scripts/check-l1-runtime.sh"
    bash "{{ justfile_directory() }}/integration/scripts/check-l1-shell-retry.sh"
    bash "{{ justfile_directory() }}/integration/scripts/check-native-qemu-vm-helper.sh"
    "{{ justfile_directory() }}/scripts/check-example-workflow.sh"
    "{{ justfile_directory() }}/scripts/check-required-ci-workflow.sh"

# Run repository-structure and workflow checks without executing Go tests.
[group("check")]
check-repository: check-license check-workflows check-clean-integration check-library check-examples check-release-packaging

# Verify archive installation instructions through the real packaging scripts.
[group("check")]
check-release-packaging:
    bash "{{ justfile_directory() }}/scripts/check-release-packaging-test.sh"

# Run the pull-request gate locally through the same entry points used by CI.
[group("check")]
check-ci: actionlint check-fmt check-repository test-examples test check-static

# Verify MIT SPDX headers on first-party source and documentation.
[group("check")]
check-license:
    "{{ justfile_directory() }}/scripts/check-license-headers.sh"
    bash "{{ justfile_directory() }}/scripts/check-license-headers-test.sh"

# Validate every reusable-library test definition without starting a VM.
[group("check")]
check-library: build
    python3 "{{ justfile_directory() }}/scripts/stage-go-source-test.py"
    "{{ justfile_directory() }}/scripts/check-library-ci.sh"
    bash "{{ justfile_directory() }}/scripts/check-library-plan.sh"
    bash "{{ justfile_directory() }}/scripts/check-library-plan-test.sh"
    "{{ justfile_directory() }}/scripts/check-library-process-cleanup.sh"
    bash "{{ justfile_directory() }}/scripts/check-library-test-helpers.sh"
    bash "{{ justfile_directory() }}/library/run-test.sh" --check

# Validate the L0 acceptance and L1 compatibility harnesses without booting a VM.
[group("check")]
check-acceptance: check-clean-integration
    just --justfile "{{ justfile_directory() }}/integration/Justfile" check

# Verify destructive integration cleanup against an isolated fixture.
[group("check")]
check-clean-integration:
    bash "{{ justfile_directory() }}/scripts/check-clean-integration.sh"

# Run every host-safe test, then functional acceptance on a prepared VM test host.
[group("test")]
test-full: test
    just test-acceptance all

# Build deterministic Linux release archives from explicit source metadata.
[group("release")]
release-build version revision build_time source_date_epoch:
    VERSION="{{ version }}" REVISION="{{ revision }}" BUILD_TIME="{{ build_time }}" \
        SOURCE_DATE_EPOCH="{{ source_date_epoch }}" DIRTY=false \
        "{{ justfile_directory() }}/scripts/build-release.sh"

# Verify release contents, checksums, executable modes, architectures, and provenance.
[group("release")]
release-check version revision:
    VERSION="{{ version }}" REVISION="{{ revision }}" \
        "{{ justfile_directory() }}/scripts/check-release.sh"

# Publish the prepared release archives through the GitHub CLI.
[group("release")]
release-publish:
    "{{ justfile_directory() }}/scripts/publish-release.sh"

# Prepare a disposable CI runner for checkout-built vm acceptance workflows.
[group("ci")]
ci-prepare-vm-host:
    #!/usr/bin/env bash
    set -euo pipefail

    sudo "$(command -v vm)" host deps \
        --install \
        --build-tools
    sudo "$(command -v vm)" host setup \
        --apply \
        --development \
        --skip-deps \
        --user-id "$(id -u)"
    vm doctor

    if [[ -c /dev/kvm && -r /dev/kvm && -w /dev/kvm ]]; then
        printf 'KVM is usable; VM workloads may use hardware acceleration.\n'
    else
        printf 'KVM is unavailable or inaccessible; VM workloads will use QEMU TCG.\n'
    fi

# Install host dependencies and the root-owned production vm binary through vm.
[group("install")]
install-host: build
    sudo "{{ justfile_directory() }}/build/bin/vm" host deps --install --build-tools
    sudo "{{ justfile_directory() }}/build/bin/vm" host setup --apply --skip-deps --user-id "$(id -u)"
    @echo "Host installation complete. Run 'vm doctor' to verify device access."

# Verify that a compatible Go toolchain is available.
[group("internal")]
_require-go:
    @command -v go >/dev/null || { echo "Go {{ go_version }} or newer is required to build vm." >&2; exit 1; }
    @required="{{ go_version }}"; installed="$(go env GOVERSION | sed 's/^go//')"; test "$(printf '%s\n%s\n' "$required" "$installed" | sort -V | head -n1)" = "$required" || { echo "Go $required or newer is required; found $installed." >&2; exit 1; }

# Verify that the pinned actionlint executable is installed.
[group("internal")]
_require-actionlint:
    @test -x "{{ justfile_directory() }}/build/tools/actionlint" && test -f "{{ justfile_directory() }}/build/tools/.actionlint-{{ actionlint_version }}" || { echo "actionlint {{ actionlint_version }} is required; run 'just install-actionlint'." >&2; exit 1; }

# Verify that the pinned gosec executable is installed.
[group("internal")]
_require-gosec:
    @test -x "{{ justfile_directory() }}/build/tools/gosec" && test -f "{{ justfile_directory() }}/build/tools/.gosec-{{ gosec_version }}" || { echo "gosec {{ gosec_version }} is required; run 'just install-check-tools'." >&2; exit 1; }

# Verify that the pinned Staticcheck executable is installed.
[group("internal")]
_require-staticcheck:
    @test -x "{{ justfile_directory() }}/build/tools/staticcheck" && test -f "{{ justfile_directory() }}/build/tools/.staticcheck-{{ staticcheck_version }}" || { echo "Staticcheck {{ staticcheck_version }} is required; run 'just install-check-tools'." >&2; exit 1; }

# Verify that a usable Docker daemon is available.
[group("internal")]
_require-docker:
    @command -v docker >/dev/null || { echo "Docker is required for the OCI registry compatibility test." >&2; exit 1; }
    @docker info >/dev/null || { echo "A running Docker daemon is required for the OCI registry compatibility test." >&2; exit 1; }

# Install locked Sphinx dependencies into the ignored build directory.
[group("docs")]
sphinx-deps:
    UV_PROJECT_ENVIRONMENT="{{ justfile_directory() }}/build/docs/venv" uv sync --project docs --locked

# Assemble core pages and build validated static HTML without sibling repos.
[group("docs")]
sphinx-build: schema-reference
    UV_PROJECT_ENVIRONMENT="{{ justfile_directory() }}/build/docs/venv" uv run --project docs --locked python docs/tools/assemble.py
    rm -rf build/docs/html
    UV_PROJECT_ENVIRONMENT="{{ justfile_directory() }}/build/docs/venv" uv run --project docs --locked sphinx-build -W --keep-going -b html build/docs/source build/docs/html
    UV_PROJECT_ENVIRONMENT="{{ justfile_directory() }}/build/docs/venv" uv run --project docs --locked python docs/tools/check_html.py

# Build and serve core docs on loopback (default port 8000).
[group("docs")]
sphinx-serve port="8000": sphinx-build
    UV_PROJECT_ENVIRONMENT="{{ justfile_directory() }}/build/docs/venv" uv run --project docs --locked python -m http.server --bind 127.0.0.1 --directory build/docs/html {{quote(port)}}

# Test core documentation assembly and link rewriting.
[group("docs")]
sphinx-test: schema-check schema-reference
    UV_PROJECT_ENVIRONMENT="{{ justfile_directory() }}/build/docs/venv" uv run --project docs --locked python -m unittest discover -s docs/tests -v

# Generate the standalone stack schema from its domain YAML sources.
[group("schema")]
schema-build:
    UV_PROJECT_ENVIRONMENT="{{ justfile_directory() }}/build/docs/venv" uv run --project docs --locked python schema/build.py

# Build the generated schema and test source assembly and reference resolution.
[group("schema")]
schema-check: schema-build
    UV_PROJECT_ENVIRONMENT="{{ justfile_directory() }}/build/docs/venv" uv run --project docs --locked python -m unittest discover -s schema/tests -v

# Generate the schema bundle and complete documentation section from YAML.
[group("docs")]
schema-reference: schema-build
    UV_PROJECT_ENVIRONMENT="{{ justfile_directory() }}/build/docs/venv" uv run --project docs --locked python docs/tools/schema_site.py
