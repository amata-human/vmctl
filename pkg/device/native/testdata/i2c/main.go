// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package main

import (
	"github.com/NVIDIA/vmctl/pkg/device/native"
	"log"
	"os"
)

type register struct {
	offset byte
	base   byte
	ended  bool
}

func (r *register) Start(read bool) bool {
	if !read {
		r.offset = 0
		r.ended = false
	}
	return !r.ended
}
func (r *register) Write(offset byte) bool {
	if offset > 7 {
		return false
	}
	r.offset = offset
	return true
}
func (r *register) Read() byte { v := r.base + r.offset; r.offset++; return v }
func (r *register) NACK()      { r.ended = true }
func (r *register) Stop()      { r.ended = true }
func (r *register) I2CReply() (byte, []byte) {
	if !r.ended {
		return 0, nil
	}
	return 0x10, []byte{r.base, r.offset}
}
func setup(s *native.Setup) error {
	value, _ := s.Parameter("value")
	r := &register{}
	if len(value) > 0 {
		r.base = value[0]
	}
	if err := s.I2CTarget(2, 0x50, r); err != nil {
		return err
	}
	return s.Attach()
}
func init() {
	if err := native.RegisterSetup("register", []string{"target"}, setup); err != nil {
		log.Fatal(err)
	}
}
func main() {
	if err := native.WriteDescriptor(os.Stdout); err != nil {
		log.Fatal(err)
	}
}
