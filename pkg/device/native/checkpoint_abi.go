// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package native

/*
#include <stdint.h>
*/
import "C"

import (
	"context"
	"fmt"
	"unsafe"
)

// VMDeviceCheckpoint controls and transfers a bounded JSON checkpoint. Actions
// are freeze=0, measure/save=1, copy/save=2, load=3, resume=4. A successful
// measure retains the exact snapshot until copied; no Go pointer crosses C.
//
//export VMDeviceCheckpoint
func VMDeviceCheckpoint(handle C.uint64_t, action C.uint32_t, buffer *C.char, length *C.uint32_t, message *C.char, capacity C.uint32_t) C.uint32_t {
	i := instance(handle)
	guard := i.callbackFamily()
	guard.callbackMu.Lock()
	defer guard.callbackMu.Unlock()
	m, ok := i.Model.(*attachedModel)
	var err error
	if !ok {
		err = checkpointError("dispatch", fmt.Errorf("unsupported model"))
	} else {
		switch action {
		case 0:
			err = m.Freeze(context.Background())
		case 1:
			i.checkpointData, err = m.Serialize()
			if err == nil && length != nil {
				size := len(i.checkpointData)
				if size > MaxCheckpointBytes {
					err = checkpointError("serialize", fmt.Errorf("checkpoint exceeds %d bytes", MaxCheckpointBytes))
				} else {
					*length = C.uint32_t(size)
				}
			}
		case 2:
			if length == nil || buffer == nil || i.checkpointData == nil || uint64(*length) != uint64(len(i.checkpointData)) {
				err = checkpointError("copy", fmt.Errorf("checkpoint buffer size differs"))
			} else {
				copy(unsafe.Slice((*byte)(unsafe.Pointer(buffer)), int(*length)), i.checkpointData)
				i.checkpointData = nil
			}
		case 3:
			if length == nil || buffer == nil || uint64(*length) > MaxCheckpointBytes {
				err = checkpointError("load", fmt.Errorf("checkpoint buffer is invalid"))
			} else {
				err = m.Deserialize(unsafe.Slice((*byte)(unsafe.Pointer(buffer)), int(*length)))
			}
		case 4:
			err = m.Resume(context.Background())
		default:
			err = checkpointError("dispatch", fmt.Errorf("unknown action %d", action))
		}
	}
	if err != nil {
		writeMessage(err, message, capacity)
		return 1
	}
	return 0
}
