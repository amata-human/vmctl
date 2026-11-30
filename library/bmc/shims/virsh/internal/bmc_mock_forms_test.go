// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/xml"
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

// The command forms bmc-mock's libvirt backend sends (infra-controller
// crates/bmc-mock/src/libvirt/commands.rs) and the device XML it pipes on
// stdin (device_xml.rs). A BMC that rejects one of them does not start.
// Ported from vmctl-library #48 onto the dual-media shim (vmctl #303): sdb
// (Cd) and sdc (ConfigCd) each hold one medium.

const (
	formsEmptyConfigCD = `<disk type="file" device="cdrom"><driver name="qemu" type="raw"/><target dev="sdc" bus="sata"/><alias name="ua-bmc-mock-vmedia-ConfigCd"/></disk>`
	formsEmptyOSCD     = `<disk type="file" device="cdrom"><driver name="qemu" type="raw"/><target dev="sdb" bus="sata"/><alias name="ua-bmc-mock-vmedia-Cd"/></disk>`
	formsInsertedCD    = `<disk type="network" device="cdrom"><driver name="qemu" type="raw"/><source protocol="http" name="/config.img"><host name="registry.test" port="8080"/></source><target dev="sdc" bus="sata"/><readonly/><alias name="ua-bmc-mock-vmedia-ConfigCd"/></disk>`
	formsWritableCD    = `<disk type="network" device="cdrom"><driver name="qemu" type="raw"/><source protocol="http" name="/config.img"><host name="registry.test" port="8080"/></source><target dev="sdc" bus="sata"/><alias name="ua-bmc-mock-vmedia-ConfigCd"/></disk>`
	formsInsertedOSCD  = `<disk type="network" device="cdrom"><driver name="qemu" type="raw"/><source protocol="http" name="/os.iso"><host name="registry.test" port="8080"/></source><target dev="sdb" bus="sata"/><readonly/><alias name="ua-bmc-mock-vmedia-Cd"/></disk>`
	formsFileCD        = `<disk type="file" device="cdrom"><driver name="qemu" type="raw"/><source file="/tmp/config.iso"/><target dev="sdc" bus="sata"/><alias name="ua-bmc-mock-vmedia-ConfigCd"/></disk>`
	formsForeignCD     = `<disk type="file" device="cdrom"><driver name="qemu" type="raw"/><target dev="sdc" bus="sata"/><alias name="ua-foreign"/></disk>`
)

func formsXMLFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "device.xml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// formsDialer serves one scripted daemon exchange per connection, in order.
type formsDialer struct {
	t         *testing.T
	mu        sync.Mutex
	exchanges []func(net.Conn) error
	done      sync.WaitGroup
}

func newFormsDialer(t *testing.T, exchanges ...func(net.Conn) error) *formsDialer {
	return &formsDialer{t: t, exchanges: exchanges}
}

func (d *formsDialer) DialContext(context.Context, uint32, uint32) (net.Conn, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.exchanges) == 0 {
		return nil, errors.New("unexpected daemon connection")
	}
	exchange := d.exchanges[0]
	d.exchanges = d.exchanges[1:]
	client, server := net.Pipe()
	d.done.Add(1)
	go func() {
		defer d.done.Done()
		defer server.Close()
		if err := exchange(server); err != nil {
			d.t.Errorf("daemon exchange: %v", err)
		}
	}()
	return client, nil
}

func (d *formsDialer) finish() {
	d.t.Helper()
	d.done.Wait()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.exchanges) != 0 {
		d.t.Fatalf("%d daemon exchanges did not run", len(d.exchanges))
	}
}

func formsMediaExchange(operation, mediaID string, response mediaResponse) func(net.Conn) error {
	return func(connection net.Conn) error {
		header, err := bufio.NewReader(connection).ReadBytes('\n')
		if err != nil {
			return err
		}
		var request mediaRequest
		if err := json.Unmarshal(header, &request); err != nil {
			return err
		}
		if request.Operation != operation || request.MediaID != mediaID {
			return errors.New("unexpected media request " + request.Operation + " " + request.MediaID)
		}
		response.Version = mediaProtocolVersion
		return json.NewEncoder(connection).Encode(response)
	}
}

