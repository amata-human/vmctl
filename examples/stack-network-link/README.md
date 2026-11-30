<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Stack-owned network link

This focused format 0.3 example connects one owned managed network to an
existing Ethernet interface named `admin-uplink`. The interface must already
exist in the current network namespace, be up and unnumbered, and use MTU 1500.
The `admin` network enables `options.forward-lldp` so LLDP advertisements can
cross both managed bridges. The `private` network keeps the default of disabled
LLDP forwarding. Changing the option requires `stack down` before recreation.

```sh
vm stack validate -f examples/stack-network-link/vm.yaml
vm stack up -f examples/stack-network-link/vm.yaml
vm network link inspect admin
vm stack down -f examples/stack-network-link/vm.yaml
```

`stack up` owns the link; do not use `vm network link remove` for it. Stack
teardown removes the VM-owned bridge and export but preserves `admin-uplink`.
