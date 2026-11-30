# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Exercise an installed mlx5 RX rule through fresh UDP traffic."""
import selectors
import socket
import sys

mode, address = sys.argv[1:]
if mode == "server":
    selector = selectors.DefaultSelector()
    for port in (39998, 39999):
        sock = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        sock.bind((address, port))
        selector.register(sock, selectors.EVENT_READ)
    while True:
        for key, _ in selector.select():
            data, peer = key.fileobj.recvfrom(4096)
            key.fileobj.sendto(b"steering-ok:" + data, peer)
elif mode == "check":
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        sock.settimeout(2)
        sock.sendto(b"allow", (address, 39998))
        assert sock.recv(4096) == b"steering-ok:allow", "allow rule failed"
        sock.settimeout(1)
        sock.sendto(b"drop", (address, 39999))
        try:
            sock.recv(4096)
        except socket.timeout:
            pass
        else:
            raise AssertionError("mlx5 drop rule did not drop traffic")
    print(f"{address}: mlx5 allow/drop steering behavior preserved")
else:
    raise SystemExit("expected server or check")