func formsMediaCreate(content string, id string) func(net.Conn) error {
	return func(connection net.Conn) error {
		reader := bufio.NewReader(connection)
		header, err := reader.ReadBytes('\n')
		if err != nil {
			return err
		}
		var request mediaRequest
		if err := json.Unmarshal(header, &request); err != nil {
			return err
		}
		if request.Operation != "create" || request.SizeBytes != int64(len(content)) {
			return errors.New("unexpected create request")
		}
		if _, err := io.CopyN(io.Discard, reader, request.SizeBytes); err != nil {
			return err
		}
		return json.NewEncoder(connection).Encode(mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: id}})
	}
}

func formsBootDeviceExchange(bootDevice string) func(net.Conn) error {
	return func(connection net.Conn) error {
		var request powerRequest
		if err := json.NewDecoder(connection).Decode(&request); err != nil {
			return err
		}
		if request.Operation != "boot_device" {
			return errors.New("unexpected power request " + request.Operation)
		}
		return json.NewEncoder(connection).Encode(powerResponse{BootDevice: bootDevice})
	}
}

type formsHTTP func(*http.Request) (*http.Response, error)

func (f formsHTTP) Do(request *http.Request) (*http.Response, error) { return f(request) }

func formsMediaServer(t *testing.T, content string) HTTPDoer {
	return formsMediaServerAt(t, "http://registry.test:8080/config.img", content)
}

func formsMediaServerAt(t *testing.T, want, content string) HTTPDoer {
	return formsHTTP(func(request *http.Request) (*http.Response, error) {
		if request.URL.String() != want {
			t.Errorf("media URL = %s", request.URL)
			return nil, errors.New("unexpected media URL")
		}
		return &http.Response{StatusCode: http.StatusOK, Status: "200 OK", ContentLength: int64(len(content)), Body: io.NopCloser(strings.NewReader(content))}, nil
	})
}

func TestParseCommandAcceptsBMCMockCommandForms(t *testing.T) {
	path := "/dev/stdin"
	for _, testCase := range []struct {
		name      string
		arguments []string
		media     mediaOperation
		renderXML bool
	}{
		{name: "dumpxml persistent", arguments: []string{"--connect", "vm:///system", "dumpxml", "--inactive", PowerTargetDomain}, renderXML: true},
		{name: "dumpxml live", arguments: []string{"--connect", "vm:///system", "dumpxml", PowerTargetDomain}, renderXML: true},
		{name: "update persistent", arguments: []string{"update-device", PowerTargetDomain, path, "--config"}, media: mediaUpdate},
		{name: "update live", arguments: []string{"update-device", PowerTargetDomain, path, "--live"}, media: mediaUpdate},
		{name: "update both", arguments: []string{"update-device", PowerTargetDomain, path, "--live", "--config"}, media: mediaUpdate},
		{name: "attach persistent", arguments: []string{"attach-device", PowerTargetDomain, path, "--config"}, media: mediaAttachEmpty},
		{name: "attach live", arguments: []string{"attach-device", PowerTargetDomain, path, "--live"}, media: mediaAttachEmpty},
		{name: "attach both", arguments: []string{"attach-device", PowerTargetDomain, path, "--live", "--config"}, media: mediaAttachEmpty},
		{name: "legacy attach", arguments: []string{"attach-device", PowerTargetDomain, path, "--persistent"}, media: mediaAttach},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			parsed, err := parseCommand(testCase.arguments)
			if err != nil {
				t.Fatal(err)
			}
			if parsed.renderXML != testCase.renderXML {
				t.Fatalf("renderXML = %v", parsed.renderXML)
			}
			if testCase.media == 0 {
				if parsed.media != nil {
					t.Fatalf("media command = %#v", parsed.media)
				}
				return
			}
			if parsed.media == nil || parsed.media.operation != testCase.media || parsed.media.deviceXML != path {
				t.Fatalf("media command = %#v", parsed.media)
			}
		})
	}
}

