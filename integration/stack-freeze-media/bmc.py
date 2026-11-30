# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Exercise the daemon's authenticated BMC media protocol from its bound guest."""
import hashlib
import json
import socket
import sys


def request(operation, payload=b'', **fields):
    message = dict(version=1, operation=operation, **fields)
    with socket.socket(socket.AF_VSOCK, socket.SOCK_STREAM) as connection:
        connection.settimeout(30)
        connection.connect((2, 4052))
        connection.sendall(json.dumps(message).encode() + b'\n' + payload)
        with connection.makefile('rb') as stream:
            response = json.loads(stream.readline(16385))
    assert response['version'] == 1, response
    assert not response.get('error'), response
    return response


if sys.argv[1] == 'program':
    for slot in range(3):
        payload = ('checkpoint-media-slot-' + str(slot)).encode().ljust(4096, b'0')
        response = request('create', payload, size_bytes=len(payload),
                           sha256=hashlib.sha256(payload).hexdigest())
        if slot < 2:
            request('insert', media_id=response['device']['id'])
elif sys.argv[1] in ('reverse', 'original'):
    media = [v for v in request('list')['media'] if v['inserted']]
    assert len(media) == 2, media
    by_hash = {v['sha256']: v['id'] for v in media}
    for item in media:
        request('eject', media_id=item['id'])
    order = (1, 0) if sys.argv[1] == 'reverse' else (0, 1)
    for slot in order:
        payload = ('checkpoint-media-slot-' + str(slot)).encode().ljust(4096, b'0')
        request('insert', media_id=by_hash[hashlib.sha256(payload).hexdigest()])
print(json.dumps(request('list')['media'], sort_keys=True))
