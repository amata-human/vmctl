#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Keep concurrent verified NVMe writes and volatile process state alive."""
import hashlib
import json
import mmap
import os
from pathlib import Path
import socket
import subprocess
import sys
import threading
import time

SOCKET = '/run/vmctl-nvme-checkpoint.sock'
PROOF = Path('/dev/shm/vmctl-nvme-checkpoint-proof')
SENTINEL = Path('/var/tmp/vmctl-nvme-checkpoint-sentinel')


def root_device():
    source = subprocess.check_output(['findmnt', '-n', '-o', 'SOURCE', '/'], text=True).strip()
    if not source.startswith('/dev/nvme'):
        raise RuntimeError('root filesystem is not on NVMe: ' + source)
    return source


def serve():
    identity = {'nonce': os.urandom(16).hex(), 'pid': os.getpid(),
                'start_ticks': Path('/proc/self/stat').read_text().split()[21],
                'boot_id': Path('/proc/sys/kernel/random/boot_id').read_text().strip(),
                'root': root_device()}
    PROOF.write_text(identity['nonce'])
    sentinel = os.urandom(4096)
    with SENTINEL.open('wb') as output:
        output.write(sentinel)
        output.flush()
        os.fsync(output.fileno())
    identity['disk_sha256'] = hashlib.sha256(sentinel).hexdigest()
    directory = Path('/var/tmp/vmctl-nvme-checkpoint')
    directory.mkdir()
    counters, errors = [0, 0], []

    def writer(index):
        try:
            pattern = hashlib.shake_256((identity['nonce'] + str(index)).encode()).digest(4088)
            with (directory / ('io-' + str(index))).open('w+b', buffering=0) as target:
                for sequence in range(1, 2**63):
                    record = sequence.to_bytes(8, 'big') + pattern
                    offset = (sequence % 64) * len(record)
                    if os.pwrite(target.fileno(), record, offset) != len(record):
                        raise RuntimeError('short NVMe write')
                    os.fdatasync(target.fileno())
                    if os.pread(target.fileno(), len(record), offset) != record:
                        raise RuntimeError('NVMe readback differs')
                    counters[index] = sequence
        except Exception as error:
            errors.append(str(error))

    for index in range(2):
        threading.Thread(target=writer, args=(index,), daemon=True).start()
    with socket.socket(socket.AF_UNIX) as server:
        server.bind(SOCKET)
        server.listen(4)
        while True:
            connection, _ = server.accept()
            with connection:
                connection.sendall(json.dumps({**identity, 'counters': counters[:],
                                               'errors': errors[:]}).encode())


def status():
    with socket.socket(socket.AF_UNIX) as client:
        client.settimeout(5)
        client.connect(SOCKET)
        data = bytearray()
        while chunk := client.recv(4096):
            data.extend(chunk)
    result = json.loads(data)
    if result['errors']:
        raise RuntimeError('NVMe worker failed: ' + '; '.join(result['errors']))
    if PROOF.read_text() != result['nonce'] or root_device() != result['root']:
        raise RuntimeError('volatile marker or root device changed')
    # Bypass restored page cache: verify data persisted before capture.
    fd = os.open(SENTINEL, os.O_RDONLY | os.O_DIRECT)
    try:
        with mmap.mmap(-1, 4096) as buffer:
            if os.preadv(fd, [buffer], 0) != len(buffer):
                raise RuntimeError('short persisted sentinel read')
            if hashlib.sha256(buffer).hexdigest() != result['disk_sha256']:
                raise RuntimeError('persisted disk sentinel changed')
    finally:
        os.close(fd)
    return result


def main():
    if sys.argv[1] == 'serve':
        serve()
        return
    expected = json.loads(sys.argv[2]) if len(sys.argv) == 3 else None
    initial = status()
    baseline = initial['counters']
    if expected:
        baseline = [max(a, b) for a, b in zip(baseline, expected['counters'], strict=True)]
    deadline = time.monotonic() + 20
    while True:
        result = status()
        if expected:
            for key in ('nonce', 'pid', 'start_ticks', 'boot_id', 'root', 'disk_sha256'):
                if result[key] != expected[key]:
                    raise RuntimeError('restored process identity differs: ' + key)
        if all(after > before for before, after in zip(baseline, result['counters'], strict=True)):
            print(json.dumps(result))
            return
        if time.monotonic() >= deadline:
            raise RuntimeError('NVMe writes stopped progressing')
        time.sleep(0.1)


if __name__ == '__main__':
    try:
        main()
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.CalledProcessError) as error:
        print('NVMe checkpoint verification failed: ' + str(error), file=sys.stderr)
        sys.exit(1)