func TestParseCommandRejectsOtherDeviceCommandForms(t *testing.T) {
	for _, arguments := range [][]string{
		{"dumpxml", "other-domain"},
		{"dumpxml", "--inactive", "other-domain"},
		{"dumpxml", "--security-info", PowerTargetDomain},
		{"dumpxml", "--inactive", PowerTargetDomain, "extra"},
		{"update-device", PowerTargetDomain, "/dev/stdin"},
		{"update-device", PowerTargetDomain, "/dev/stdin", "--persistent"},
		{"update-device", PowerTargetDomain, "/dev/stdin", "--config", "--live"},
		{"update-device", PowerTargetDomain, "/dev/stdin", "--live", "--config", "--force"},
		{"update-device", "other-domain", "/dev/stdin", "--config"},
		{"update-device", PowerTargetDomain, " ", "--config"},
		{"attach-device", PowerTargetDomain, "/dev/stdin"},
		{"attach-device", PowerTargetDomain, "/dev/stdin", "--current"},
		{"attach-device", "other-domain", "/dev/stdin", "--live"},
		{"detach-device", PowerTargetDomain, "/dev/stdin", "--config"},
	} {
		if _, err := parseCommand(arguments); err == nil {
			t.Errorf("parseCommand(%q) succeeded", arguments)
		}
	}
}

// bmc-mock looks for its CD-ROM drives in both definitions at startup and
// attaches any it does not find. The shim renders them, so it never must.
func TestDumpXMLRendersBMCMockOwnedDrivesInBothDefinitions(t *testing.T) {
	for _, arguments := range [][]string{
		{"--connect", "vm:///system", "dumpxml", "--inactive", PowerTargetDomain},
		{"--connect", "vm:///system", "dumpxml", PowerTargetDomain},
	} {
		dialer := newFormsDialer(t, formsBootDeviceExchange("network"))
		output, err := (Client{Dialer: dialer, Deadline: time.Second}).Run(t.Context(), arguments)
		if err != nil {
			t.Fatal(err)
		}
		dialer.finish()
		var domain struct {
			OS struct {
				Boot []struct {
					Device string `xml:"dev,attr"`
				} `xml:"boot"`
			} `xml:"os"`
			Disks []struct {
				Device string `xml:"device,attr"`
				Target struct {
					Device string `xml:"dev,attr"`
					Bus    string `xml:"bus,attr"`
				} `xml:"target"`
				Alias struct {
					Name string `xml:"name,attr"`
				} `xml:"alias"`
			} `xml:"devices>disk"`
		}
		if err := xml.Unmarshal([]byte(output), &domain); err != nil {
			t.Fatalf("%q: %v", output, err)
		}
		if len(domain.OS.Boot) != 2 || domain.OS.Boot[0].Device != "network" {
			t.Fatalf("boot order = %#v", domain.OS.Boot)
		}
		drives := map[string]string{}
		for _, disk := range domain.Disks {
			if disk.Device != "cdrom" || disk.Target.Bus != "sata" {
				t.Fatalf("disk = %#v", disk)
			}
			drives[disk.Target.Device] = disk.Alias.Name
		}
		if len(drives) != 2 || drives["sdc"] != "ua-bmc-mock-vmedia-ConfigCd" || drives["sdb"] != "ua-bmc-mock-vmedia-Cd" {
			t.Fatalf("drives = %v", drives)
		}
	}
}

// bmc-mock's boot-order change reads the saved definition, replaces the boot
// elements and defines the result, so the rendered drives come back to define.
func TestDefineAcceptsRenderedDomainWithDrives(t *testing.T) {
	rendered, err := renderDomainXML("disk")
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(rendered, `<boot dev="hd"/>`, `<boot dev="network"/><boot dev="hd"/>`, 1)
	bootDevice, err := bootDeviceFromDomainXML(formsXMLFile(t, edited))
	if err != nil {
		t.Fatal(err)
	}
	if bootDevice != "network" {
		t.Fatalf("boot device = %q", bootDevice)
	}
}

