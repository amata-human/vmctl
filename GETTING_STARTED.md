<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Getting started with vmctl

This guide builds reusable images, creates a small private lab, opens a shell
in an Ubuntu VM, and exercises its lifecycle. It then shows how the same
lab-network model extends across architecture-native hosts. The initial
single-host lab has this shape:

```text
host network
    |
    | host-provided egress
    |
NAT VM (routing, DNS forwarding; 10.78.0.1)
    |
    | lab (private flat L2 network)
    |
    +-- DHCP VM (leases; 10.78.0.3)
    |
    +-- Ubuntu VM (address from DHCP)
```

The `lab` network carries Ethernet frames only. vmctl does not implicitly add
DHCP, routing, DNS, or NAT to a managed network; the NAT and DHCP VMs provide
those services like appliances on a physical lab network.

## 1. Prepare the host

The runtime requires Linux with QEMU, managed passt, and vhost-vsock. KVM is optional but
strongly preferred: native-ISA guests use it when the current user can open
`/dev/kvm`, then fall back to slower QEMU software emulation when it is
unavailable. The automatic installation path used below supports Debian and
Ubuntu on amd64 and arm64; other hosts must provide the equivalent dependencies and
device policy described in [`docs/host-setup.md`](docs/host-setup.md). Building
`vm` requires `just`; the Go installer also requires `curl` and `tar`. Install
the repository's default Go toolchain under `~/.local/go`, then add it to the
current shell's `PATH`:

```sh
just install-golang
export PATH="$HOME/.local/go/bin:$PATH"
go version
```

The final command should report Go 1.26.10 for Linux on amd64. The installer
replaces an existing `~/.local/go` installation but does not modify shell
startup files; add the printed `export` line to the appropriate startup file
to retain it in future shells.

From the repository root, install the host dependencies and build `vm`:

```sh
just install-host
```

Complete the per-user runtime setup, then check the host:

```sh
vm setup
vm doctor
```

The executable also provides read-only `vm host setup` inspection plus explicit
root-applied setup. Its supported platform,
security, ownership, and verification boundaries are documented in
[`docs/host-setup.md`](docs/host-setup.md).

`vm setup` is the separate, non-root setup step for the per-user runtime
daemon. It registers the current executable as `vm-daemon.service` and starts
it through the user service manager. See
[`docs/runtime-daemon.md`](docs/runtime-daemon.md).

`doctor` should report all required checks as `ok`. The commands below use the
installed `vm` executable and its default per-user state directory.

## 2. Read the first stack

The runnable first stack is
[`examples/getting-started/stack.yaml`](examples/getting-started/stack.yaml):

```yaml
version: "0.2"
name: getting-started

networks:
  lab: {}

vms:
  nat:
    image:
      tag: library/nat-amd64:latest
      build:
        path: ../../library/network/nat/build
    env:
      NAT_CIDR: {value: 10.78.0.0/24}
    nics:
      - network: lab
        ip: 10.78.0.1/24
        mac: "02:00:00:78:00:01"
    allow_egress: true
    wait_ready: true
    ready_timeout: 10m

  dhcp:
    image:
      tag: library/dhcp-amd64:latest
      build:
        path: ../../library/network/dhcp/build
    env:
      DHCP_CIDR: {value: 10.78.0.0/24}
    nics:
      - network: lab
        ip: 10.78.0.3/24
        mac: "02:00:00:78:00:03"
    wait_ready: true
    ready_timeout: 10m
    depends_on: [nat]

  ubuntu:
    image: library/ubuntu-26.04-amd64:latest
    nics:
      - network: lab
    probes:
      readiness:
        provider: ssh
        timeout: 30s
        user: vm
        command:
          - sh
          - -c
          - "cloud-init status --wait >/dev/null && ip -4 -o address show scope global | grep -Fq ' inet 10.78.0.'"
    wait_ready: true
    ready_timeout: 10m
    depends_on: [dhcp]
```

This format-0.2 stack consumes three reusable images from [`library/`](library).
The NAT and DHCP entries contain explicit build requests whose paths are
relative to `stack.yaml`; the Ubuntu VM consumes the already-built root image
directly. `allow_egress` gives only the NAT VM a second, host-provided egress NIC.
Runtime `env` values configure the reusable service images for this lab's CIDR
without baking that topology into their artifacts. `depends_on` starts the NAT
VM, then DHCP, then Ubuntu, and the client's readiness command confirms that
DHCP assigned an address on the lab subnet.

Validate the file without creating anything:

```sh
vm stack validate -f examples/getting-started/stack.yaml
```

To see normalized defaults, run:

```sh
vm stack config -f examples/getting-started/stack.yaml
```

## 3. Build the library root and start the stack

