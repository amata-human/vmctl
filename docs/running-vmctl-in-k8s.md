<!--
SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
SPDX-License-Identifier: MIT
-->

# Running `vm` in Kubernetes without host networking

This document defines a node-local deployment pattern for running one `vm`
runtime pod, with several QEMU guests, beside NICo in a MicroK8s cluster. The
pod keeps its ordinary cluster-network interface and joins the same admin and
fabric Ethernet segments as the NICo DHCP, PXE, and API pods through Multus.

`vmctl` is used here only as the example Kubernetes workload name. The product
command remains `vm`.

The design composes the accepted [`vm` runtime daemon](runtime-daemon.md) and
[managed network link](network-links.md) contracts with operator-owned
Kubernetes and CNI plumbing. The repository ships a focused, runnable
[MicroK8s reference](../examples/k8s-vm-runtime) with a container recipe,
supervisor, format 0.3 stack, and manifests. It is an executable topology
example, not a published production image or Kubernetes controller. The
operator still owns image publication, scheduling, storage, upgrades, and CNI
configuration. Kubernetes-specific fields remain outside stack YAML; format
0.3 only names the existing pod-local interfaces that CNI creates.

## Result

Yes, ten or more guests in one pod can share NICo's L2 network through one
Multus interface. Each guest retains its own MAC address. The pod-local bridge
forwards all of those MACs through one CNI veth, and the node bridge learns them
behind that port exactly as a physical switch learns several machines behind
one uplink.

The complete path is:

```text
vmctl pod network namespace                         node network namespace

 guest TAPs                                             NICo pod veths
     |                                                        |
 vm managed bridge                                           |
     |                                                        |
 exported veth -- VM-owned link bridge -- admin-uplink ==== nico-vm-admin
                                                       Linux bridge

 guest TAPs
     |
 vm managed bridge
     |
 exported veth -- VM-owned link bridge -- fabric-uplink == nico-vm-fabric
                                                       Linux bridge

 pod eth0 ----------------------------------------- primary cluster CNI
```

`====` represents the veth created by the bridge CNI plugin. NICo keeps its
existing Multus attachments to the node bridges. The `vmctl` pod gets two new,
unnumbered transit attachments to those same bridges. No VM TAP or `vm` export
needs to live in the node network namespace; only the CNI-created peer of each
transit veth lives there.

Private networks such as `host-link-1` remain entirely inside the `vmctl` pod.
Only networks that NICo must reach, such as `bmc-admin` and `fabric`, receive a
Multus transit attachment.

## Why this does not require `hostNetwork`

A pod network namespace is not limited to its primary `eth0`. Multus can add a
secondary veth whose node end is a port on an existing Linux bridge and whose
pod end is named explicitly. `vm network link create` then joins that secondary
interface to the managed network through a VM-owned bridge and stable export.

This arrangement keeps the boundaries separate:

- `eth0` remains the pod's cluster-management and default-route interface;
- `admin-uplink` carries only the NICo admin, DHCP, and PXE broadcast domain;
- `fabric-uplink` carries only the NICo fabric broadcast domain;
- each generated VM-owned link bridge is an unnumbered L2 switch; and
- the VM-managed bridges and TAPs remain owned by `vm`.

The stock Multus `host-device` pattern is not suitable for these two pod
uplinks. CNI creates all pod interfaces before the container starts, while the
`vm` export is created later by a process inside the pod. A bridge-CNI transit
veth exists early enough for pod startup and gives the later export a stable
place to attach.

## Node and scheduling contract

The selected node must provide TUN/TAP, vhost-vsock, Multus, and the bridge CNI
plugin. KVM is optional; without it, guests use QEMU software emulation and
start substantially more slowly. `nico-vm-admin` and `nico-vm-fabric` are
operator-owned, unnumbered node bridges. Create and bring them up before any
example helper that validates their presence; neither bridge should own an IP
address, default route, or NAT policy.

Run `vm host setup --apply --skip-deps --user-id 1000` on the node before the
runtime pod starts. That administrator-owned step authorizes rootless network
namespace creation for the executable path embedded in the image and grants
the dedicated VM owner access to the required character devices. Reapply host
setup when the installed executable path changes.

