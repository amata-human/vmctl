// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseCommandAcceptsOnlyBoundConfigMediaCommands(t *testing.T) {
	for _, testCase := range []struct {
		name      string
		arguments []string
		operation mediaOperation
	}{
		{name: "list", arguments: []string{"--connect", "vm:///system", "domblklist", "--details", PowerTargetDomain}, operation: mediaList},
		{name: "attach", arguments: []string{"attach-device", PowerTargetDomain, "/tmp/device.xml", "--persistent"}, operation: mediaAttach},
		{name: "detach", arguments: []string{"detach-disk", PowerTargetDomain, ConfigMediaTarget, "--persistent"}, operation: mediaDetach},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			parsed, err := parseCommand(testCase.arguments)
			if err != nil {
				t.Fatal(err)
			}
			if parsed.media == nil || parsed.media.operation != testCase.operation {
				t.Fatalf("media command = %#v", parsed.media)
			}
		})
	}
}

func TestClientRendersInsertedConfigMediaForBMCMock(t *testing.T) {
	dialer := newSequenceDialer(t, mediaExchange(t, "list", mediaResponse{
		Version: mediaProtocolVersion,
		Media:   mediaDevices(mediaDevice{ID: "media-1", Inserted: true}),
	}))
	client := Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: testMediaSlots(t)}
	output, err := client.Run(t.Context(), []string{"domblklist", "--details", PowerTargetDomain})
	if err != nil {
		t.Fatal(err)
	}
	if output != "Type Device Target Source\nfile cdrom sdc vm-media://media-1\n" {
		t.Fatalf("block list = %q", output)
	}
	dialer.wait()
}

func TestClientAttachesConfigMediaThroughDaemon(t *testing.T) {
	content := "dpf configuration media"
	digest := sha256.Sum256([]byte(content))
	dialer := newSequenceDialer(t,
		mediaExchange(t, "list", mediaResponse{Version: mediaProtocolVersion, Media: mediaDevices()}),
		func(connection net.Conn) error {
			reader := bufio.NewReader(connection)
			header, err := reader.ReadBytes('\n')
			if err != nil {
				return err
			}
			var request mediaRequest
			if err := json.Unmarshal(header, &request); err != nil {
				return err
			}
			if request.Operation != "create" || request.SizeBytes != int64(len(content)) || request.SHA256 != hex.EncodeToString(digest[:]) {
				return errors.New("unexpected create request")
			}
			body := make([]byte, len(content))
			if _, err := io.ReadFull(reader, body); err != nil {
				return err
			}
			if string(body) != content {
				return errors.New("unexpected create body")
			}
			return json.NewEncoder(connection).Encode(mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "media-1"}})
		},
		mediaExchangeWithID(t, "insert", "media-1", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "media-1", Inserted: true}}),
	)
	xmlPath := writeMediaXML(t, ConfigMediaTarget, true)
	client := Client{
		MediaSlotsPath: testMediaSlots(t),
		Dialer:         dialer,
		HTTPClient: httpDoerFunc(func(request *http.Request) (*http.Response, error) {
			if request.URL.String() != "http://registry.test:8080/config.img" {
				return nil, errors.New("unexpected media URL")
			}
			return &http.Response{
				StatusCode:    http.StatusOK,
				Status:        "200 OK",
				ContentLength: int64(len(content)),
				Body:          io.NopCloser(strings.NewReader(content)),
			}, nil
		}),
		Deadline: time.Second,
	}
	if _, err := client.Run(t.Context(), []string{"attach-device", PowerTargetDomain, xmlPath, "--persistent"}); err != nil {
		t.Fatal(err)
	}
	dialer.wait()
}

func TestClientDetachesAndDestroysConfigMediaThroughDaemon(t *testing.T) {
	dialer := newSequenceDialer(t,
		mediaExchange(t, "list", mediaResponse{Version: mediaProtocolVersion, Media: mediaDevices(mediaDevice{ID: "media-1", Inserted: true})}),
		mediaExchangeWithID(t, "eject", "media-1", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "media-1"}}),
		mediaExchangeWithID(t, "destroy", "media-1", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "media-1"}}),
	)
	client := Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: testMediaSlots(t)}
	if _, err := client.Run(t.Context(), []string{"detach-disk", PowerTargetDomain, ConfigMediaTarget, "--persistent"}); err != nil {
		t.Fatal(err)
	}
	dialer.wait()
}

func TestIdenticalMediaRetryRetainsItsBootIdentity(t *testing.T) {
	content := "same installation operation"
	digest := sha256.Sum256([]byte(content))
	dialer := newSequenceDialer(t, mediaExchange(t, "list", mediaResponse{
		Version: 1, Media: mediaDevices(mediaDevice{ID: "original-id", Inserted: true,
			SHA256: hex.EncodeToString(digest[:]), SizeBytes: int64(len(content))}),
	}))
	client := Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: testMediaSlots(t),
		HTTPClient: httpDoerFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, ContentLength: int64(len(content)), Body: io.NopCloser(strings.NewReader(content))}, nil
		}),
	}
	if _, err := client.Run(t.Context(), []string{"attach-device", PowerTargetDomain, writeMediaXML(t, ConfigMediaTarget, true), "--persistent"}); err != nil {
		t.Fatal(err)
	}
	dialer.wait()
}

