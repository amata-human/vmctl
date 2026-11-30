<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Guest environment configuration

Stack-managed machines may carry literal runtime configuration independently
of their image:

```yaml
vms:
  dhcp-server:
    image: example/dhcp
    env:
      DHCP_CIDR: {value: 10.0.0.0/8}
      LEASE_TIME: {value: 12h}
```

Entries may also use explicit sources:

```yaml
env:
  DHCP_CIDR:
    value: 10.0.0.0/8
  DEPLOY_TOKEN:
    valueFrom:
      env: NICO_E2E_DEPLOY_TOKEN
```

Every entry must use an explicit `value` or `valueFrom` mapping.
Process-environment references are read only by `stack up`, after
configuration validation and before any build or state mutation. `stack
validate` and `stack config` preserve the reference without requiring or
reading the named variable.

`vm stack up` persists this map with the machine and creates a 2 MiB read-only
VFAT NoCloud seed labeled `CIDATA`. On the machine's first cloud-init boot, the
seed writes the values to `/etc/vm/environment`, owned by root with mode `0600`.
Assignments are sorted by name and encoded for a POSIX shell:

```sh
DHCP_CIDR='10.0.0.0/8'
LEASE_TIME='12h'
```

After writing the file, cloud-init invokes
`/usr/local/libexec/vm-first-boot` when that executable exists. Images opt into
the contract by installing this hook and sourcing the environment file:

```sh
#!/bin/sh
set -eu
. /etc/vm/environment
```

The hook should validate application-specific values, render complete
configuration files deterministically, and fail nonzero on invalid input. An
image that registers a cloud-init readiness probe may print its configured
success or failure marker from the hook so dependent stack machines do not
start before configuration succeeds. The [reusable network
images](reusable-library.md#network-images) provide reference implementations
and a shared dispatcher.

`VM_SSH_AUTHORIZED_KEY` is reserved for the platform-managed SSH public key.
Stack creation ignores a user-supplied value or host-environment reference for
that name and injects the managed key instead. The injected entry counts toward
the machine environment limits below.

Environment names match `[A-Za-z_][A-Za-z0-9_]*`. Literal `value` fields and
`valueFrom.env` names must be strings; booleans and numbers are rejected rather
than coerced. Newlines are supported and preserved in guest values, including
values resolved through `valueFrom.env`. NUL and carriage-return characters
are rejected. A machine may have at most 256
variables and 64 KiB of encoded environment data, including variable names,
shell quoting, escaping, and line terminators. Literal values are checked during
offline stack validation; host-environment references are checked after their
values are resolved. Values exactly at the limit are accepted.

A literal multiline value uses the existing `vms.<name>.env.<variable>.value`
field. Use `|-` to omit the final newline or `|` to retain it:

```yaml
vms:
  node:
    image: demo/node
    env:
      MESSAGE:
        value: |-
          first line
          second line
```

No migration is required for existing single-line values. Host environment
references use the same `valueFrom.env` shape and preserve embedded newlines.

Resolved values are ordinary plaintext configuration. Literal values are
visible in stack YAML; values obtained through `valueFrom.env` are not written
to normalized stack output, but both forms are visible in SQLite state, `vm
inspect`, the machine-owned seed image, and the guest file. This is sufficient
for disposable test-cluster credentials but is not protected secret storage.
First-class secret objects, protected persistence, and `valueFrom.secret` are
not supported. Use this mechanism only for values that may safely exist in all
of the plaintext locations above.

The initial lifecycle is immutable and first-boot-oriented. The environment
file and any configuration rendered from it remain on the guest disk across
restarts. Changing `env` for an existing stack machine fails with instructions
to run `vm stack down` and recreate it; `vm` does not mutate a running guest or
rerun cloud-init. Cloning a stopped configured machine generates a distinct
seed with the clone's instance ID and the same values.