When `/dev/kvm` exists, mount it into the runtime container as an optional
`hostPath` acceleration device. The reference `up.sh` helper applies
`k8s/kvm-patch.yaml` only on such nodes; its base workload remains runnable
with TCG when the device is absent.

Host firewall policy must also permit IP frames that are being bridged rather
than routed. Docker commonly changes the node's `FORWARD` policy to `drop`;
with bridge netfilter enabled, that blocks DHCP replies even though ARP and MAC
learning appear healthy. The focused example installs a labeled `physdev`
accept rule for bridged IPv4 and IPv6 frames and removes it during teardown.
That rule applies to every Linux bridge on the node, so use the reference only
on a dedicated lab node. A production operator should provide an equivalently
transparent policy scoped by its own node firewall implementation.

The Linux bridges named by bridge CNI are node-local. The runtime pod and every
NICo pod that needs the corresponding L2 segment must therefore run on the same
node. For a single-node MicroK8s cluster this follows naturally. In a multi-node
cluster, label one virtualization node and apply matching node affinity to both
the runtime and relevant NICo workloads.

Two namespaced NetworkAttachmentDefinitions can refer to the same node bridge.
For example, NICo's `vm-bmc-admin` attachment can remain in `nico-system` while
the runtime transit attachment lives in `vm-system`; both name
`nico-vm-admin` as their underlying bridge.

Do not create host-side `vm network export` links for this topology. Here, the
only VM-facing node ports are the two bridge-CNI peers; the links belong inside
the runtime pod. Reusing both paths could connect an unexpected runtime or
create a duplicate L2 path.

Do not schedule two active runtime pods against the same state directory. Use
one replica, a recreate-style update, a single-writer PVC, and node placement
that preserves access to that PVC. The per-user daemon lock is a final
protection against accidental concurrent use, not a replacement for workload
placement. Prefer `ReadWriteOncePod` storage when the cluster's storage class
supports it.

## Transit NetworkAttachmentDefinitions

Create L2-only attachments in the runtime pod's namespace. The following
definitions deliberately contain no address, route, gateway, or default-route
configuration:

```yaml
apiVersion: k8s.cni.cncf.io/v1
kind: NetworkAttachmentDefinition
metadata:
  name: nico-vm-admin-transit
  namespace: vm-system
spec:
  config: |-
    {
      "cniVersion": "0.3.1",
      "name": "nico-vm-admin-transit",
      "type": "bridge",
      "bridge": "nico-vm-admin",
      "mtu": 1500,
      "macspoofchk": false,
      "portIsolation": false,
      "ipam": {}
    }
---
apiVersion: k8s.cni.cncf.io/v1
kind: NetworkAttachmentDefinition
metadata:
  name: nico-vm-fabric-transit
  namespace: vm-system
spec:
  config: |-
    {
      "cniVersion": "0.3.1",
      "name": "nico-vm-fabric-transit",
      "type": "bridge",
      "bridge": "nico-vm-fabric",
      "mtu": 1500,
      "macspoofchk": false,
      "portIsolation": false,
      "ipam": {}
    }
```

`macspoofchk` must remain disabled because each transit port intentionally
emits frames from many guest source MACs. `portIsolation` must remain disabled
so the runtime port can communicate with the NICo pod ports on the same node
bridge. Empty IPAM makes the attachment an L2 transit port rather than a pod
endpoint. The node bridge, pod uplink, pod bridge, export, managed network, and
guest NICs must all use the same MTU.

