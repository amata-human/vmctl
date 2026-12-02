<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Manage a stack

A stack is a YAML description of related machines, networks, and other
resources. The commands below use the single-machine tutorial; substitute your
own manifest path when managing another lab. Run them from the Vmctl repository
root after [host setup](installation.md).

## Check the configuration

```sh
vm stack validate -f examples/port-publish/vm.yaml
vm stack config -f examples/port-publish/vm.yaml
```

Validation catches invalid fields and references. `config` prints normalized
configuration so you can inspect effective defaults before creating resources.

## Build and start

```sh
vm stack build -f examples/port-publish/vm.yaml
vm stack up -f examples/port-publish/vm.yaml
```

By default, `vm stack up` uses existing local images. To build inline images
and start the stack in one command, pass `--build`:

```sh
vm stack up --build -f examples/port-publish/vm.yaml
```

Builds reuse valid cached results. Managed parent images must already exist;
see [Build and reuse images](build-images.md).

## Inspect the result

```sh
vm stack list
vm stack ps -f examples/port-publish/vm.yaml
vm ps
vm inspect publish-nginx
```

Use `vm stack list` to find registered stacks and their manifest locations.
`vm stack ps` lists the machines in one stack. `vm ps` lists running and frozen
machines across the selected state directory. Use `vm ps -a` to include stopped
machines. Status comes from saved state and can briefly lag a process exit.
Daemon commands queue asynchronous watch refreshes that can trigger recovery;
the list response does not wait for it. See
[Daemon reconciliation interval](../project-config.md#daemon-reconciliation-interval).

## Pause and resume

```sh
vm stack stop -f examples/port-publish/vm.yaml
vm stack up -f examples/port-publish/vm.yaml
```

Stopping keeps machine definitions and writable disks. Starting brings those
machines back and waits for configured readiness checks.

## Remove the stack

```sh
vm stack down -f examples/port-publish/vm.yaml
```

Teardown removes the stack's machines, their writable disks and publications,
and owned networks. Built images and persistent named volumes remain.
`stack down --volumes` additionally deletes stack-owned persistent volume data;
use it only when that data is no longer needed.

For exact reconciliation rules and resource behavior, read the
[stack lifecycle reference](../yaml-stacks.md) and
[stack YAML specification](../stack-file-specification.md).
