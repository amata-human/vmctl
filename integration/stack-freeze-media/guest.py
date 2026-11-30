# SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
# SPDX-License-Identifier: MIT
import hashlib,json,pathlib,sys
mode=sys.argv[1]
proof=pathlib.Path('/dev/shm/checkpoint-media-proof.json')
boot=pathlib.Path('/proc/sys/kernel/random/boot_id').read_text()
if mode=='program':
    bmc,target=sys.argv[2:]
    state={'boot_id':boot,'media':[]}
    for slot in range(2):
        identity=bmc+'\0'+target+('' if slot==0 else '\0'+str(slot))
        serial=hashlib.sha256(identity.encode()).hexdigest()[:20]
        state['media'].append({'serial':serial,'slot':slot})
else:
    state=json.loads(proof.read_text())
    assert state['boot_id']==boot,'guest cold booted'
for item in state['media']:
    device=pathlib.Path('/dev/disk/by-id/virtio-'+item['serial'])
    expected=('checkpoint-media-slot-'+str(item['slot'])).encode().ljust(4096,b'0')
    with device.open('rb') as source:assert source.read(4096)==expected,'media bytes changed'
    assert (pathlib.Path('/sys/class/block')/device.resolve().name/'ro').read_text().strip()=='1','media became writable'
if mode=='program':proof.write_text(json.dumps(state))
print('PASS: boot ID, RAM proof, both media slot identities, contents and read-only access')
