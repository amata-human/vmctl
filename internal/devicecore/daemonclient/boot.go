// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package daemonclient

import (
	"context"
	"errors"
	"io"
	"slices"

	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/pkg/device"
)

func (p chip) BootMedia(ctx context.Context, media device.BootMedia, source io.Reader) (returnErr error) {
	if !slices.Contains(p.client.powerControl, p.port) {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "device chip power ownership is not declared", Fields: []diagnostic.Field{{Label: "port", Value: p.port}}}
	}
	if source == nil || media.SizeBytes <= 0 || media.SizeBytes > 4<<30 || len(media.SHA256) != 64 {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "device boot media declaration is invalid"}
	}
	c, err := open(ctx, p.client.config, true)
	if err != nil {
		return err
	}
	if err := p.client.addChild(c); err != nil {
		return errors.Join(err, c.Close())
	}
	defer func() {
		returnErr = errors.Join(returnErr, c.Close())
		p.client.childrenMu.Lock()
		delete(p.client.children, c)
		p.client.childrenMu.Unlock()
	}()
	interrupt := deviceipc.Interrupt(ctx, c.conn)
	defer func() { returnErr = errors.Join(returnErr, interrupt(), ctx.Err()) }()
	exchange := func(request deviceipc.Message, expected string) error {
		if err := c.wire.Send(request); err != nil {
			return err
		}
		var response deviceipc.Message
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.done:
			select {
			case response = <-c.replies:
			default:
				return c.err
			}
		case response = <-c.replies:
		}
		if err := response.Error.Err(); err != nil {
			return err
		}
		if response.Method != expected {
			return failure("device daemon returned a mismatched boot response", nil)
		}
		return nil
	}
	if err := exchange(deviceipc.Message{Method: "boot", Port: p.port, Boot: &media}, "boot"); err != nil {
		return err
	}
	buffer := make([]byte, deviceipc.BootChunkBytes)
	remaining := media.SizeBytes
	for remaining > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := io.ReadFull(source, buffer[:min(int64(len(buffer)), remaining)])
		if err != nil {
			return failure("device boot media source was truncated", err)
		}
		if err := exchange(deviceipc.Message{Method: "boot_data", Data: buffer[:n]}, "boot_data"); err != nil {
			return err
		}
		remaining -= int64(n)
	}
	var extra [1]byte
	if n, err := source.Read(extra[:]); n != 0 || err != io.EOF {
		if err == nil {
			err = errors.New("extra source data or missing end of input")
		}
		return failure("device boot media source did not end at its declared size", err)
	}
	return exchange(deviceipc.Message{Method: "boot_commit"}, "boot_done")
}
func (c *Client) addChild(child *Client) error {
	c.childrenMu.Lock()
	defer c.childrenMu.Unlock()
	select {
	case <-c.stopping:
		return failure("device attachment has closed", nil)
	default:
	}
	if c.children == nil {
		c.children = make(map[*Client]struct{})
	}
	c.children[child] = struct{}{}
	return nil
}