The bridge plugin and Multus behavior used here are documented by the
[CNI bridge plugin](https://www.cni.dev/plugins/current/main/bridge/) and the
[Multus network annotation guide](https://github.com/k8snetworkplumbingwg/multus-cni/blob/master/docs/how-to-use.md).

## Runtime workload shape

The runtime workload needs a normal primary interface plus the two Multus
attachments:

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: vmctl
  namespace: vm-system
spec:
  replicas: 1
  strategy:
    type: Recreate
  selector:
    matchLabels:
      app: vmctl
  template:
    metadata:
      labels:
        app: vmctl
      annotations:
        k8s.v1.cni.cncf.io/networks: |-
          [
            {"name":"nico-vm-admin-transit","interface":"admin-uplink"},
            {"name":"nico-vm-fabric-transit","interface":"fabric-uplink"}
          ]
    spec:
      automountServiceAccountToken: false
      nodeSelector:
        vm.nvidia.com/nico-lab: "true"
      terminationGracePeriodSeconds: 600
      containers:
        - name: runtime
          image: registry.example.com/vm-runtime:<immutable-tag>
          command: ["/usr/local/bin/vm-k8s-supervisor"]
          env:
            - name: XDG_RUNTIME_DIR
              value: /run/vm-runtime
          securityContext:
            privileged: true
            runAsUser: 0
          volumeMounts:
            - name: state
              mountPath: /var/lib/vm
            - name: runtime
              mountPath: /run/vm-runtime
            - name: vhost-vsock
              mountPath: /dev/vhost-vsock
            - name: tun
              mountPath: /dev/net/tun
      volumes:
        - name: state
          persistentVolumeClaim:
            claimName: vmctl-state
        - name: runtime
          emptyDir: {}
        - name: vhost-vsock
          hostPath:
            path: /dev/vhost-vsock
            type: CharDevice
        - name: tun
          hostPath:
            path: /dev/net/tun
            type: CharDevice
```

This is the production workload shape. The focused reference provides a
[ready-to-apply MicroK8s variant](../examples/k8s-vm-runtime/k8s/workloads.yaml)
and the concrete
[`vm-k8s-supervisor`](../examples/k8s-vm-runtime/entrypoint.sh). A production
operator must still supply an immutable published image, storage class, node
label, resource requests and limits, and site-specific stack configuration.
Capacity must include all guest memory, vCPUs, images, overlays, and QEMU
overhead because Kubernetes accounts for the group as one pod. The image must
include `vm`, its runtime dependencies and firmware, `iproute2`, and the small
amount of tooling used by the supervisor.

A privileged container is the practical first implementation because it needs
TUN/TAP, vhost-vsock, nested network namespaces, and `CAP_NET_ADMIN`, and can
use KVM when the node exposes it. This
does not make `hostNetwork` or `hostPID` necessary. It does make the pod a
trusted, node-sensitive workload that should run in a dedicated namespace and
on a dedicated lab node.

## Process and privilege split

Lifecycle commands and the daemon must run as one dedicated, non-root VM
owner. Because format 0.3 converges links inside `stack up`, the daemon process
that executes stack operations must retain `CAP_NET_ADMIN`; launching a second
root-owned `vm stack up` would select the wrong per-user command and state
boundary. A root container supervisor can enter the VM owner's UID while
retaining that one ambient capability. Running every `vm` command as root
would bypass the intended ownership boundary.

The reference image provides `vm-as-owner` for `kubectl exec` operations. It
enters UID 1000 with the device groups observed inside the pod, then contacts
the same UID's daemon and state. Use that wrapper rather than invoking a
stateful `vm` command as container root.

A two-container design is possible, but both containers must mount the runtime
directory, daemon and lifecycle processes must use the same UID, and the pod
must set `shareProcessNamespace: true`. Any privileged helper needs to see the
namespace-anchor PIDs created by `vm` as well as share the pod network
namespace, but format 0.3 does not require a helper to issue separate `ip` or
`vm network link` commands. The single-container supervisor is simpler for the
first implementation.

The runtime container must not run or depend on a systemd manager.
`vm-k8s-supervisor` is PID 1 and starts `vm daemon` directly; Kubernetes owns
pod restart policy and the supervisor owns orderly guest shutdown. Host
runtime supervision changes must preserve this container-specific process
boundary rather than adding systemd to the runtime image.

Run the full `vm daemon` when guest BMC power control is required. Its host
AF_VSOCK listener uses port `4051`, which is shared across containers on the
same kernel. The node must not also run another full daemon that owns that
port. `vm daemon --command-only` avoids the collision but deliberately disables
guest-originated BMC power, so it is not sufficient for the NICo behavioral
lab.

## Deterministic startup

The supervisor owns this order:

1. Wait for `admin-uplink` and `fabric-uplink` to be created by CNI.
2. Start the full `vm daemon` as the VM owner with `CAP_NET_ADMIN`, and wait for
   `$XDG_RUNTIME_DIR/vm/daemon.sock`.
3. Run `vm stack up -f /etc/vm-lab/vm.yaml` as that VM owner. Stack format 0.3
   preflights both CNI targets, creates the managed networks, converges their
   links, and only then starts dependent guests.
4. Report pod readiness only after the requested VM and network checks pass.

In this deployment, the export's `host_interface` name is relative to the
process that executes stack link convergence. Because that process is inside
the runtime container, the interface appears in the pod network namespace
rather than the node network namespace.

The stack owns both shared links directly:

```yaml
version: "0.3"
name: nico-local
networks:
  bmc-admin:
    mtu: 1500
    link:
      interface: admin-uplink
  fabric:
    mtu: 1500
    link:
      interface: fabric-uplink
  host-link-1:
    mtu: 1500
```

Stack preflight accepts only an up, unnumbered Ethernet target at the managed
network's MTU. It tolerates automatic IPv6 link-local state but rejects other
addresses, routes, or masters without rewriting them. A repeated identical
apply is an idempotent reconcile; an incompatible existing object is a
structured conflict. Adding, removing, or changing link intent on an existing
stack network requires `stack down`, preventing a live broadcast domain from
being silently rewired.

## Runnable MicroK8s walkthrough

The focused example uses two guests and a `nico-services` pod that stands in
for NICo's DHCP-facing interfaces. It exercises the same L2 shape without
requiring NICo images or site configuration. The example is intentionally
node-local and uses MicroK8s host-path storage; replace those development
choices before deploying a production lab.

The checked-in walkthrough requires an amd64 single-node MicroK8s host, Docker
for building the runtime image, and the current amd64 `vm` executable in `PATH`.
The container recipe and guest images are architecture-specific; this helper
does not cross-build an arm64 runtime. Nested KVM is
optional; the example automatically patches `/dev/kvm` into the runtime pod
when it exists and otherwise uses QEMU software emulation. Enable the required
add-ons, then create the two operator-owned node bridges:

```sh
sudo microk8s enable dns
sudo microk8s enable hostpath-storage
sudo microk8s enable community
sudo microk8s enable multus
./examples/k8s-vm-runtime/setup-node.sh
```

Build the reference runtime image from the current `vm` executable and load it
into MicroK8s's containerd image store:

```sh
./examples/k8s-vm-runtime/build-image.sh
```

Apply the L2-only NetworkAttachmentDefinitions, stack ConfigMap, NICo stand-in,
PVC, and runtime Deployment. `KUBE_SUDO=1` is useful before the current shell
has picked up membership in the `microk8s` group:

```sh
KUBE_SUDO=1 ./examples/k8s-vm-runtime/up.sh
KUBE_SUDO=1 ./examples/k8s-vm-runtime/verify.sh
```

The first runtime rollout can take several minutes because the supervisor runs
`stack build` once and records completion on the PVC before it runs `stack up`.
Later pod replacements skip the build and reuse that image, its overlays, and
the saved link identities. A file lock on that PVC serializes terminating and
replacement supervisors, so only one daemon owns the guests and host vsock IDs
at a time. Recreate the PVC when intentionally changing the example's image
build. The verifier checks both guest leases on both transit networks, stable
link IDs across an identical apply, a private unlinked network, and the node
bridge forwarding database learning both guest MACs behind one runtime CNI
port.

Inspect the pod-local ownership boundary directly:

```sh
pod=$(microk8s kubectl get pod -n vm-system -l app=vmctl \
  -o jsonpath='{.items[0].metadata.name}')
microk8s kubectl exec -n vm-system "$pod" -- \
  vm-as-owner vm --state-dir /var/lib/vm network link list
```

Exercise replacement recovery and verify the topology again:

```sh
microk8s kubectl delete pod -n vm-system "$pod" --wait
microk8s kubectl rollout status deployment/vmctl -n vm-system --timeout=15m
KUBE_SUDO=1 ./examples/k8s-vm-runtime/verify.sh
```

The checked-in `k8s-vm-runtime` focused definition performs this sequence on a
disposable Ubuntu environment. It additionally proves that
`vm-k8s-supervisor`, rather than systemd, is PID 1, checks that no systemd
manager or manager socket exists inside the runtime container, replaces the
pod, and repeats functional verification. It is not part of the default L0 or
L1 matrices while direct-host MicroK8s ownership is being defined.

When finished with a manual walkthrough, remove the example namespace, its
PVC, and the two exact node bridges:

```sh
KUBE_SUDO=1 ./examples/k8s-vm-runtime/down.sh
```

## Shutdown and recovery

On normal termination, the supervisor must:

1. fail readiness so no automation treats the runtime as healthy;
2. run `vm stack stop -f /etc/vm-lab/vm.yaml` as the VM owner and allow guests
   their configured shutdown window;
3. stop the daemon and exit.

The supervisor must not delete `admin-uplink` or `fabric-uplink`; kubelet and
Multus own those interfaces. Pod-local bridges disappear with the pod network
namespace.

Normal pod replacement deliberately preserves declarative link intent; it is
not a stack teardown. Kubelet removes the pod-local bridges and CNI interfaces
with the namespace. Use `vm stack down` only when deleting the lab; it removes
stack-owned links before their networks and still preserves the CNI-owned
external interfaces.

An abrupt pod or node failure kills the QEMU processes and removes the pod
network namespace and CNI veths. The PVC preserves `vm` state, images, and disk
overlays. On restart, format 0.3 `stack up` rebuilds the saved exports and owned
bridges after the CNI target names reappear, and then restores the guests. This
is crash recovery, not live migration: all guests in the pod share one failure
and restart domain.

## L2 and NICo constraints

The transport is transparent Ethernet. DHCP discover, offer, request, and ACK
frames, PXE traffic, ARP, and ordinary unicast can cross it without NAT or a
Kubernetes Service. Several conditions still apply:

- Every guest MAC must be unique across the shared L2 domain.
- NICo DHCP or the example relay must recognize any new client MACs. A working
  bridge does not override NICo inventory, relay allowlists, lease policy, or
  PXE classification.
- The pod bridge must never join admin and fabric, attach `eth0`, or connect a
  transit path back to the same L2 twice; any of those creates leakage or a
  switching loop.
- The node bridge receives multiple source MACs from one CNI veth by design.
  Admission policy, CNI hardening, or switch-port security must not reduce that
  port to the pod interface's own MAC.
- Secondary L2 interfaces may not be governed by the primary CNI's Kubernetes
  NetworkPolicy. Treat them like switch ports on the lab networks.
- Node-local Linux bridges do not extend this design across cluster nodes. A
  multi-node L2 overlay or physical attachment is a separate design.

## Acceptance checks

Before relying on the design for PXE, verify all of the following:

1. The runtime pod has primary `eth0`, `admin-uplink`, and `fabric-uplink`, and
   only `eth0` owns the default route.
2. `vm network link inspect bmc-admin` and its fabric equivalent report
   `ready`, the intended external interface, and the expected MTU.
3. Each VM-owned link bridge contains exactly its uplink and saved export.
4. After guest traffic, the node bridge forwarding database learns each guest
   MAC behind the runtime pod's CNI veth, not behind the NICo pod port.
5. A guest DHCP exchange is visible at the intended NICo relay or server, and
   its reply reaches that guest.
6. A blank target completes the intended NICo PXE handoff.
7. Guest BMC power requests work through the pod's full daemon with no AF_VSOCK
   port conflict.
8. Deleting the runtime pod stops all guests, and its replacement reconciles
   the PVC state, rebuilds the two L2 paths, and restarts the stack.

These checks prove both forwarding directions. A successful DHCP discover
alone proves only guest-to-NICo broadcast delivery, not the return path or PXE
lifecycle.
