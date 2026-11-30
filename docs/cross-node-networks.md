<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Cross-host lab networks

Vmctl can join two ordinary managed Ethernet networks across two Linux lab
hosts. The intended heterogeneous-lab workflow runs aarch64 guests on arm64
hardware and x86_64 guests on amd64 hardware for native acceleration, then
pairs the networks that those guests should share.

The hosts exchange a paste-safe offer and response, establish a WireGuard
underlay, and carry the selected bridge traffic over VXLAN. Guests see one flat
L2 segment, including DHCP, ARP, broadcast, and non-IP traffic. They need no
tunnel configuration, and the host boundary is not represented in their
Ethernet configuration.

```text
arm64 host / aarch64 guests          amd64 host / x86_64 guests
          fabric  <==== WireGuard + VXLAN ====>  fabric
                         one flat guest L2
```

Pairing belongs to networks, not stacks. A participating network may be created
imperatively or owned by any stack; stack YAML contains no pairing metadata.
Each pair joins exactly one local network to exactly one remote network. The
two hosts keep independent state directories and stacks; Vmctl does not choose
placement, distribute images, synchronize state, or migrate machines. See the
[lab model](lab-model.md) for the complete product boundary.

## Prepare the networks

Create or start a network on each host. Local names may differ, but MTUs must
match:

```sh
# host A
vm network create --mtu 1300 fabric

# host B
vm network create --mtu 1300 remote-fabric
```

The checked-in [`examples/stack-pairing`](../examples/stack-pairing) stack
provides the network-only offer/response shape. Guest addressing and traffic
verification remain explicit operator steps.

Pairing automatically derives a shared segment UUID and collision-checked
24-bit VNI from the pair identity. VXLAN uses UDP port `4789`. These transport
details are recorded in pair state and exchanged in the token; operators do not
declare them in stack files.

## Pair two networks

At least one host needs a numeric UDP endpoint reachable from the other. On
host A, create an offer for the local network by name:

```sh
vm network pair offer \
  --advertise HOST_A_IP:51820 \
  fabric
```

The command prints a fingerprint and a `vmp2o:` token. Move the token to host B,
verify the fingerprint out of band, and accept it for host B's local network:

```sh
vm network pair accept \
  --persistent-keepalive 25s \
  remote-fabric \
  'vmp2o:...'
```

Move the `vmp2r:` response back to host A and complete the exchange against the
same local network used to make the offer:

```sh
vm network pair complete fabric 'vmp2r:...'
```

`--quiet` makes a token the only stdout record. Non-interactive acceptance and
completion require `--yes`; interactive commands ask the operator to confirm
the peer fingerprint. Tokens are base64url encoded, not encrypted. They contain
network identity, topology metadata, and public keys, but never private keys.

Version 1 tokens described stack deployments and cannot be used with the
network-oriented workflow. Remove any legacy pair on both hosts and create a
new v2 offer.

The offerer's endpoint has a fixed listen port. A responder without its own
`--advertise` endpoint lets WireGuard choose a local port and initiates toward
the offerer. An advertising responder binds the port in its endpoint. Use
`vm network pair endpoints` to list numeric candidates. Private addresses need
routed LAN reachability or an operator-managed UDP port forward; `vm` does not
provide STUN, relays, or DNS endpoint refresh.

Before saving an offer, `vm` attempts an exact local UDP bind to the advertised
address and port. An existing local bind fails the offer immediately. A
non-local address remains valid because it may be an external address forwarded
to this host. This is a point-in-time preflight; another process can still take
the endpoint before reconciliation.

If the offerer's listen port is already used by another WireGuard interface,
remove the failed pair on both hosts and create a new offer with an unused
port. For a directly reachable endpoint, the advertised port is the listen
port:

```sh
vm network pair offer \
  --listen-port 51821 \
  --advertise HOST_A_IP:51821 \
  fabric
```

## Apply the runtime

Offer, accept, complete, decode, list, and inspect mutate or read only local
state. Accept and complete attempt to apply the runtime, but preserve the
configuration when host-network privilege is unavailable. Follow the emitted
hint on each host:

