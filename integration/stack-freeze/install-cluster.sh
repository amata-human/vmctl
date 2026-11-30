#!/usr/bin/env bash
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
# Run inside the disposable outer VM, after creating cluster.yaml.
set -euo pipefail
: "${VM_BIN:?set VM_BIN to the vm under test}"
: "${VM_STATE:?set VM_STATE to the isolated state directory}"
work=${FREEZE_WORK:-$HOME/freeze-test}
mkdir -p "$work"
umask 077
if [[ ! -s $work/k3s-token ]]; then openssl rand -hex 32 > "$work/k3s-token"; fi
vm() { "$VM_BIN" --state-dir "$VM_STATE" "$@"; }
index=10
for node in freeze-control freeze-worker-a freeze-worker-b; do
  vm cp "$work/k3s-token" "$node:/tmp/freeze-k3s-token"
  vm shell "$node" -- sudo bash -s -- "$node" "192.168.77.$index" "${FREEZE_NIC_DRIVER:-}" <<'GUEST'
set -euo pipefail
node=$1
address=$2
driver=${3:-}
egress=$(ip -o -4 route show default | awk '{print $5; exit}')
interface=''
for candidate in /sys/class/net/*; do
  candidate=${candidate##*/}
  if [[ $candidate != lo && $candidate != "$egress" && -e /sys/class/net/$candidate/device ]]; then
    if [[ -n $driver && $(basename "$(readlink -f "/sys/class/net/$candidate/device/driver")") != "$driver" ]]; then continue; fi
    interface=$candidate; break
  fi
done
[[ -n $interface ]]
install -d -m 0700 /var/lib/vmctl-freeze-net
printf "%s\n" "$interface" > /var/lib/vmctl-freeze-net/interface
# Keep the cluster address across networkd restarts, including package updates.
install -d -m 0755 /etc/systemd/network
cat > /etc/systemd/network/05-vmctl-freeze.network <<NETWORK
[Match]
Name=$interface
[Network]
Address=$address/24
DHCP=no
LinkLocalAddressing=ipv6
NETWORK
networkctl reload
networkctl reconfigure "$interface"
ip link set "$interface" up
ip address replace "$address/24" dev "$interface"
hostnamectl set-hostname "$node"
install -m 0600 /tmp/freeze-k3s-token /root/freeze-k3s-token
rm /tmp/freeze-k3s-token
curl -fsSL https://get.k3s.io -o /tmp/install-k3s.sh
if [[ $node == freeze-control ]]; then
  INSTALL_K3S_VERSION=v1.34.1+k3s1 K3S_TOKEN_FILE=/root/freeze-k3s-token sh /tmp/install-k3s.sh server \
    --node-name "$node" --node-ip "$address" --advertise-address "$address" --flannel-iface "$interface" \
    --disable traefik --disable servicelb --disable metrics-server
else
  INSTALL_K3S_VERSION=v1.34.1+k3s1 K3S_TOKEN_FILE=/root/freeze-k3s-token K3S_URL=https://192.168.77.10:6443 \
    sh /tmp/install-k3s.sh agent --node-name "$node" --node-ip "$address" --flannel-iface "$interface"
fi
GUEST
  vm shell "$node" -- cat /proc/sys/kernel/random/boot_id > "$work/$node.boot-before"
  vm shell "$node" -- sudo sh -ceu 'printf "execution-memory-survives\n" > /dev/shm/freeze-marker'
  vm shell "$node" -- sh -ceu 'printf "disk-survives\n" > "$HOME/freeze-marker"'
  vm shell "$node" -- sudo bash -s -- prepare < "$(dirname "$0")/tpm-markers.sh"
  index=$((index + 1))
done
vm shell freeze-control -- sudo k3s kubectl wait nodes --all --for=condition=Ready --timeout=300s
vm shell freeze-control -- sudo k3s kubectl create configmap freeze-marker --from-literal=value=checkpoint-survives
vm shell freeze-control -- sudo k3s kubectl apply -f - <<'WORKLOAD'
apiVersion: apps/v1
kind: DaemonSet
metadata:
  name: freeze-http
spec:
  selector:
    matchLabels: {app: freeze-http}
  template:
    metadata:
      labels: {app: freeze-http}
    spec:
      containers:
      - name: http
        image: busybox:1.37.0
        command: [sh, -c, 'mkdir -p /www; echo resumed-cluster > /www/index.html; exec httpd -f -p 8080 -h /www']
        resources:
          requests: {cpu: 10m, memory: 8Mi}
          limits: {memory: 32Mi}
        readinessProbe:
          httpGet: {path: /, port: 8080}
---
apiVersion: v1
kind: Service
metadata:
  name: freeze-http
spec:
  selector: {app: freeze-http}
  ports:
  - port: 80
    targetPort: 8080
WORKLOAD
vm shell freeze-control -- sudo k3s kubectl rollout status daemonset/freeze-http --timeout=300s
vm shell freeze-control -- sudo k3s kubectl get nodes -o json > "$work/nodes-before.json"
vm shell freeze-control -- sudo k3s kubectl get configmap freeze-marker -o json > "$work/configmap-before.json"
vm shell freeze-control -- sudo k3s kubectl get pods -A -o wide
