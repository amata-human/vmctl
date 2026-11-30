// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"
)

type endpointDialer struct {
	connection net.Conn
	cid, port  uint32
}

func (d *endpointDialer) DialContext(_ context.Context, cid, port uint32) (net.Conn, error) {
	d.cid, d.port = cid, port
	return d.connection, nil
}

func TestClientSelectsExactMediaOverPowerVsock(t *testing.T) {
	for _, operation := range []string{"boot-once-media", "boot-selection"} {
		t.Run(operation, func(t *testing.T) {
			clientConnection, serverConnection := net.Pipe()
			failures := make(chan error, 1)
			go func() {
				var returnErr error
				defer func() { failures <- errors.Join(returnErr, serverConnection.Close()) }()
				var request powerRequest
				if err := json.NewDecoder(serverConnection).Decode(&request); err != nil {
					returnErr = err
					return
				}
				if request.Version != 1 || request.Action != "" || request.BootDevice != "" ||
					operation == "boot-once-media" && (request.Operation != "set_boot_media" || request.MediaID != "exact-id") ||
					operation == "boot-selection" && (request.Operation != "boot_selection" || request.MediaID != "") {
					returnErr = &unexpectedRequestError{request: request}
					return
				}
				returnErr = json.NewEncoder(serverConnection).Encode(powerResponse{Version: 1,
					Selection: &BootSelection{Pending: BootSource{Device: "media", MediaID: "exact-id"}}})
			}()
			arguments := []string{operation, PowerTargetDomain}
			if operation == "boot-once-media" {
				arguments = append(arguments, "exact-id")
			}
			dialer := &endpointDialer{connection: clientConnection}
			output, err := (Client{Dialer: dialer, Deadline: time.Second}).Run(t.Context(), arguments)
			if err != nil {
				t.Fatal(err)
			}
			if err := <-failures; err != nil {
				t.Fatal(err)
			}
			if dialer.cid != 2 || dialer.port != 4051 || output != "{\"pending\":{\"boot_device\":\"media\",\"media_id\":\"exact-id\"}}\n" {
				t.Fatalf("endpoint=%d:%d output=%q", dialer.cid, dialer.port, output)
			}
		})
	}
}

func TestClientRejectsMissingOrMismatchedMediaAcknowledgement(t *testing.T) {
	for _, response := range []powerResponse{
		{}, {BootDevice: "disk"},
		{Version: 2, Selection: &BootSelection{Pending: BootSource{Device: "media", MediaID: "exact-id"}}},
		{Version: 1, Selection: &BootSelection{Pending: BootSource{Device: "media", MediaID: "other-id"}}},
		{Version: 1, Selection: &BootSelection{Pending: BootSource{Device: "cdrom", MediaID: "exact-id"}}},
	} {
		err := validateBootSelectionResponse(powerRequest{Version: 1, Operation: "set_boot_media", MediaID: "exact-id"}, response)
		if err == nil || err.Error() != "BMC boot selection response is invalid or unsupported" {
			t.Fatalf("error = %v", err)
		}
	}
}
