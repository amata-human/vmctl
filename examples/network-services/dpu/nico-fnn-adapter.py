#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""QEMU lab implementation of the NVUE/HBN hardware boundary.

NICo Core remains the source of network intent and the real forge-dpu-agent is
the only client allowed to submit configuration. This service implements the
small NVUE REST surface used by that agent and projects the submitted bridge,
VLAN, and VNI configuration onto real Open vSwitch ports in the guest.
"""

import base64
import hmac
import ipaddress
import json
import os
import re
import ssl
import socket
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import subprocess
import tempfile
import threading
import time
import urllib.parse
import urllib.request
import uuid


STATE_DIR = Path("/var/lib/vm-nico-hbn")
STATE_FILE = STATE_DIR / "state.json"
CERT_DIR = STATE_DIR / "forge"
DATA_DIR = STATE_DIR / "data"
STATUS_FILE = Path("/run/vm-nico-hbn-ready")
BRIDGE = "br-vpc"
HOST_PORT = "host0"
TUNNEL_PORT = "vxlan0"
REVISION_RE = re.compile(r"^/nvue_v1/revision/([A-Za-z0-9_.-]+)$")
# NICo machine IDs are opaque, lowercase alphanumeric identifiers (currently
# rendered with an fm100 prefix), not UUIDs. Read the final SPIFFE path segment
# without assigning a storage representation to Core's public identity.
MACHINE_ID_RE = re.compile(r"spiffe://[^/]+/[^/]+/machine/([a-z0-9]+)")


def run(*args):
    return subprocess.run(args, check=True, text=True, capture_output=True)


def load_state():
    try:
        return json.loads(STATE_FILE.read_text())
    except FileNotFoundError:
        return {"next_revision": 1, "revisions": {}, "applied_revision": None,
                "agent": {"enrolled": False}}


def save_state(state):
    STATE_DIR.mkdir(mode=0o700, parents=True, exist_ok=True)
    fd, temporary = tempfile.mkstemp(dir=STATE_DIR, prefix="state.", text=True)
    try:
        with os.fdopen(fd, "w") as stream:
            json.dump(state, stream, sort_keys=True)
            stream.write("\n")
            stream.flush()
            os.fsync(stream.fileno())
        os.chmod(temporary, 0o600)
        os.replace(temporary, STATE_FILE)
    finally:
        try:
            os.unlink(temporary)
        except FileNotFoundError:
            pass


def extract_dataplane(config):
    bridge = config.get("bridge", {}).get("domain", {}).get("br_default", {})
    vlans = bridge.get("vlan", {})
    mappings = []
    for vlan, value in vlans.items():
        for vni in value.get("vni", {}):
            mappings.append((int(vlan), int(vni)))

    interfaces = config.get("interface", {})
    access_vlan = None
    # Production HBN names the host PF representor pf0hpf_if. The VM's host0
    # port is the behavioral equivalent at this explicitly simulated boundary.
    for name in ("pf0hpf_if", "pf0vf0_if"):
        access = interfaces.get(name, {}).get("bridge", {}).get(
            "domain", {}).get("br_default", {}).get("access")
        if access is not None:
            access_vlan = int(access)
            break

    if access_vlan is None:
        return None
    vnis = [vni for vlan, vni in mappings if vlan == access_vlan]
    if len(vnis) != 1:
        raise ValueError("host access VLAN must map to exactly one VNI")
    return {"vlan": access_vlan, "vni": vnis[0]}


def disable_dataplane():
    run("ovs-vsctl", "--if-exists", "del-br", BRIDGE)


def apply_dataplane(config, revision):
    projection = extract_dataplane(config)
    if projection is None:
        disable_dataplane()
        return None
    local_ip = str(ipaddress.ip_address(os.environ["DPU_FABRIC_IP"]))
    remote_ip = str(ipaddress.ip_address(os.environ["DPU_FABRIC_PEER_IP"]))
    if local_ip == remote_ip:
        raise ValueError("DPU fabric endpoints must be distinct")
    run("ovs-vsctl", "--may-exist", "add-br", BRIDGE)
    run("ovs-vsctl", "set", "bridge", BRIDGE, "fail_mode=secure", "stp_enable=false")
    run("ovs-vsctl", "--may-exist", "add-port", BRIDGE, HOST_PORT)
    run("ovs-vsctl", "--may-exist", "add-port", BRIDGE, TUNNEL_PORT, "--",
        "set", "interface", TUNNEL_PORT, "type=vxlan",
        f"options:local_ip={local_ip}", f"options:remote_ip={remote_ip}",
        f"options:key={projection['vni']}",
        f"external_ids:nico-nvue-revision={revision}",
        f"external_ids:nico-vlan={projection['vlan']}")
    run("ip", "link", "set", "dev", HOST_PORT, "up")
    run("ip", "link", "set", "dev", BRIDGE, "up")
    run("ovs-ofctl", "del-flows", BRIDGE)
    run("ovs-ofctl", "add-flow", BRIDGE, "priority=0,actions=normal")
    return {**projection, "local_ip": local_ip, "remote_ip": remote_ip}


def install_enrollment(payload):
    required = {"root_ca", "machine_interface_id"}
    if set(payload) != required:
        raise ValueError("enrollment requires the Core root_ca and machine_interface_id")
    if "-----BEGIN" not in payload["root_ca"] or len(payload["root_ca"]) > 65536:
        raise ValueError("root_ca is not a PEM document")
    try:
        machine_interface_id = str(uuid.UUID(payload["machine_interface_id"]))
    except (AttributeError, TypeError, ValueError) as error:
        raise ValueError("machine_interface_id is not a UUID") from error
    if machine_interface_id != payload["machine_interface_id"]:
        raise ValueError("machine_interface_id is not canonical")
    CERT_DIR.mkdir(mode=0o700, parents=True, exist_ok=True)
    root_ca = CERT_DIR / "forge_root.pem"
    root_ca.write_text(payload["root_ca"])
    root_ca.chmod(0o600)
    config = CERT_DIR / "config.toml"
    config.write_text(
        '[forge-system]\n'
        f'api-server = "{os.environ["NICO_CORE_API"]}"\n'
        'root-ca = "/opt/forge/forge_root.pem"\n'
        'client-cert = "/opt/forge/machine_cert.pem"\n'
        'client-key = "/opt/forge/machine_cert.key"\n\n'
        '[machine]\n'
        'is-fake-dpu = false\n'
        f'interface-id = "{machine_interface_id}"\n\n'
        '[period]\n'
        'main-loop-active-secs = 2\n'
        'main-loop-idle-secs = 5\n'
        'network-config-fetch-secs = 2\n'
        'version-check-secs = 600\n'
        'inventory-update-secs = 3600\n')
    config.chmod(0o600)
    factory_mac = os.environ.get("DPU_FACTORY_MAC", os.environ["DPU_HOST_MAC"]).lower()
    if not re.fullmatch(r"[0-9a-f]{2}(:[0-9a-f]{2}){5}", factory_mac):
        raise ValueError("DPU_HOST_MAC is invalid")
    serial = os.environ.get("DPU_SERIAL", "VM-NICO-DPU-" + factory_mac.replace(":", ""))
    # NICo's Site Explorer derives a DPU's stable machine ID from the Redfish
    # product serial plus the same placeholder board/chassis serials emitted by
    # in-band BlueField discovery. Keep this simulated in-band snapshot byte-for-
    # byte compatible with that identity contract so secure discovery can match
    # the agent to the interface Site Explorer associated with the DPU.
    dpu_board_serial = "Unspecified Base Board Serial Number"
    dpu_chassis_serial = "Unspecified Chassis Board Serial Number"
    hardware = {
        "block_devices": [],
        "machine_type": "aarch64",
        "nvme_devices": [],
        "dmi_data": {
            "board_name": "BlueField SoC",
            "board_version": "qemu-behavioral",
            "bios_version": "qemu-behavioral",
            "bios_date": "01/01/2026",
            "product_serial": serial,
            "board_serial": dpu_board_serial,
            "chassis_serial": dpu_chassis_serial,
            "product_name": "BlueField SoC",
            "sys_vendor": "NVIDIA",
        },
        "infiniband_interfaces": [],
        "dpu_info": {
            "part_number": "VM-NICO-DPU",
            "firmware_date": "2026-01-01",
            "product_version": "qemu-behavioral",
            "firmware_version": "qemu-behavioral",
            "part_description": "QEMU behavioral BlueField boundary",
            "factory_mac_address": factory_mac,
            "switches": [],
        },
        "gpus": [],
        "memory_devices": [],
        "network_interfaces": [{"mac_address": factory_mac}],
        "cpu_info": [],
    }
    DATA_DIR.mkdir(mode=0o700, parents=True, exist_ok=True)
    hardware_path = DATA_DIR / "hw_output.json"
    hardware_path.write_text(json.dumps(hardware, sort_keys=True) + "\n")
    hardware_path.chmod(0o600)
    # The production containerized agent's init container copies the DPU
    # host's resolver addresses into this shared file. This VM owns that same
    # platform boundary, so derive the addresses from admin0's real DHCP state
    # before starting the unmodified main agent container.
    nameservers = admin_nameservers()
    if not nameservers:
        raise ValueError("admin0 has no DHCP-provided nameservers")
    nameservers_path = DATA_DIR / "nameservers"
    nameservers_path.write_text("".join(f"{address}\n" for address in nameservers))
    nameservers_path.chmod(0o600)
    env = STATE_DIR / "agent.env"
    env.write_text('NICO_AGENT_ENROLLED=1\n')
    env.chmod(0o600)
    run("systemctl", "enable", "vm-nico-dpu-agent.service")
    run("systemctl", "restart", "vm-nico-dpu-agent.service")
    return serial


def admin_nameservers():
    result = run("resolvectl", "dns", "admin0")
    _, separator, values = result.stdout.partition(":")
    if not separator:
        return []
    addresses = []
    for value in values.split():
        try:
            address = ipaddress.ip_address(value)
        except ValueError:
            continue
        if address not in addresses:
            addresses.append(address)
    return addresses


def admin_address():
    admin_network = ipaddress.ip_network(os.environ["DPU_ADMIN_CIDR"])
    result = subprocess.run(
        ["ip", "-4", "-o", "address", "show", "dev", "admin0", "scope", "global"],
        check=False, text=True, capture_output=True)
    for line in result.stdout.splitlines():
        fields = line.split()
        if len(fields) >= 4:
            try:
                address = ipaddress.ip_interface(fields[3])
            except ValueError:
                continue
            if address.ip in admin_network:
                return str(address.ip)
    return None


def configure_bootstrap_routes(admin_ip):
    admin_network = ipaddress.ip_network(os.environ["DPU_ADMIN_CIDR"])
    fabric_interface = ipaddress.ip_interface(os.environ["DPU_FABRIC_ADDRESS"])
    fabric_network = fabric_interface.network
    gateway = str(ipaddress.ip_address(os.environ["DPU_ADMIN_GATEWAY"]))
    destinations = set()
    for variable in ("NICO_CORE_API", "NICO_PXE_URL"):
        parsed = urllib.parse.urlparse(os.environ[variable])
        if not parsed.hostname:
            raise ValueError(f"{variable} has no hostname")
        destinations.add(socket.gethostbyname(parsed.hostname))
    for destination in destinations:
        address = ipaddress.ip_address(destination)
        if address in fabric_network:
            run("ip", "route", "replace", f"{destination}/32",
                "dev", "fabric0", "src", str(fabric_interface.ip))
        elif address in admin_network:
            run("ip", "route", "replace", f"{destination}/32",
                "dev", "admin0", "src", admin_ip)
        else:
            run("ip", "route", "replace", f"{destination}/32", "via", gateway,
                "dev", "admin0", "src", admin_ip)


def fetch_bootstrap_document(url):
    with urllib.request.urlopen(url, timeout=10) as response:
        document = response.read(2 * 1024 * 1024 + 1)
    if len(document) > 2 * 1024 * 1024:
        raise ValueError(f"bootstrap response from {url} is too large")
    return document


def enrollment_from_pxe():
    pxe_url = os.environ["NICO_PXE_URL"].rstrip("/")
    user_data = fetch_bootstrap_document(
        pxe_url + "/api/v0/cloud-init/user-data").decode()
    config_match = re.search(
        r"(?ms)^\s*-\s+path:\s+/etc/forge/config\.toml\s*$"
        r".*?^\s*content:\s*([A-Za-z0-9+/=]+)\s*$",
        user_data)
    if config_match is None:
        raise ValueError("NICo PXE user-data does not contain the agent configuration")
    try:
        config = base64.b64decode(config_match.group(1), validate=True).decode()
    except (ValueError, UnicodeDecodeError) as error:
        raise ValueError("NICo PXE agent configuration is invalid") from error
    interface_match = re.search(
        r'^\s*interface-id\s*=\s*"([0-9a-fA-F-]{36})"\s*$',
        config, re.MULTILINE)
    if interface_match is None:
        raise ValueError("NICo PXE agent configuration has no interface ID")
    root_ca = fetch_bootstrap_document(
        pxe_url + "/api/v0/tls/root_ca").decode()
    return {"root_ca": root_ca,
            "machine_interface_id": interface_match.group(1).lower()}


def bootstrap_agent():
    reported_error = None
    while True:
        admin_ip = admin_address()
        if admin_ip is None:
            error = "waiting for NICo DHCP lease on admin0"
        else:
            try:
                configure_bootstrap_routes(admin_ip)
                if load_state().get("agent", {}).get("enrolled"):
                    return
                payload = enrollment_from_pxe()
                serial = install_enrollment(payload)
                state = load_state()
                state["agent"] = {
                    "enrolled": True,
                    "discovery_serial": serial,
                    "bootstrap": "nico-pxe-cloud-init",
                    "admin_ip": admin_ip,
                }
                save_state(state)
                print(f"enrolled from NICo PXE as {serial} via {admin_ip}", flush=True)
                return
            except (OSError, ValueError, KeyError, subprocess.CalledProcessError) as exc:
                error = str(exc)
        if error != reported_error:
            print(f"PXE bootstrap pending: {error}", flush=True)
            state = load_state()
            state.setdefault("agent", {})["bootstrap_pending"] = error
            save_state(state)
            reported_error = error
        time.sleep(5)


def registered_machine_id():
    certificate = CERT_DIR / "machine_cert.pem"
    if not certificate.exists():
        return None
    result = run("openssl", "x509", "-in", str(certificate), "-noout", "-ext",
                 "subjectAltName")
    match = MACHINE_ID_RE.search(result.stdout)
    return None if match is None else match.group(1)


class Handler(BaseHTTPRequestHandler):
    server_version = "vm-nico-nvue-hbn/1"

    def respond(self, status, body=None):
        encoded = b"" if body is None else json.dumps(body, sort_keys=True).encode() + b"\n"
        self.send_response(status)
        if encoded:
            self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)

    def basic_authorized(self):
        supplied = self.headers.get("Authorization", "")
        expected = base64.b64encode(
            f'{os.environ["NVUE_USERNAME"]}:{os.environ["NVUE_PASSWORD"]}'.encode()).decode()
        return hmac.compare_digest(supplied, f"Basic {expected}")

    def bearer_authorized(self):
        expected = f'Bearer {os.environ["DPU_BOOTSTRAP_TOKEN"]}'
        return hmac.compare_digest(self.headers.get("Authorization", ""), expected)

    def require(self, predicate):
        if predicate():
            return True
        self.respond(401, {"error": "authentication required"})
        return False

    def body(self):
        length = int(self.headers.get("Content-Length", "0"))
        if length < 2 or length > 262144:
            raise ValueError("request body has an invalid size")
        return json.loads(self.rfile.read(length))

    def do_GET(self):
        if self.path == "/v1/status":
            if not self.require(self.bearer_authorized):
                return
            state = load_state()
            state["agent"]["active"] = subprocess.run(
                ["systemctl", "is-active", "--quiet", "vm-nico-dpu-agent.service"]).returncode == 0
            machine_id = registered_machine_id()
            if machine_id is not None:
                state["agent"]["machine_id"] = machine_id
            else:
                for name in ("ActiveState", "SubState", "Result", "ExecMainCode",
                             "ExecMainStatus", "NRestarts"):
                    result = subprocess.run(
                        ["systemctl", "show", "vm-nico-dpu-agent.service",
                         f"--property={name}", "--value"],
                        text=True, capture_output=True)
                    state["agent"]["service_" + name.lower()] = result.stdout.strip()
                journal = subprocess.run(
                    ["journalctl", "-u", "vm-nico-dpu-agent.service", "-n", "80",
                     "--no-pager", "--output=cat"], text=True, capture_output=True)
                lines = [line.strip() for line in journal.stdout.splitlines() if line.strip()]
                agent_lines = [line for line in lines
                               if not re.search(
                                   r"\bcontainer (attach|cleanup|died|exited|init|remove|start|stop)\b",
                                   line)
                               and not re.search(
                                   r"vm-nico-dpu-agent\.service: (Consumed|Failed|Scheduled|Start|Stopped)",
                                   line)
                               and "IGNORING SERVER CERT" not in line]
                selected = (agent_lines or lines)[-6:]
                state["agent"]["recent_log"] = "\n".join(
                    line[:180] for line in selected)
            self.respond(200, state)
            return
        if not self.require(self.basic_authorized):
            return
        state = load_state()
        if self.path == "/nvue_v1/system":
            # The real NVUE contract reports this field as "HBN <version>".
            # Agent device naming and compatibility checks intentionally parse
            # that public value, so the simulated boundary must preserve it.
            self.respond(200, {"build": "HBN 3.2.0"})
        elif self.path == "/nvue_v1/?rev=applied&filled=false":
            revision = state.get("applied_revision")
            self.respond(200, {} if revision is None else state["revisions"][revision]["config"])
        elif (match := REVISION_RE.fullmatch(self.path)):
            revision = state["revisions"].get(match.group(1))
            self.respond(404, {"error": "revision not found"}) if revision is None else self.respond(
                200, {"state": revision["state"]})
        else:
            self.respond(404, {"error": "not found"})

    def do_POST(self):
        if self.path == "/v1/enroll":
            if not self.require(self.bearer_authorized):
                return
            try:
                serial = install_enrollment(self.body())
                state = load_state()
                state["agent"] = {"enrolled": True, "discovery_serial": serial}
                save_state(state)
                self.respond(200, state["agent"])
            except (ValueError, KeyError, json.JSONDecodeError, subprocess.CalledProcessError) as error:
                self.respond(400, {"error": str(error)})
            return
        if self.path != "/nvue_v1/revision" or not self.require(self.basic_authorized):
            return
        state = load_state()
        revision = str(state["next_revision"])
        state["next_revision"] += 1
        state["revisions"][revision] = {"state": "pending", "config": {}}
        save_state(state)
        self.respond(200, {revision: {}})

    def do_DELETE(self):
        if not self.require(self.basic_authorized):
            return
        match = re.fullmatch(r"/nvue_v1/\?rev=([A-Za-z0-9_.-]+)", self.path)
        if not match:
            self.respond(404, {"error": "not found"})
            return
        state = load_state()
        revision = state["revisions"].get(match.group(1))
        if revision is None:
            self.respond(404, {"error": "revision not found"})
            return
        revision["config"] = {}
        save_state(state)
        self.respond(200, {})

    def do_PATCH(self):
        if not self.require(self.basic_authorized):
            return
        state = load_state()
        config_match = re.fullmatch(r"/nvue_v1/\?rev=([A-Za-z0-9_.-]+)", self.path)
        revision_match = REVISION_RE.fullmatch(self.path)
        try:
            if config_match:
                revision = state["revisions"].get(config_match.group(1))
                if revision is None:
                    self.respond(404, {"error": "revision not found"})
                    return
                revision["config"] = self.body()
                save_state(state)
                self.respond(200, {})
            elif revision_match:
                revision_id = revision_match.group(1)
                revision = state["revisions"].get(revision_id)
                if revision is None:
                    self.respond(404, {"error": "revision not found"})
                    return
                revision["dataplane"] = apply_dataplane(revision["config"], revision_id)
                revision["state"] = "applied"
                state["applied_revision"] = revision_id
                save_state(state)
                self.respond(200, {"state": "applied"})
            else:
                self.respond(404, {"error": "not found"})
        except (ValueError, KeyError, json.JSONDecodeError) as error:
            self.respond(400, {"error": str(error)})
        except subprocess.CalledProcessError as error:
            self.respond(500, {"error": "OVS reconciliation failed", "detail": error.stderr.strip()})

    def log_message(self, message, *args):
        print(f"{self.client_address[0]} {message % args}", flush=True)


def main():
    for name in ("DPU_BOOTSTRAP_TOKEN", "NVUE_USERNAME", "NVUE_PASSWORD",
                 "DPU_FABRIC_IP", "DPU_FABRIC_PEER_IP", "NICO_CORE_API",
                 "NICO_PXE_URL", "DPU_FABRIC_ADDRESS", "DPU_ADMIN_CIDR",
                 "DPU_ADMIN_GATEWAY"):
        if not os.environ.get(name):
            raise SystemExit(f"{name} is required")
    threading.Thread(target=bootstrap_agent, name="nico-pxe-bootstrap",
                     daemon=True).start()
    state = load_state()
    applied = state.get("applied_revision")
    if applied:
        apply_dataplane(state["revisions"][applied]["config"], applied)
    STATUS_FILE.touch(mode=0o600)
    server = ThreadingHTTPServer(("0.0.0.0", 8765), Handler)
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain("/etc/vm-nico-hbn/tls.crt", "/etc/vm-nico-hbn/tls.key")
    server.socket = context.wrap_socket(server.socket, server_side=True)
    server.serve_forever()


if __name__ == "__main__":
    main()