func TestUpdateDeviceInsertsConfigMediaThroughDaemon(t *testing.T) {
	content := "dpf configuration media"
	for _, device := range []string{formsInsertedCD, formsWritableCD} {
		for _, flags := range [][]string{{"--config"}, {"--live", "--config"}} {
			dialer := newFormsDialer(t,
				formsMediaExchange("list", "", mediaResponse{Media: &[]mediaDevice{}}),
				formsMediaCreate(content, "media-1"),
				formsMediaExchange("insert", "media-1", mediaResponse{Device: &mediaDevice{ID: "media-1", Inserted: true}}),
			)
			client := Client{Dialer: dialer, HTTPClient: formsMediaServer(t, content), Deadline: time.Second, MediaSlotsPath: formsSlotsPath(t)}
			arguments := append([]string{"--connect", "vm:///system", "update-device", PowerTargetDomain, formsXMLFile(t, device)}, flags...)
			if _, err := client.Run(t.Context(), arguments); err != nil {
				t.Fatal(err)
			}
			dialer.finish()
		}
	}
}

func TestUpdateDeviceWithEmptyConfigCDEjectsThroughDaemon(t *testing.T) {
	dialer := newFormsDialer(t,
		formsMediaExchange("list", "", mediaResponse{Media: &[]mediaDevice{{ID: "media-1", Inserted: true}}}),
		formsMediaExchange("eject", "media-1", mediaResponse{Device: &mediaDevice{ID: "media-1"}}),
		formsMediaExchange("destroy", "media-1", mediaResponse{Device: &mediaDevice{ID: "media-1"}}),
	)
	client := Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: formsSlotsPath(t)}
	if _, err := client.Run(t.Context(), []string{"update-device", PowerTargetDomain, formsXMLFile(t, formsEmptyConfigCD), "--live", "--config"}); err != nil {
		t.Fatal(err)
	}
	dialer.finish()
}

func formsSlotsPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "media-slots.json")
}

// The OS CD holds its own medium: update-device inserts it into sdb and
// records it there, leaving the configuration CD's medium in place.
func TestUpdateDeviceInsertsOSMediaThroughDaemon(t *testing.T) {
	content := "host operating system media"
	slotsPath := formsSlotsPath(t)
	if err := (mediaSlots{ConfigMediaTarget: "media-1"}).save(slotsPath); err != nil {
		t.Fatal(err)
	}
	dialer := newFormsDialer(t,
		formsMediaExchange("list", "", mediaResponse{Media: &[]mediaDevice{{ID: "media-1", Inserted: true}}}),
		formsMediaCreate(content, "media-2"),
		formsMediaExchange("insert", "media-2", mediaResponse{Device: &mediaDevice{ID: "media-2", Inserted: true}}),
	)
	client := Client{Dialer: dialer, HTTPClient: formsMediaServerAt(t, "http://registry.test:8080/os.iso", content), Deadline: time.Second, MediaSlotsPath: slotsPath}
	if _, err := client.Run(t.Context(), []string{"update-device", PowerTargetDomain, formsXMLFile(t, formsInsertedOSCD), "--live", "--config"}); err != nil {
		t.Fatal(err)
	}
	dialer.finish()
	slots, err := loadMediaSlots(slotsPath)
	if err != nil {
		t.Fatal(err)
	}
	if slots[OSMediaTarget] != "media-2" || slots[ConfigMediaTarget] != "media-1" {
		t.Fatalf("slots = %v", slots)
	}
}

// An empty OS CD ejects only the medium recorded for sdb.
func TestUpdateDeviceWithEmptyOSCDEjectsOnlyOSMedia(t *testing.T) {
	slotsPath := formsSlotsPath(t)
	if err := (mediaSlots{OSMediaTarget: "media-2"}).save(slotsPath); err != nil {
		t.Fatal(err)
	}
	dialer := newFormsDialer(t,
		formsMediaExchange("list", "", mediaResponse{Media: &[]mediaDevice{{ID: "media-1", Inserted: true}, {ID: "media-2", Inserted: true}}}),
		formsMediaExchange("eject", "media-2", mediaResponse{Device: &mediaDevice{ID: "media-2"}}),
		formsMediaExchange("destroy", "media-2", mediaResponse{Device: &mediaDevice{ID: "media-2"}}),
	)
	client := Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: slotsPath}
	if _, err := client.Run(t.Context(), []string{"update-device", PowerTargetDomain, formsXMLFile(t, formsEmptyOSCD), "--config"}); err != nil {
		t.Fatal(err)
	}
	dialer.finish()
}

