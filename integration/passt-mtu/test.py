#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Verify ToR NAT preserves an MTU-1300 client's TCP MSS on return traffic."""

import concurrent.futures
import os
import re
from pathlib import Path
import subprocess
import sys
import time


def main():
    if len(sys.argv) != 3:
        raise SystemExit("usage: test.py RESULTS_DIRECTORY STATE_DIRECTORY")
    fixtures = Path(__file__).resolve().parent
    results = Path(sys.argv[1]).resolve()
    results.mkdir(parents=True, exist_ok=True)
    vm = [os.environ.get("VM", "vm"), "--state-dir", str(Path(sys.argv[2]).resolve())]
    stack = vm + ["stack", "-f", str(fixtures / "vm.yaml")]

    def run(label, args, *, timeout=30, input=None, check=True):
        input_options = {"stdin": subprocess.DEVNULL} if input is None else {"input": input}
        result = subprocess.run(args, capture_output=True, timeout=timeout, **input_options)
        (results / (label + ".log")).write_bytes(result.stdout + result.stderr)
        print(label, "exit", result.returncode, flush=True)
        if check:
            result.check_returncode()
        return result

    def guest(node, args):
        return vm + ["shell", "passt-mtu-" + node, "--"] + args

    def script(label, node, data):
        return run(label, guest(node, ["sudo", "bash", "-s"]), input=data)

    try:
        run("up", stack + ["up"], timeout=600)
        script("uplink", "tor", b"""set -eu
for i in $(seq 1 30); do
    if ip -4 route show default | grep -q default; then exit 0; fi
    sleep 1
done
ip -br address
exit 1
""")
        script("tor-setup", "tor", (fixtures / "setup-tor.sh").read_bytes())
        script("nat", "tor", b"""set -eu
sysctl -w net.ipv4.ip_forward=1
nft add table ip passt_test
nft 'add chain ip passt_test postrouting { type nat hook postrouting priority srcnat; policy accept; }'
nft add rule ip passt_test postrouting iifname dpu1 oifname enp0s4 masquerade
""")
        script("host-setup", "host", (fixtures / "setup-host.sh").read_bytes())
        resolved = run("resolve", guest("host", ["getent", "ahostsv4", "speed.cloudflare.com"]))
        address = resolved.stdout.decode().split()[0]
        endpoints = [("tor", False), ("host", False), ("host", True)]

        def capture(node, namespace):
            prefix = ["sudo"] + (["ip", "netns", "exec", "client"] if namespace else [])
            name = node + ("-ns" if namespace else "")
            captured = run(name + "-capture", guest(node, prefix + [
                "timeout", "32", "tcpdump", "-U", "-ni", "any", "-s", "0",
                "-w", "/tmp/passt-mtu-" + name + ".pcap", "tcp port 443 or icmp",
            ]), timeout=40, check=False)
            if captured.returncode != 124:
                captured.check_returncode()

        with concurrent.futures.ThreadPoolExecutor() as pool:
            captures = [pool.submit(capture, *endpoint) for endpoint in endpoints]
            time.sleep(2)
            downloaded = run("curl", guest("host", [
                "sudo", "ip", "netns", "exec", "client", "curl", "-4", "--noproxy", "*",
                "--fail", "--silent", "--show-error", "--max-time", "25", "--resolve",
                "speed.cloudflare.com:443:" + address, "--output", "/tmp/passt-mtu-payload",
                "--write-out", "http=%{http_code} bytes=%{size_download} seconds=%{time_total}\n",
                "https://speed.cloudflare.com/__down?bytes=10000000",
            ]), timeout=30, check=False)
            for captured in captures:
                captured.result()

        incoming_lengths = []
        # Preserve captures even when the regression makes curl time out.
        for node, namespace in endpoints:
            name = node + ("-ns" if namespace else "")
            path = "/tmp/passt-mtu-" + name + ".pcap"
            captured = subprocess.run(guest(node, ["sudo", "cat", path]),
                                      stdin=subprocess.DEVNULL, capture_output=True, check=True, timeout=30)
            (results / (name + ".pcap")).write_bytes(captured.stdout)
            decoded = run(name + "-decoded", guest(node, ["sudo", "tcpdump", "-nn", "-vvv", "-r", path]))
            if node == "host" and not namespace:
                lines = decoded.stdout.decode().splitlines()
                for header, packet in zip(lines, lines[1:]):
                    if ".443 > 10.78.0.2." in packet:
                        length = re.search(r"proto TCP \(6\), length (\d+)\)", header)
                        if length:
                            incoming_lengths.append(int(length[1]))
        downloaded.check_returncode()
        if not incoming_lengths or max(incoming_lengths) > 1300:
            raise RuntimeError("return packets exceed the client's MTU: " + str(max(incoming_lengths, default=0)))
        payload = run("payload", guest("host", ["sudo", "wc", "-c", "/tmp/passt-mtu-payload"]))
        if int(payload.stdout.split()[0]) != 10_000_000:
            raise RuntimeError("incomplete HTTPS payload")
        run("dns", guest("tor", ["getent", "ahostsv4", "google.com"]))
    finally:
        run("down", stack + ["down", "--force"], timeout=120)


if __name__ == "__main__":
    main()
