#!/usr/bin/env python3
# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
"""Boot the library BMC directly, without a registry or any network interfaces."""
import argparse
import json
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import tempfile
import time

PREFIX = 'library-bmc-standalone-'


def command(argv, **kwargs):
    return subprocess.run(argv, check=True, timeout=kwargs.pop('timeout', 90), **kwargs)


def retry(action, label, seconds=300):
    deadline = time.monotonic() + seconds
    while True:
        try:
            return action()
        except (subprocess.SubprocessError, OSError, RuntimeError, ValueError) as error:
            if time.monotonic() >= deadline:
                raise RuntimeError(label + ' timed out') from error
            print('Waiting for ' + label, flush=True)
            time.sleep(10)


def shell(name, script):
    return command(['vm', 'shell', PREFIX + name, '--', 'sudo', 'python3', '-'],
                   input=script, text=True, capture_output=True).stdout


def probe(name, action=None):
    # Public simulator factory credentials; no hardware-backed secret access.
    script = 'role = ' + repr(name) + '\naction = ' + repr(action) + '\n' + '''import base64,json,ssl,urllib.request,subprocess
from pathlib import Path
expected=Path('/etc/vm/bmc-image-id').read_text().strip()
image=subprocess.run(['podman','inspect','vm-bmc-mock','--format','{{.Image}}'],check=True,capture_output=True,text=True).stdout.strip()
assert image.removeprefix('sha256:') == expected.removeprefix('sha256:'), 'unexpected application image'
credentials=b'root:0penBmc' if role=='dpu' else b'root:factory_password'
headers={'Authorization':'Basic '+base64.b64encode(credentials).decode()}
def request(path,payload=None):
 data=None if payload is None else json.dumps(payload).encode()
 req=urllib.request.Request('https://127.0.0.1'+path,data=data,headers={**headers,'Content-Type':'application/json'})
 with urllib.request.urlopen(req,context=ssl._create_unverified_context(),timeout=20) as response:
  body=response.read()
  return json.loads(body) if body else {}
root=request('/redfish/v1/')
assert root.get('RedfishVersion'), 'missing Redfish service identity'
systems=request('/redfish/v1/Systems')
members=systems['Members']
assert len(members)==1, 'expected one target'
path=members[0]['@odata.id']
if action:
 request(path+'/Actions/ComputerSystem.Reset',{'ResetType':action})
else:
 system=request(path)
 assert system.get('SerialNumber'), 'missing hardware identity'
 print(json.dumps({'Id':system['Id'],'PowerState':system.get('PowerState')}))
'''
    return shell(name, script)


def unbound_rejected():
    shell('unbound', """import subprocess
state=subprocess.run(['systemctl','show','vm-bmc-mock.service','-p','ExecMainStatus','--value'],check=True,capture_output=True,text=True).stdout.strip()
assert state=='1', 'expected startup refusal without a target'
logs=subprocess.run(['journalctl','-u','vm-bmc-mock.service','-n','50','--no-pager','-o','cat'],check=True,capture_output=True,text=True).stdout
assert 'BMC power request was rejected' in logs, 'expected explicit target authorization rejection'
""")


def verify_states(expected):
    result=command(['vm','ps','-a','--format','json'],capture_output=True,text=True)
    states={m['name']:m['state'] for m in json.loads(result.stdout)['machines']}
    if any(states.get(PREFIX+k)!=v for k,v in expected.items()):
        raise RuntimeError('target state or isolation mismatch')


def stack_text(image, arch):
    root_image='library/ubuntu-26.04-'+arch+':latest'
    architecture='aarch64' if arch=='arm64' else 'x86_64'
    firmware='    firmware: /usr/share/qemu-efi-aarch64/QEMU_EFI.fd\n' if arch=='arm64' else ''
    text="version: '0.6'\nname: library-bmc-standalone-test\nvms:\n"
    for name in ('host-target','dpu-target','host','dpu','unbound'):
        target=name.endswith('-target')
        text+=f'  {PREFIX}{name}:\n    image: {root_image if target else image}\n    arch: {architecture}\n    accelerator: kvm\n    cpu_model: host\n    cpus: 1\n    memory_mib: {512 if target else 1024}\n'+firmware+'    nics: []\n    allow_egress: false\n    wait_ready: false\n'
        if name in ('host','dpu'):
            text+=f'    power_target: {PREFIX}{name}-target\n'
        if name=='dpu':
            text+='    env:\n      BMC_MACHINE_ROLE: {value: dpu}\n      BMC_HARDWARE_PROFILE: {value: hpe_proliant_dl380a_gen11}\n      BMC_DPU_COUNT: {value: "1"}\n      BMC_INSTANCE_INDEX: {value: "2"}\n'
    return text


def main():
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--arch',choices=('arm64','amd64'),default='arm64')
    parser.add_argument('--image')
    args=parser.parse_args()
    image=args.image or 'library/bmc-'+args.arch+':latest'
    if not re.fullmatch(r'[A-Za-z0-9_./:@-]+',image):
        raise ValueError('Invalid image reference')
    client=Path(shutil.which('vm')).resolve()
    pid=command(['systemctl','--user','show','vm-daemon.service','-p','MainPID','--value'],capture_output=True,text=True).stdout.strip()
    if pid=='0' or Path('/proc/'+pid+'/exe').resolve()!=client:
        raise RuntimeError('Installed client does not match the running daemon')
    command(['cmp','--silent',str(client),'/proc/'+pid+'/exe'])
    with tempfile.TemporaryDirectory(prefix='bmc-standalone-') as directory:
        path=Path(directory)/'vm.yaml';path.write_text(stack_text(image,args.arch))
        stack=['vm','stack','-f',str(path)]
        command(stack+['validate'])
        if len(command(stack+['ps'],capture_output=True,text=True).stdout.strip().splitlines())>1:
            raise RuntimeError('Refusing to adopt existing standalone-test VMs')
        try:
            command(stack+['up'],timeout=600)
            retry(unbound_rejected,'refusal without an authorized power target')
            print('PASS unbound BMC: startup refused without target authorization',flush=True)
            expected={'host-target':'running','dpu-target':'running'}
            for role in ('host','dpu'):
                retry(lambda:probe(role),role+' Redfish')
                probe(role,'ForceOff');expected[role+'-target']='stopped'
                retry(lambda:verify_states(expected),role+' isolated ForceOff',180)
                if json.loads(probe(role)).get('PowerState')!='Off':
                    raise RuntimeError('Redfish did not report actual target Off')
                probe(role,'On');expected[role+'-target']='running'
                retry(lambda:verify_states(expected),role+' isolated On',180)
                print('PASS '+role+': offline cached image, Redfish and isolated target power',flush=True)
        finally:
            command(stack+['down','--force'],timeout=600)


if __name__=='__main__':
    signal.signal(signal.SIGTERM,lambda *_:sys.exit(143))
    main()