func TestClientRendersBoundedMediaDaemonRejection(t *testing.T) {
	dialer := newSequenceDialer(t, mediaExchange(t, "list", mediaResponse{
		Version: mediaProtocolVersion,
		Error:   "BMC peer is not authorized to control virtual media",
	}))
	client := Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: testMediaSlots(t)}
	_, err := client.Run(t.Context(), []string{"domblklist", "--details", PowerTargetDomain})
	const want = "BMC virtual media request was rejected\n  daemon response: BMC peer is not authorized to control virtual media"
	if err == nil || err.Error() != want {
		t.Fatalf("Run error = %q, want %q", err, want)
	}
	dialer.wait()
}

func TestClientRejectsUnknownOrWritableMediaXML(t *testing.T) {
	for _, testCase := range []struct {
		name     string
		target   string
		readonly bool
	}{
		{name: "unknown media target", target: "sdz", readonly: true},
		{name: "writable media", target: ConfigMediaTarget, readonly: false},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			client := Client{Dialer: newSequenceDialer(t), Deadline: time.Second, MediaSlotsPath: testMediaSlots(t)}
			_, err := client.Run(t.Context(), []string{"attach-device", PowerTargetDomain, writeMediaXML(t, testCase.target, testCase.readonly), "--persistent"})
			if err == nil || !strings.Contains(err.Error(), "device is not supported") {
				t.Fatalf("Run error = %v", err)
			}
		})
	}
}

func writeMediaXML(t *testing.T, target string, readonly bool) string {
	t.Helper()
	readOnlyElement := ""
	if readonly {
		readOnlyElement = "<readonly/>"
	}
	content := `<disk type="network" device="cdrom"><driver name="qemu" type="raw"/><source protocol="http" name="/config.img"><host name="registry.test" port="8080"/></source><target dev="` + target + `" bus="sata"/>` + readOnlyElement + `<alias name="ua-bmc-mock-vmedia-` + mediaAlias(target) + `"/></disk>`
	path := t.TempDir() + "/device.xml"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func mediaDevices(devices ...mediaDevice) *[]mediaDevice {
	result := append([]mediaDevice{}, devices...)
	return &result
}

func mediaExchange(t *testing.T, operation string, response mediaResponse) func(net.Conn) error {
	t.Helper()
	return func(connection net.Conn) error {
		var request mediaRequest
		if err := json.NewDecoder(connection).Decode(&request); err != nil {
			return err
		}
		if request.Operation != operation {
			return errors.New("unexpected media operation " + request.Operation)
		}
		return json.NewEncoder(connection).Encode(response)
	}
}

func mediaExchangeWithID(t *testing.T, operation, mediaID string, response mediaResponse) func(net.Conn) error {
	t.Helper()
	return func(connection net.Conn) error {
		var request mediaRequest
		if err := json.NewDecoder(connection).Decode(&request); err != nil {
			return err
		}
		if request.Operation != operation || request.MediaID != mediaID {
			return errors.New("unexpected media request")
		}
		return json.NewEncoder(connection).Encode(response)
	}
}

type sequenceDialer struct {
	t        *testing.T
	mu       sync.Mutex
	handlers []func(net.Conn) error
	errors   chan error
	ports    []uint32
	// wantPorts lists the expected port of each connection; empty expects the
	// media port for all of them.
	wantPorts []uint32
}

func newSequenceDialer(t *testing.T, handlers ...func(net.Conn) error) *sequenceDialer {
	t.Helper()
	return &sequenceDialer{t: t, handlers: handlers, errors: make(chan error, len(handlers))}
}

func (d *sequenceDialer) DialContext(_ context.Context, _ uint32, port uint32) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.handlers) == 0 {
		return nil, errors.New("unexpected daemon connection")
	}
	handler := d.handlers[0]
	d.handlers = d.handlers[1:]
	d.ports = append(d.ports, port)
	client, server := net.Pipe()
	go func() {
		err := handler(server)
		d.errors <- errors.Join(err, server.Close())
	}()
	return client, nil
}

func (d *sequenceDialer) wait() {
	d.t.Helper()
	d.mu.Lock()
	remaining := len(d.handlers)
	connections := len(d.ports)
	ports := append([]uint32(nil), d.ports...)
	d.mu.Unlock()
	if remaining != 0 {
		d.t.Fatalf("%d daemon exchanges were not used", remaining)
	}
	for range connections {
		if err := <-d.errors; err != nil {
			d.t.Fatal(err)
		}
	}
	for index, port := range ports {
		want := MediaPort
		if len(d.wantPorts) > 0 {
			want = d.wantPorts[index]
		}
		if port != want {
			d.t.Fatalf("daemon connection %d port = %d, want %d", index, port, want)
		}
	}
}

type httpDoerFunc func(*http.Request) (*http.Response, error)

func (f httpDoerFunc) Do(request *http.Request) (*http.Response, error) {
	return f(request)
}

func testMediaSlots(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "media-slots.json")
}

func mediaAlias(target string) string {
	if serial, ok := mediaTargetSerial[target]; ok {
		return serial
	}
	return configMediaSerial
}
