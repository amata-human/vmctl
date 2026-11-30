#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Authenticated lab workload probe controlled by the NICo tower."""

import hmac
import ipaddress
import json
import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import subprocess


class Handler(BaseHTTPRequestHandler):
    def respond(self, status, body):
        encoded = json.dumps(body, sort_keys=True).encode() + b"\n"
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        self.end_headers()
        self.wfile.write(encoded)

    def do_POST(self):
        if self.path != "/v1/ping":
            self.respond(404, {"error": "not found"})
            return
        expected = f'Bearer {os.environ["ENDPOINT_PROBE_TOKEN"]}'
        if not hmac.compare_digest(self.headers.get("Authorization", ""), expected):
            self.respond(401, {"error": "authentication required"})
            return
        try:
            length = int(self.headers.get("Content-Length", "0"))
            if length < 2 or length > 1024:
                raise ValueError("invalid body size")
            target = str(ipaddress.ip_address(json.loads(self.rfile.read(length))["target"]))
            result = subprocess.run(
                ["ping", "-I", os.environ.get("ENDPOINT_INTERFACE", "dataplane0"),
                 "-c", "2", "-W", "2", target], text=True, capture_output=True)
            self.respond(200 if result.returncode == 0 else 422,
                         {"target": target, "success": result.returncode == 0,
                          "output": result.stdout[-4096:]})
        except (ValueError, KeyError, json.JSONDecodeError) as error:
            self.respond(400, {"error": str(error)})

    def log_message(self, message, *args):
        return


ThreadingHTTPServer(("0.0.0.0", 9080), Handler).serve_forever()
