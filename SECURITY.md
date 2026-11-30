<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Security policy

## Supported versions

During 0.x development, security fixes land on `main`. Users may need to update
to the latest revision to receive fixes. Support for future release lines will
be documented in their release notes.

## Reporting a vulnerability

Report suspected vulnerabilities through
[NVIDIA Product Security](https://www.nvidia.com/en-us/security/report-vulnerability/).
Do not open a public issue or pull request with vulnerability details.

Include the affected version and revision from `vm version --format json`, host
distribution and architecture, impact, prerequisites, and the smallest safe
reproduction.

Do not attach registry credentials, SSH private keys, VM disks, state databases,
or other sensitive data unless a protected transfer has been arranged through
the private reporting channel.

The maintainers will coordinate validation, remediation, release notes, and
disclosure through NVIDIA Product Security. This policy does not promise a fixed
response or remediation deadline.
