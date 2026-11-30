// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package installermedia

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestRawDiskUsesDirectIO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "target")
	// Exercise a final sector-sized write as well as a whole copy buffer.
	want := bytes.Repeat([]byte{0x39}, 1024*1024+512)
	if err := os.WriteFile(path, make([]byte, len(want)), 0o600); err != nil {
		t.Fatal(err)
	}
	disk, err := openRawDisk(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := disk.Close(); err != nil {
			t.Error(err)
		}
	})
	flags, err := unix.FcntlInt(disk.Fd(), unix.F_GETFL, 0)
	if err != nil {
		t.Fatal(err)
	}
	if flags&unix.O_DIRECT == 0 {
		t.Fatal("raw disk is using buffered I/O")
	}
	if err := copyRaw(context.Background(), disk, bytes.NewReader(want), int64(len(want)), func() {}); err != nil {
		t.Fatal(err)
	}
	if err := disk.Sync(); err != nil {
		t.Fatal(err)
	}
	if _, err := disk.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	if err := copyRaw(context.Background(), &got, disk, int64(len(want)), func() {}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Bytes(), want) {
		t.Fatal("direct readback differs")
	}
}