func TestEmptyAttachNeedsNoDaemon(t *testing.T) {
	client := Client{Dialer: newFormsDialer(t), Deadline: time.Second, MediaSlotsPath: formsSlotsPath(t)}
	for _, arguments := range [][]string{
		{"attach-device", PowerTargetDomain, formsXMLFile(t, formsEmptyOSCD), "--live", "--config"},
		{"attach-device", PowerTargetDomain, formsXMLFile(t, formsEmptyConfigCD), "--config"},
		{"attach-device", PowerTargetDomain, formsXMLFile(t, formsEmptyConfigCD), "--live"},
	} {
		if _, err := client.Run(t.Context(), arguments); err != nil {
			t.Fatalf("%q: %v", arguments, err)
		}
	}
}

func TestDeviceCommandsRejectUnsupportedDevices(t *testing.T) {
	client := Client{Dialer: newFormsDialer(t), Deadline: time.Second, MediaSlotsPath: formsSlotsPath(t)}
	for _, testCase := range []struct {
		command, device string
	}{
		{"attach-device", formsInsertedOSCD},
		{"update-device", formsFileCD},
		{"update-device", formsForeignCD},
		{"update-device", `<disk type="file" device="disk"><driver name="qemu" type="raw"/><target dev="sdc" bus="sata"/><alias name="ua-bmc-mock-vmedia-ConfigCd"/></disk>`},
		{"update-device", `<disk type="file" device="cdrom"><driver name="qemu" type="raw"/><target dev="sdc" bus="scsi"/><alias name="ua-bmc-mock-vmedia-ConfigCd"/></disk>`},
		{"update-device", `<disk type="file" device="cdrom"><driver name="qemu" type="raw"/><target dev="sdb" bus="sata"/><alias name="ua-bmc-mock-vmedia-ConfigCd"/></disk>`},
		{"update-device", `<disk type="network" device="cdrom"><driver name="qemu" type="raw"/><source protocol="ftp" name="/config.img"><host name="registry.test" port="21"/></source><target dev="sdc" bus="sata"/><alias name="ua-bmc-mock-vmedia-ConfigCd"/></disk>`},
		{"update-device", formsEmptyConfigCD + formsEmptyConfigCD},
		{"attach-device", formsInsertedCD},
		{"attach-device", formsForeignCD},
	} {
		if _, err := client.Run(t.Context(), []string{testCase.command, PowerTargetDomain, formsXMLFile(t, testCase.device), "--config"}); err == nil {
			t.Errorf("%s accepted %s", testCase.command, testCase.device)
		}
	}
}

func TestDeviceCommandDiagnostics(t *testing.T) {
	_, err := parseCommand([]string{"update-device", PowerTargetDomain, "/dev/stdin", "--config", "--live"})
	const wantFlags = "BMC virsh command is invalid\n  reason: update-device flags must be --config, --live, or --live --config\n  received flags: --config --live"
	if err == nil || err.Error() != wantFlags {
		t.Fatalf("parseCommand error = %q, want %q", err, wantFlags)
	}

	client := Client{Dialer: newFormsDialer(t), Deadline: time.Second, MediaSlotsPath: formsSlotsPath(t)}
	_, err = client.Run(t.Context(), []string{"attach-device", PowerTargetDomain, formsXMLFile(t, formsInsertedCD), "--live"})
	const wantAttach = "BMC virtual media attach accepts only an empty CD-ROM\n  target: sdc\n  hint: change the inserted medium with update-device"
	if err == nil || err.Error() != wantAttach {
		t.Fatalf("Run error = %q, want %q", err, wantAttach)
	}
}
