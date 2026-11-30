#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

# make-media.sh OUTDIR: build the two FAT media the companion-media test inserts.
#   os.img      UEFI Shell as \EFI\BOOT\BOOTX64.EFI with a startup.nsh that
#               reports whether firmware connected the companion medium.
#   config.img  the companion medium, holding only \dsx-companion.txt.
set -euo pipefail

readonly OUT=${1:?usage: make-media.sh OUTDIR}
readonly SHELL_EFI=/usr/share/efi-shell-x64/shellx64.efi
[[ -f "$SHELL_EFI" ]] || { printf 'UEFI Shell is missing: %s\n' "$SHELL_EFI" >&2; exit 1; }
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# The script only lists what firmware already connected. It must not run
# `connect -r` or `map -r`: those connect every device and would hide the
# boot-order behavior under test.
cat >"$work/startup.nsh" <<'NSH'
@echo -off
echo COMPANION-SHELL-STARTED
map
set found 0
for %i in fs0 fs1 fs2 fs3 fs4 fs5 fs6 fs7 fs8 fs9
  if exist %i:\dsx-companion.txt then
    set found 1
  endif
endfor
if %found% == 1 then
  echo COMPANION-CD-VISIBLE
else
  echo COMPANION-CD-MISSING
endif
reset -s
NSH

install -d -m 0755 "$OUT"
rm -f "$OUT/os.img" "$OUT/config.img"
mkfs.fat -C -n OSCD "$OUT/os.img" 65536 >/dev/null
mmd -i "$OUT/os.img" ::/EFI ::/EFI/BOOT
mcopy -i "$OUT/os.img" "$SHELL_EFI" ::/EFI/BOOT/BOOTX64.EFI
mcopy -i "$OUT/os.img" "$work/startup.nsh" ::/startup.nsh
mkfs.fat -C -n CFGCD "$OUT/config.img" 16384 >/dev/null
printf 'dsx companion marker\n' >"$work/dsx-companion.txt"
mcopy -i "$OUT/config.img" "$work/dsx-companion.txt" ::/dsx-companion.txt
chmod 0644 "$OUT/os.img" "$OUT/config.img"
