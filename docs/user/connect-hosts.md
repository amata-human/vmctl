<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Connect hosts

Pair a managed network on one host with a network on another to extend your
lab across machines. Guests on the paired networks share Ethernet connectivity.
The networks can have different names, but must use the same MTU.

## Pair the networks

On host A, create an offer for its existing network. Replace `HOST_A_IP` with
an address reachable from host B and choose an available port:

```sh
vm network pair offer --advertise HOST_A_IP:51820 fabric
```

Move the offer token to host B and verify the displayed fingerprint with the
operator of host A. Accept it for host B's existing network:

```sh
vm network pair accept --persistent-keepalive 25s remote-fabric 'vmp2o:...'
```

Move the response back to host A and complete the exchange:

```sh
vm network pair complete fabric 'vmp2r:...'
```

## Use the shared segment

Attach VMs to their local network as usual. Addressing, DNS, and routing remain
services you choose for the lab. Pairing connects the networks; each host still
owns its machines and images.

See the [network pairing contract](../cross-node-networks.md) for command options,
inspection, and removal.
