#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
# Run as root inside each test guest. Raw-device access keeps a transient object
# resident across tool invocations, making it a volatile TPM-state witness.
set -euo pipefail
export TPM2TOOLS_TCTI=device:/dev/tpm0
work=/var/lib/vmctl-freeze-tpm
mode=${1:?prepare or verify}
if [[ $mode == prepare ]]; then
  systemctl disable --now apt-daily.timer apt-daily-upgrade.timer
  apt-get -o DPkg::Lock::Timeout=180 update
  DEBIAN_FRONTEND=noninteractive apt-get -o DPkg::Lock::Timeout=180 install -y tpm2-tools
  install -d -m 0700 "$work"
  tpm2_readpublic -c 0x81010001 -o "$work/ek.before"
  tpm2_nvread -C o 0x01c00002 -o "$work/ek-cert.before"
  printf freeze42 > "$work/nv.expected"
  tpm2_nvdefine -C o 0x01500016 -s 8 -a 'ownerread|ownerwrite'
  tpm2_nvwrite -C o 0x01500016 -i "$work/nv.expected"
  digest=$(printf checkpoint-volatile-witness | sha256sum | awk '{print $1}')
  tpm2_pcrextend "16:sha256=$digest"
  tpm2_pcrread sha256:16 -o "$work/pcr.before"
  tpm2_flushcontext -t
  tpm2_createprimary -C o -G ecc -c "$work/transient.ctx"
  tpm2_getcap handles-transient > "$work/transient-handles.before"
  awk '$1 == "-" {print $2; exit}' "$work/transient-handles.before" > "$work/transient-handle"
  test -s "$work/transient-handle"
  tpm2_readpublic -c "$(cat "$work/transient-handle")" -o "$work/transient.before"
elif [[ $mode != verify ]]; then
  echo "expected prepare or verify" >&2
  exit 1
fi
tpm2_readpublic -c 0x81010001 -o "$work/ek.after"
cmp "$work/ek.before" "$work/ek.after"
tpm2_nvread -C o 0x01c00002 -o "$work/ek-cert.after"
cmp "$work/ek-cert.before" "$work/ek-cert.after"
tpm2_nvread -C o 0x01500016 -o "$work/nv.after"
cmp "$work/nv.expected" "$work/nv.after"
tpm2_pcrread sha256:16 -o "$work/pcr.after"
cmp "$work/pcr.before" "$work/pcr.after"
tpm2_getcap handles-transient > "$work/transient-handles.after"
cmp "$work/transient-handles.before" "$work/transient-handles.after"
tpm2_readpublic -c "$(cat "$work/transient-handle")" -o "$work/transient.after"
cmp "$work/transient.before" "$work/transient.after"
echo 'TPM EK, certificate, NV data, PCR and resident transient object preserved'
