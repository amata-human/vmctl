<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# PCI VPD checkpoint restore

Run `bash test.sh` with `vm` selecting the checkout under test and
`VM_CHECKPOINT_TEST_OUTPUT` set to a new private evidence directory. Requires
managed native devices, KVM, and `library/ubuntu-26.04-amd64:latest`.

The fixture completes a VPD read before capture, leaving nonzero data and the
completion flag in PCI configuration space. Restore must retain those bytes
without issuing another VPD request. It also verifies read-only enforcement,
BAR state, guest boot identity, and a RAM marker. The script removes its stack
on success or failure; the evidence directory remains for inspection.
