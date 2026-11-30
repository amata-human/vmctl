#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Measure one stack snapshot and resume its original guest processes on success.

Use the installed vm matching the daemon. Set VM_STACK_SNAPSHOT_PASSWORD or
explicitly choose --insecure. Logs and resource samples remain in --output.
An optional executable health hook runs before capture and after resume.
"""
import argparse
import datetime
import hashlib
import json
import os
import pathlib
import shlex
import shutil
import subprocess
import threading
import time

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('stack')
parser.add_argument('--output', required=True, type=pathlib.Path)
parser.add_argument('--insecure', action='store_true')
parser.add_argument('--health-check', type=pathlib.Path, help='executable hook; nonzero exit aborts the benchmark')
parser.add_argument('--daemon-unit', default='vm-daemon.service')
args = parser.parse_args()
if not args.insecure and not os.environ.get('VM_STACK_SNAPSHOT_PASSWORD'):
    parser.error('set VM_STACK_SNAPSHOT_PASSWORD or explicitly pass --insecure')
os.umask(0o077)
run = args.output.resolve()
run.mkdir(mode=0o700)
output = run / 'checkpoint'

def members():
    doc = json.loads(subprocess.check_output(['vm', 'ps', '-a', '--format', 'json']))
    return [{k:m.get(k) for k in ('id','name','state','disk_path')} | {'pid':(m.get('runtime') or {}).get('pid')} for m in doc['machines'] if m.get('stack')==args.stack]

def health():
    if args.health_check:
        subprocess.run([str(args.health_check.resolve())], check=True, timeout=300)
    return {'hook': str(args.health_check) if args.health_check else None, 'success': True}

before = members()
if not before or any(m['state']!='running' for m in before): raise RuntimeError('expected a nonempty stack with every guest running')
(run/'health-before.json').write_text(json.dumps(health()))
(run/'machines-before.json').write_text(json.dumps(before))
env = os.environ.copy()
with open(shutil.which('vm'), 'rb') as binary:
    binary_sha256 = hashlib.file_digest(binary, 'sha256').hexdigest()
started = time.time()
stop = threading.Event()
def sample():
    with (run/'resources.jsonl').open('w') as f:
        while not stop.is_set():
            record={'time':time.time(),'diskstats':pathlib.Path('/proc/diskstats').read_text(),'meminfo':pathlib.Path('/proc/meminfo').read_text(),'stat':pathlib.Path('/proc/stat').read_text()}
            f.write(json.dumps(record)+'\n'); f.flush()
            stop.wait(5)
thread = threading.Thread(target=sample); thread.start()
try:
    with (run/'capture.log').open('w') as f:
        p = subprocess.run(['vm','stack','snapshot',args.stack,'--output',str(output)] + (['--insecure'] if args.insecure else []), env=env, stdout=f, stderr=subprocess.STDOUT)
finally:
    stop.set(); thread.join()
ended = time.time()
with (run/'journal.log').open('w') as f:
    journal = subprocess.run(['journalctl','--user','-u',args.daemon_unit,'--since',datetime.datetime.fromtimestamp(started).strftime('%Y-%m-%d %H:%M:%S'),'--no-pager','-o','cat'],stdout=f,stderr=subprocess.STDOUT)
if journal.returncode:
    print('Journal collection failed; see journal.log. Capture/resume validation will continue.', flush=True)
result={'stack':args.stack,'exit_code':p.returncode,'started':started,'finished':ended,'duration_seconds':ended-started, 'binary_sha256':binary_sha256, 'journal_exit_code':journal.returncode}
if p.returncode == 0:
    if args.insecure:
        result['bundle_bytes'] = sum(p.stat().st_size for p in output.rglob('*') if p.is_file())
    else:
        result['archive_bytes'] = (output/'snapshot.tar.zst.age').stat().st_size
events = []
for line in (run/'journal.log').read_text().splitlines():
    if 'msg="checkpoint stage"' not in line:
        continue
    fields = dict(token.split('=', 1) for token in shlex.split(line) if '=' in token)
    event_time = datetime.datetime.fromisoformat(fields['time']).timestamp()
    if started <= event_time <= ended and fields.get('machine') in {args.stack, *(m['name'] for m in before)}:
        events.append(fields)
(run/'stages.json').write_text(json.dumps(events, indent=2)+'\n')
(run/'result.json').write_text(json.dumps(result,indent=2)+'\n')
print(json.dumps(result),flush=True)
if p.returncode: raise SystemExit(p.returncode)
for m in members():
    if m['state'] in ('paused','frozen'): subprocess.run(['vm','unpause',m['name']],check=True)
after = members()
(run/'machines-after.json').write_text(json.dumps(after))
if any(m['state']!='running' for m in after) or {m['id']:m['pid'] for m in before}!={m['id']:m['pid'] for m in after}: raise RuntimeError('source PIDs changed')
(run/'health-after.json').write_text(json.dumps(health()))
result['source_resume_verified'] = True
result['health_hook_passed'] = True if args.health_check else None
(run/'result.json').write_text(json.dumps(result,indent=2)+'\n')
print(f'All {len(after)} source processes resumed.',flush=True)
