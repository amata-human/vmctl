#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT

"""Run inside a disposable BMC guest: prepare, reboot the guest, then verify.

Uses public fixture credentials only. The account remains changed after the test.
Run as root so the boot record can be stored under /var/lib.
Targets a host BMC with defaults; username updates are not supported upstream.
"""

import argparse
import base64
import json
import os
from pathlib import Path
import ssl
import sys
import time
import urllib.error
import urllib.request


RECORD = Path('/var/lib/vm-bmc-account-persistence-test.json')
BOOT_ID = Path('/proc/sys/kernel/random/boot_id')
OLD = ('root', 'factory_password')
PASSWORD = 'Persistence-test-only-42!'
BASE = 'https://127.0.0.1'
ACCOUNTS = '/redfish/v1/AccountService/Accounts'
SESSIONS = '/redfish/v1/SessionService/Sessions'


def request(path, credentials, payload=None, method=None):
    token = base64.b64encode(':'.join(credentials).encode()).decode()
    req = urllib.request.Request(
        BASE + path,
        data=None if payload is None else json.dumps(payload).encode(),
        headers={'Authorization': 'Basic ' + token, 'Content-Type': 'application/json'},
        method=method or ('GET' if payload is None else 'PATCH'),
    )
    # The simulator uses a self-signed certificate on guest loopback.
    context = ssl._create_unverified_context()
    try:
        with urllib.request.urlopen(req, context=context, timeout=5) as response:
            return response.status, response.read()
    except urllib.error.HTTPError as error:
        with error:
            return error.code, error.read()


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def login_status(credentials):
    status, body = request(SESSIONS, credentials,
                           {'UserName': credentials[0], 'Password': credentials[1]}, 'POST')
    if status == 201:
        session_path = json.loads(body)['@odata.id']
        require(session_path.startswith(SESSIONS + '/'), 'Unexpected session resource path')
        deleted, _ = request(session_path, credentials, method='DELETE')
        require(deleted == 204, f'Test session cleanup failed: HTTP {deleted}')
    return status


def check_account(account_path, credentials):
    # Standalone bmc-mock does not enforce Basic auth on GET. Session creation
    # always validates the stored account credentials, including in that mode.
    status = login_status(credentials)
    require(status == 201, f'Changed credentials rejected by session login: HTTP {status}')
    status, body = request(account_path, credentials)
    require(status == 200, f'Changed credentials rejected: HTTP {status}')
    require(json.loads(body).get('UserName') == credentials[0], 'Account username differs')
    status = login_status(OLD)
    require(status == 401, f'Original credentials were not rejected: HTTP {status}')


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('phase', choices=['prepare', 'verify'])
    args = parser.parse_args()
    if args.phase == 'prepare':
        require(not RECORD.exists(), 'Test record already exists; use a fresh disposable BMC')
        require(login_status(OLD) == 201, 'Expected fresh host BMC credentials')
        status, body = request(ACCOUNTS, OLD)
        require(status == 200, 'Expected a fresh host mock with root:factory_password credentials')
        members = json.loads(body)['Members']
        require(len(members) == 1, 'Expected one factory account in a fresh mock')
        account_path = members[0]['@odata.id']
        require(account_path.startswith(ACCOUNTS + '/'), 'Unexpected account resource path')
        username = OLD[0]
        payload = {'Password': PASSWORD}
        status, _ = request(account_path, OLD, payload)
        require(status in (200, 204), f'Account PATCH failed: HTTP {status}')
        check_account(account_path, (username, PASSWORD))
        deadline = time.monotonic() + 30
        while True:
            snapshot = json.loads(Path('/var/lib/vm-bmc-mock/accounts.json').read_text())
            if any(account['username'] == username and account['password'] == PASSWORD
                   for account in snapshot['accounts']):
                break
            require(time.monotonic() < deadline, 'Updated password was not saved within 30 seconds')
            time.sleep(0.1)
        with RECORD.open('x') as record:
            os.chmod(RECORD, 0o600)
            json.dump({'boot_id': BOOT_ID.read_text().strip(), 'username': username,
                       'account_path': account_path}, record)
            record.flush()
            os.fsync(record.fileno())
        print('Prepared. Reboot this BMC VM, then run the verify phase.')
    else:
        record = json.loads(RECORD.read_text())
        require(BOOT_ID.read_text().strip() != record['boot_id'], 'BMC guest has not rebooted')
        deadline = time.monotonic() + 120
        while True:
            try:
                status, _ = request(record['account_path'], (record['username'], PASSWORD))
                if status in (200, 401, 403):
                    break
                require(time.monotonic() < deadline, f'BMC did not become ready: HTTP {status}')
            except (urllib.error.URLError, TimeoutError, ConnectionError) as error:
                if time.monotonic() >= deadline:
                    raise RuntimeError('BMC did not become reachable after reboot') from error
            time.sleep(1)
        check_account(record['account_path'], (record['username'], PASSWORD))
        print('PASS: changed credentials survived BMC VM reboot; original credentials rejected.')


if __name__ == '__main__':
    try:
        main()
    except (RuntimeError, OSError, ValueError, KeyError) as error:
        print(f'Account persistence regression failed: {error}', file=sys.stderr)
        sys.exit(1)
