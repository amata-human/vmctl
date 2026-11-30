// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package probe

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net"
	"testing"
)

func TestAgentCallAcceptsQEMUDelimitedResponse(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	t.Cleanup(func() {
		if err := clientConn.Close(); err != nil {
			t.Error(err)
		}
		if err := serverConn.Close(); err != nil {
			t.Error(err)
		}
	})
	serverErr := make(chan error, 1)
	go func() {
		if _, err := bufio.NewReader(serverConn).ReadBytes('\n'); err != nil {
			serverErr <- err
			return
		}
		response, err := json.Marshal(map[string]any{"return": 7})
		if err == nil {
			_, err = serverConn.Write(append(append([]byte{0xff}, response...), '\n'))
		}
		serverErr <- err
	}()

	client := agentClient{conn: clientConn, reader: bufio.NewReader(clientConn)}
	var result int
	if err := client.call("guest-test", nil, &result); err != nil {
		t.Fatalf("call() error = %v", err)
	}
	if result != 7 {
		t.Fatalf("call() result = %d, want 7", result)
	}
	if err := <-serverErr; err != nil {
		t.Fatal(fmt.Errorf("serve agent response: %w", err))
	}
}