```sh
sudo vm network pair reconcile PAIR_ID
```

Reconciliation creates an owned WireGuard interface in the initial host
network namespace and moves it into the selected network's isolated namespace.
The encrypted UDP socket continues to use ordinary host routing. An owned
VXLAN interface is attached directly to that network's managed bridge. No
exported veth, host VLAN, guest-subnet route, or second host bridge is required.

When no VM is running, the pair retains that network's canonical namespace
anchor. A later VM attached to the same network reuses it; unrelated networks
remain in different namespaces. Reconciliation is local and idempotent; it
never contacts or mutates the other host's saved state.

The network MTU is the inner Ethernet MTU. The default WireGuard MTU is the
network MTU plus 70 bytes for VXLAN over IPv6. Operators must still ensure the
physical underlay can carry or correctly fragment the resulting encrypted
packets. For predictable full-size traffic, the examples use a 1300-byte inner
MTU.

## Understand status

Pair state deliberately separates configuration from observed runtime:

| Field | Meaning |
| --- | --- |
| `exchange_state: offer-pending` | A local offer exists; no peer response has been accepted. |
| `exchange_state: configured` | The authenticated offer/response exchange is complete. This does not assert reachability. |
| `apply_state` | The last saved apply transaction: `not-applied`, `applying`, or `applied`. It can be stale after reboot. |
| `runtime` | Current observation of the owned namespace, WireGuard interface, bridge, and VXLAN attachment: `absent`, `partial`, `ready`, or `unknown`. |
| `latest_handshake` | WireGuard's last authenticated peer handshake, or absent when none has been observed. |
| byte counters | WireGuard transfer observations; they are not an application-level health check. |

Use:

```sh
vm network pair list
vm network pair inspect PAIR_ID
vm network pair hint PAIR_ID
```

Where a command accepts `PAIR_ID`, it also accepts an unambiguous ID prefix or
the exact local network name. For example, a pair whose local network is
`fabric` can be inspected, reconciled, cancelled, or removed with `fabric`.

`list` shows exchange state, observed runtime, and last handshake in separate
columns. `inspect` returns the durable configuration and a fresh runtime
observation as separate JSON objects. A `ready` runtime means the owned kernel
topology is realized; it does not claim DHCP, addressing, routing, or guest
traffic works. Inspection does not send a probe packet.

An observation can be `unknown` when the current user cannot enter the retained
namespace. Reconciliation remains the explicit privileged repair path.

`network pair hint` is read-only. It turns the saved exchange state and fresh
runtime observation into the next operator action: regenerate and complete a
pending exchange, replace legacy state, reconcile absent or partial local
runtime, retry inspection with privileges, repair the peer when local topology
is ready but no handshake exists, or report that no local topology repair is
indicated. The command prints repair commands but never applies them.

## Verify guest traffic

For end-to-end proof, attach a DHCP server VM on host A and a client VM on host
B to their paired `fabric` networks, then run on host B:

```sh
vm shell l2-dhcp-client -- ip -4 -o address show
vm shell l2-dhcp-client -- ping -c 3 10.88.0.1
```

Successful DHCP and ping prove guest traffic crossed VXLAN over WireGuard. The
host-side status alone intentionally does not make that claim.

## Remove a pair

Cancel an incomplete local offer without touching runtime:

```sh
vm network pair cancel PAIR_ID
```

Configured removal is bilateral and local:

```sh
sudo vm network pair remove PAIR_ID
```

The command removes only interfaces bearing the expected ownership aliases,
then deletes the local key and pair record. It never contacts the peer. A
paired network cannot be destroyed, including through `vm stack down`, until
its local pair has been removed. Configured pair state is retained when the
runtime backend is unavailable so an owned interface is not orphaned.

The accepted product boundary is the explicit two-host, one-network-per-pair
lab workflow documented here. Pairing provides guest-transparent Ethernet
connectivity, not global orchestration. Runtime status remains an observation
rather than an application probe; the guest DHCP and ping workflow is the
end-to-end traffic acceptance check.
