#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
fixture=$(mktemp -d)
trap 'rm -rf -- "$fixture"' EXIT
mkdir -p "$fixture/scripts" "$fixture/packaging/apparmor" "$fixture/library/network/tor"
cp "$script_dir/check-license-headers.sh" "$fixture/scripts/"
copyright='SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.'
license='SPDX-License-Identifier: MIT'
printf '%s\n' "${copyright#SPDX-FileCopyrightText: }" > "$fixture/LICENSE"
printf '%s\n' 'This project is currently not accepting contributions.' > "$fixture/CONTRIBUTING.md"
printf '# %s\n# %s\n' "$copyright" "$license" > "$fixture/packaging/apparmor/usr.local.bin.vm"
config="$fixture/library/network/tor/frr.conf"

for prefix in '!' '#'; do
  printf '%s %s\n%s %s\n' "$prefix" "$copyright" "$prefix" "$license" > "$config"
  bash "$fixture/scripts/check-license-headers.sh"
done

assert_rejected() {
  if bash "$fixture/scripts/check-license-headers.sh" > "$fixture/output" 2>&1; then
    printf 'License check accepted %s\n' "$1" >&2
    exit 1
  fi
  if ! grep -Fq "Missing or misplaced MIT header: $2" "$fixture/output"; then
    cat "$fixture/output" >&2
    exit 1
  fi
}

printf '! %s\n' "$copyright" > "$config"
assert_rejected 'an FRR header without a license' library/network/tor/frr.conf
printf '! %s\n! SPDX-License-Identifier: BSD-3-Clause\n' "$copyright" > "$config"
assert_rejected 'an FRR header with the wrong license' library/network/tor/frr.conf
printf '! %s\n! %s\n' "$copyright" "$license" > "$config"
mv "$config" "$fixture/library/network/tor/networkd.conf"
assert_rejected 'FRR comments in a non-FRR configuration' library/network/tor/networkd.conf
rm "$fixture/library/network/tor/networkd.conf"
json="$fixture/library/network/tor/loopback.conf"
printf '{"type":"loopback"}\n' > "$json"
assert_rejected 'JSON without a license sidecar' library/network/tor/loopback.conf
printf '%s\n%s\n' "$copyright" "$license" > "$json.license"
bash "$fixture/scripts/check-license-headers.sh"
printf '%s\nSPDX-License-Identifier: BSD-3-Clause\n' "$copyright" > "$json.license"
assert_rejected 'a sidecar with the wrong license' library/network/tor/loopback.conf.license
printf '%s\n' "$license" > "$json.license"
assert_rejected 'a sidecar without copyright' library/network/tor/loopback.conf.license
# Source added by the documentation site must participate in header checks.
printf '%s\n%s\n' "$copyright" "$license" > "$json.license"
for name in docs.toml template.html; do
  file="$fixture/$name"
  printf 'unlicensed fixture\n' > "$file"
  assert_rejected 'documentation source without a header' "$name"
  if [[ "$name" == *.html ]]; then
    printf '<!--\n%s\n%s\n-->\n' "$copyright" "$license" > "$file"
  else
    printf '# %s\n# %s\n' "$copyright" "$license" > "$file"
  fi
  bash "$fixture/scripts/check-license-headers.sh"
  rm "$file"
done
printf '%s\n' 'License header format regression tests passed.'