The DHCP and NAT recipes are child layers of the reusable Ubuntu root. Build
that root explicitly first:

```sh
vm image build \
  -t library/ubuntu-26.04-amd64:latest \
  library/roots/ubuntu-26.04-amd64/build
```

Recipes declare their parent, but vmctl never recursively builds or pulls a
missing parent. This keeps image acquisition deliberate. Inspect the root's
single-layer identity with:

```sh
vm image layers library/ubuntu-26.04-amd64:latest
```

Now authorize the build requests in the stack and bring up the lab:

```sh
vm stack up --build -f examples/getting-started/stack.yaml
```

On the first run, the root downloads the pinned Ubuntu cloud image, and
`stack up --build` builds the DHCP and NAT child layers before creating the
network and VMs. It can take several minutes. Once those images exist, plain
`vm stack up -f examples/getting-started/stack.yaml` reuses the local images
without requiring a registry.

Inspect the result:

```sh
vm stack ps -f examples/getting-started/stack.yaml
vm network inspect lab
vm ps
```

Open an interactive shell:

```sh
vm shell ubuntu
```

Or run individual checks without opening an interactive shell:

```sh
vm shell ubuntu -- ip -4 -o address show
vm shell ubuntu -- ip route
vm shell ubuntu -- ping -c 3 10.78.0.1
vm shell ubuntu -- getent ahostsv4 cloud-images.ubuntu.com
```

Copy a local file or directory into a running VM with the same basic operand
shape as `docker cp`, and reverse the operands to copy back out:

```sh
vm cp ./payload ubuntu:/tmp/payload
vm cp ubuntu:/etc/os-release ./ubuntu-os-release
```

Exactly one operand is written as `<machine>:<path>`. These transfers use the
managed file-transfer connection and do not require an egress NIC in the VM.

The Ubuntu VM should have an address between `10.78.0.10` and `10.78.0.253`, a
default route through `10.78.0.1`, and DNS through the DHCP service at
`10.78.0.3`, which forwards upstream queries through the NAT VM.

## 4. Open a VM-hosted web page from the host

This example maps a TCP port on host loopback to a port in a running VM.
The `nat` VM already has the required `allow_egress: true` setting, so it can
host a small page for this example. Create the page and start a temporary
Python web server inside that VM:

```sh
vm shell nat -- sh -c \
  'mkdir -p /tmp/getting-started-web && printf "%s\n" "Hello from the VM" > /tmp/getting-started-web/index.html'
vm shell nat -- sudo systemd-run \
  --unit=getting-started-web \
  --property=WorkingDirectory=/tmp/getting-started-web \
  -- python3 -m http.server 8080
vm shell nat -- curl --fail --silent --show-error \
  --retry 10 --retry-delay 1 --retry-all-errors \
  --output /dev/null http://127.0.0.1:8080/
```

The last command waits for the transient service to accept connections. Publish
guest port `8080` as port `8080` on the host, then verify the page:

```sh
vm publish 8080:nat:8080
vm publish list nat
curl http://127.0.0.1:8080/
```

You can also open <http://127.0.0.1:8080/> in a browser on the host. The
listener is bound to host loopback, so it is not exposed to other computers.
The service in the guest must listen on a wildcard address or the VM's egress
interface; Python's server does so by default.

Publishing uses the target VM's egress connection, independently of the private
`lab` network. A target VM must therefore have `allow_egress: true`, and only
TCP ports are supported. The publication is retained when the VM stops and is
restored when it starts again. Remove it explicitly when it is no longer
needed:

```sh
vm unpublish 8080/tcp
```

For a declarative stack configuration and an nginx example, see
[`docs/port-publishing.md`](docs/port-publishing.md) and
[`examples/port-publish`](examples/port-publish).

## 5. Start and stop a machine

Stack machines also support the ordinary per-machine lifecycle commands. Stop
only the Ubuntu VM, inspect its state, and start it again:

```sh
vm stop ubuntu
vm ps -a
vm start ubuntu
vm stack up -f examples/getting-started/stack.yaml
vm shell ubuntu -- uptime
```

`vm stop` preserves the machine definition and writable disk. `vm start`
restarts that same machine; it does not create a replacement. The idempotent
`stack up` waits for the stack's configured readiness checks before the shell
command runs. The reusable NAT and DHCP images reapply their runtime
environment on every boot, so their lab addresses, routes, and services are
restored before they report ready.

To stop or restart every machine in the stack instead:

```sh
vm stack stop -f examples/getting-started/stack.yaml
vm stack up -f examples/getting-started/stack.yaml
```

## 6. Create a network

