#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

set -euo pipefail

readonly JUST_VERSION="1.39.0"
readonly INSTALL_DIR="${INSTALL_DIR:-${HOME:?HOME is not set}/.local/bin}"
temporary_directory=""

cleanup() {
    local exit_code=$?

    trap - EXIT
    if [[ -n "$temporary_directory" ]] && ! rm -rf "$temporary_directory"; then
        echo "Failed to remove temporary directory: $temporary_directory" >&2
        exit 1
    fi
    exit "$exit_code"
}

require_command() {
    local command_name="$1"

    if ! command -v "$command_name" >/dev/null 2>&1; then
        echo "$command_name is required to install just." >&2
        return 1
    fi
}

main() {
    local architecture
    local archive
    local archive_sha256
    local download_url
    local os
    local target

    require_command curl
    require_command install
    require_command tar

    os="$(uname -s)"
    architecture="$(uname -m)"

    case "$os/$architecture" in
        Linux/x86_64)
            target="x86_64-unknown-linux-musl"
            archive_sha256="1c53fa85a8c021ce7b19814e1a5e1dc0aa10c04bddca75196f7ab6db6130d2cd"
            ;;
        Linux/aarch64 | Linux/arm64)
            target="aarch64-unknown-linux-musl"
            archive_sha256="f1b9acdb4374983539c765d60374350932527df807b25975e05abb152c9021e7"
            ;;
        Darwin/x86_64)
            target="x86_64-apple-darwin"
            archive_sha256="6c786ac5646e643cc21e4d7d2f5da12b690a54c32d35307224db34879344ad4c"
            ;;
        Darwin/arm64 | Darwin/aarch64)
            target="aarch64-apple-darwin"
            archive_sha256="ab1e1fc95bc3cd11ee9ecc2c764abbd60f6d4f99dad05be78276e5487e959051"
            ;;
        *)
            echo "just ${JUST_VERSION} is not available for $os/$architecture." >&2
            return 1
            ;;
    esac

    archive="just-${JUST_VERSION}-${target}.tar.gz"
    download_url="https://github.com/casey/just/releases/download/${JUST_VERSION}/${archive}"
    temporary_directory="$(mktemp -d)"
    trap cleanup EXIT

    echo "Downloading just ${JUST_VERSION} for ${target}..."
    curl --fail --location --show-error --silent --retry 5 --retry-all-errors \
        --output "${temporary_directory}/${archive}" "$download_url"

    if command -v sha256sum >/dev/null 2>&1; then
        printf '%s  %s\n' "$archive_sha256" "$archive" | \
            (cd "$temporary_directory" && sha256sum --check --strict -)
    elif command -v shasum >/dev/null 2>&1; then
        printf '%s  %s\n' "$archive_sha256" "$archive" | \
            (cd "$temporary_directory" && shasum --algorithm 256 --check -)
    else
        echo "sha256sum or shasum is required to verify just." >&2
        return 1
    fi

    tar -xzf "${temporary_directory}/${archive}" -C "$temporary_directory" just
    install -d "$INSTALL_DIR"
    install -m 0755 "${temporary_directory}/just" "${INSTALL_DIR}/just"

    if [[ -n "${GITHUB_PATH:-}" ]]; then
        printf '%s\n' "$INSTALL_DIR" >>"$GITHUB_PATH"
    fi

    "${INSTALL_DIR}/just" --version
    echo "Installed just in ${INSTALL_DIR}."
}

main "$@"