The `networks` entry in `stack.yaml` is the declarative way to create `lab`.
`stack up` owns that network and `stack down` removes it. Do not create `lab`
imperatively first: a stack will not adopt an existing unmanaged network.

You can also create an independent network directly:

```sh
vm network create sandbox
vm network inspect sandbox
vm network list
```

Creating a network saves its identity and MTU. Its bridge is realized in that
network's private namespace when a machine, pair, or export uses it. Different
managed networks never share a bridge namespace. An empty imperative network
can be removed with:

```sh
vm network destroy sandbox
```

## 7. Join another VM to the same network

Every VM whose `nics` list names `lab` joins the same Ethernet segment. To add
a second Ubuntu node, add this sibling under `vms` in the getting-started
stack:

```yaml
  ubuntu-2:
    image: library/ubuntu-26.04-amd64:latest
    nics:
      - network: lab
    probes:
      readiness:
        provider: ssh
        timeout: 30s
        user: vm
        command:
          - sh
          - -c
          - "cloud-init status --wait >/dev/null && ip -4 -o address show scope global | grep -Fq ' inet 10.78.0.'"
    wait_ready: true
    ready_timeout: 10m
    depends_on: [dhcp]
```

Run `stack validate`, then repeat `stack up`. The new VM joins the existing
`lab` network and receives another lease from the same DHCP service. No host
bridge, guest-subnet route, or second NAT configuration is needed.

## 8. Extend the lab across architecture-native hosts

vmctl can extend one ordinary managed network across exactly two Linux hosts
using WireGuard and VXLAN. This lets an aarch64 workload stay on an arm64 host
and an x86_64 workload stay on an amd64 host for native acceleration while both
remain on one guest-visible Ethernet segment.

Pairing is a network operation, not a stack relationship: each host selects
its local network by name. The networks may be stack-owned or created with
`vm network create`, and their MTUs must match. At least one host must advertise
a numeric UDP endpoint reachable from the other. vmctl does not select the host,
move a VM, or synchronize the two stacks; the operator places each workload and
pairs only the network that should be shared.

The `lab` network on host A is eligible as soon as `stack up` has created it.
On host B, create the matching empty network with `vm network create lab`.
Do not start a second copy of the getting-started NAT or DHCP service on the
paired network; duplicate infrastructure services and addresses would
conflict. For an isolated exercise, the smallest checked-in manifest is
[`examples/stack-pairing/vm.yaml`](examples/stack-pairing/vm.yaml); run it on
both hosts to create a local network named `fabric`.

The commands below use `lab`. Run `vm network list` on both hosts first and
substitute another local network name if needed. On host A, create an offer and
replace `HOST_A_IP` with a reachable address:

```sh
vm network pair offer --advertise HOST_A_IP:51820 lab
```

The segment identity and VXLAN VNI are derived automatically; neither belongs
in stack YAML. Copy the printed `vmp2o:` token to host B. Verify the displayed
fingerprint out of band, then accept it:

```sh
vm network pair accept \
  --persistent-keepalive 25s \
  lab \
  'vmp2o:...'
```

Copy host B's `vmp2r:` response to host A and complete the exchange:

```sh
vm network pair complete lab 'vmp2r:...'
```

Accept and complete save the pair even when the current process cannot apply
the privileged host-network changes. Follow the emitted hint on each host to
reconcile the pair. The CLI continues to use the invoking user's default state
directory when run through `sudo`:

```sh
sudo vm network pair reconcile PAIR_ID
```

`vm network pair list` reports exchange state, observed runtime, and the last
WireGuard handshake separately. `configured` means only that the authenticated
offer/response exchange is complete. `runtime=ready` means the owned WireGuard,
VXLAN, and bridge attachments were observed; neither label claims that guest
traffic works. Inspect the details with `vm network pair inspect PAIR_ID`.

For an end-to-end connectivity check, place a DHCP server VM on host A and a
client VM on host B, attach both to their local paired networks, and run this
command on host B:

```sh
vm shell l2-dhcp-client -- ping -c 3 10.88.0.1
```

Successful replies prove that the client VM on host B can reach the DHCP server
VM on host A through VXLAN over the WireGuard pair. The guests need no tunnel
configuration and do not see the host boundary in their L2 network. Read the
[lab model](docs/lab-model.md) for the product boundary and
[`docs/cross-node-networks.md`](docs/cross-node-networks.md) for the complete
endpoint, pairing, privilege, MTU, verification, and cleanup workflow.

## 9. Clean up

Remove the getting-started stack's machines and owned `lab` network while
keeping the built image versions for later use:

```sh
vm stack down -f examples/getting-started/stack.yaml
```

If a disposable VM will not stop gracefully, add `--force` to `stack down`.
Image versions remain visible through `vm image list` and can be managed
separately.
