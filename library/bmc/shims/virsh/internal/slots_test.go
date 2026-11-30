// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// bmc-mock attaches an operating-system CD (Cd, sdb) and a configuration CD
// (ConfigCd, sdc); each target carries its own alias.
func TestMediaXMLAcceptsBothBMCMockTargets(t *testing.T) {
	for _, tc := range []struct{ target, serial string }{{"sdb", "Cd"}, {"sdc", "ConfigCd"}} {
		path := filepath.Join(t.TempDir(), "disk.xml")
		xml := `<disk type="network" device="cdrom"><driver name="qemu" type="raw"/>` +
			`<source protocol="http" name="/os.iso"><host name="10.44.1.1" port="8099"/></source>` +
			`<target dev="` + tc.target + `" bus="sata"/><readonly/><alias name="ua-bmc-mock-vmedia-` + tc.serial + `"/></disk>`
		if err := os.WriteFile(path, []byte(xml), 0o600); err != nil {
			t.Fatal(err)
		}
		source, target, err := mediaSourceFromXML(path)
		if err != nil || target != tc.target || source.String() != "http://10.44.1.1:8099/os.iso" {
			t.Fatalf("%s: source=%v target=%q err=%v", tc.target, source, target, err)
		}
	}
	path := filepath.Join(t.TempDir(), "mismatch.xml")
	mismatch := `<disk type="network" device="cdrom"><driver name="qemu" type="raw"/>` +
		`<source protocol="http" name="/os.iso"><host name="h" port="80"/></source>` +
		`<target dev="sdb" bus="sata"/><readonly/><alias name="ua-bmc-mock-vmedia-ConfigCd"/></disk>`
	if err := os.WriteFile(path, []byte(mismatch), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := mediaSourceFromXML(path); err == nil {
		t.Fatal("a target with another target's alias was accepted")
	}
}

// bmc-mock expresses a one-time CD boot as <boot dev="cdrom"/>; the shim maps it
// to vmctl's one-time media boot.
func TestCDBootDeviceSelectsMediaBoot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "domain.xml")
	if err := os.WriteFile(path, []byte(`<domain><os><boot dev="cdrom"/><boot dev="hd"/></os></domain>`), 0o600); err != nil {
		t.Fatal(err)
	}
	device, err := bootDeviceFromDomainXML(path)
	if err != nil || device != "media" {
		t.Fatalf("device=%q err=%v", device, err)
	}
	rendered, err := renderDomainXML("media")
	if err != nil || !strings.Contains(rendered, `<boot dev="cdrom"/>`) {
		t.Fatalf("rendered=%q err=%v", rendered, err)
	}
}

func TestMediaSlotsKeepTargetsIndependent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slots.json")
	loaded, err := loadMediaSlots(path)
	if err != nil || len(loaded) != 0 {
		t.Fatalf("missing record: slots=%v err=%v", loaded, err)
	}
	if err := (mediaSlots{"sdb": "os", "sdc": "config", "sdz": "stale"}).save(path); err != nil {
		t.Fatal(err)
	}
	loaded, err = loadMediaSlots(path)
	if err != nil || len(loaded) != 2 || loaded["sdb"] != "os" || loaded["sdc"] != "config" {
		t.Fatalf("loaded=%v err=%v", loaded, err)
	}
	media := []mediaDevice{{ID: "os", Inserted: true}, {ID: "config", Inserted: true}, {ID: "legacy"}}
	if removable := loaded.removable("sdb", media); len(removable) != 1 || removable[0].ID != "os" {
		t.Fatalf("removing sdb must touch only its own medium: %+v", removable)
	}
	if removable := loaded.removable("sdc", media); len(removable) != 2 || removable[0].ID != "config" || removable[1].ID != "legacy" {
		t.Fatalf("unrecorded media belong to the configuration target: %+v", removable)
	}
	listing := renderBlockList(media, loaded)
	if !strings.Contains(listing, "cdrom sdb vm-media://os") || !strings.Contains(listing, "cdrom sdc vm-media://config") {
		t.Fatalf("listing=%q", listing)
	}
	if _, err := parseCommand([]string{"detach-disk", PowerTargetDomain, "sdb", "--persistent"}); err != nil {
		t.Fatalf("operating-system media detach rejected: %v", err)
	}
}

func TestMediaSlotsRejectCorruptRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slots.json")
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := loadMediaSlots(path)
	want := "BMC virtual media target record is invalid\n  expected path: " + path + "\n  system error: unexpected end of JSON input"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

// A one-time CD boot boots the operating-system CD, or the configuration CD when
// only that one is inserted.
func TestCDBootSelectsOperatingSystemMediaFirst(t *testing.T) {
	path := filepath.Join(t.TempDir(), "slots.json")
	if err := (mediaSlots{"sdb": "os", "sdc": "config"}).save(path); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		media  []mediaDevice
		wantID string
	}{
		{name: "both inserted", media: []mediaDevice{{ID: "config", Inserted: true}, {ID: "os", Inserted: true}}, wantID: "os"},
		{name: "configuration only", media: []mediaDevice{{ID: "config", Inserted: true}}, wantID: "config"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dialer := newSequenceDialer(t, mediaExchange(t, "list", mediaResponse{Version: mediaProtocolVersion, Media: mediaDevices(tc.media...)}))
			id, err := (Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: path}).bootMediaID(t.Context())
			if err != nil || id != tc.wantID {
				t.Fatalf("id=%q err=%v, want %q", id, err, tc.wantID)
			}
			dialer.wait()
		})
	}
}

func TestCDBootWithoutMediaIsRejected(t *testing.T) {
	dialer := newSequenceDialer(t, mediaExchange(t, "list", mediaResponse{Version: mediaProtocolVersion, Media: mediaDevices()}))
	_, err := (Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: testMediaSlots(t)}).bootMediaID(t.Context())
	const want = "BMC CD boot requires inserted virtual media\n  hint: insert the operating-system or configuration CD before selecting a CD boot"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
	dialer.wait()
}

// Detaching the operating-system CD leaves the configuration CD inserted.
func TestDetachOperatingSystemMediaKeepsConfigurationMedia(t *testing.T) {
	path := testMediaSlots(t)
	if err := (mediaSlots{"sdb": "os", "sdc": "config"}).save(path); err != nil {
		t.Fatal(err)
	}
	dialer := newSequenceDialer(t,
		mediaExchange(t, "list", mediaResponse{Version: mediaProtocolVersion, Media: mediaDevices(
			mediaDevice{ID: "os", Inserted: true}, mediaDevice{ID: "config", Inserted: true})}),
		mediaExchangeWithID(t, "eject", "os", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "os"}}),
		mediaExchangeWithID(t, "destroy", "os", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "os"}}),
	)
	client := Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: path}
	if _, err := client.Run(t.Context(), []string{"detach-disk", PowerTargetDomain, OSMediaTarget, "--persistent"}); err != nil {
		t.Fatal(err)
	}
	dialer.wait()
	slots, err := loadMediaSlots(path)
	if err != nil || len(slots) != 1 || slots["sdc"] != "config" {
		t.Fatalf("slots=%v err=%v", slots, err)
	}
}

// A Redfish one-time CD boot arrives as a domain definition that boots cdrom
// first. It replaces a pending selection, such as a provisioning network boot,
// and selects the inserted operating-system CD.
func TestDefineCDBootSelectsInsertedOperatingSystemMedia(t *testing.T) {
	path := testMediaSlots(t)
	if err := (mediaSlots{"sdb": "os", "sdc": "config"}).save(path); err != nil {
		t.Fatal(err)
	}
	power := func(want powerRequest, response powerResponse) func(net.Conn) error {
		return func(connection net.Conn) error {
			var request powerRequest
			if err := json.NewDecoder(connection).Decode(&request); err != nil {
				return err
			}
			if request != want {
				return fmt.Errorf("power request = %+v, want %+v", request, want)
			}
			return json.NewEncoder(connection).Encode(response)
		}
	}
	dialer := newSequenceDialer(t,
		mediaExchange(t, "list", mediaResponse{Version: mediaProtocolVersion, Media: mediaDevices(
			mediaDevice{ID: "config", Inserted: true}, mediaDevice{ID: "os", Inserted: true})}),
		power(powerRequest{Operation: "set_boot_device", BootDevice: "disk"}, powerResponse{BootDevice: "disk"}),
		power(powerRequest{Version: 1, Operation: "set_boot_media", MediaID: "os"},
			powerResponse{Version: 1, Selection: &BootSelection{Pending: BootSource{Device: "media", MediaID: "os"}}}),
	)
	dialer.wantPorts = []uint32{MediaPort, PowerPort, PowerPort}
	domain := filepath.Join(t.TempDir(), "domain.xml")
	if err := os.WriteFile(domain, []byte(`<domain><os><boot dev="cdrom"/><boot dev="hd"/></os></domain>`), 0o600); err != nil {
		t.Fatal(err)
	}
	client := Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: path}
	if _, err := client.Run(t.Context(), []string{"define", domain}); err != nil {
		t.Fatal(err)
	}
	dialer.wait()
}

// Inserted media outlive the BMC container, so the drive record must not live
// in the container's temporary directory, which recreation discards.
func TestDefaultMediaSlotsFileOutlivesContainer(t *testing.T) {
	path := Client{}.mediaSlotsFile()
	if path != "/var/lib/vm-bmc-virsh/media-slots.json" || strings.HasPrefix(path, os.TempDir()) {
		t.Fatalf("default media slot record = %q", path)
	}
}

// A replacement removes the drive's old medium before uploading the new one. If
// the upload fails, the record must not still name the destroyed medium, which
// a later one-time CD boot would otherwise select.
func TestFailedReplacementForgetsTheRemovedMedium(t *testing.T) {
	path := testMediaSlots(t)
	if err := (mediaSlots{"sdb": "os", "sdc": "old-config"}).save(path); err != nil {
		t.Fatal(err)
	}
	content := "replacement configuration"
	dialer := newSequenceDialer(t,
		mediaExchange(t, "list", mediaResponse{Version: mediaProtocolVersion, Media: mediaDevices(
			mediaDevice{ID: "os", Inserted: true}, mediaDevice{ID: "old-config", Inserted: true})}),
		mediaExchangeWithID(t, "eject", "old-config", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "old-config"}}),
		mediaExchangeWithID(t, "destroy", "old-config", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "old-config"}}),
		// The daemon drops the connection after the create header: the upload fails.
		func(connection net.Conn) error {
			var request mediaRequest
			header, err := bufio.NewReader(connection).ReadBytes('\n')
			if err != nil {
				return err
			}
			if err := json.Unmarshal(header, &request); err != nil {
				return err
			}
			if request.Operation != "create" {
				return fmt.Errorf("unexpected media operation %s", request.Operation)
			}
			return nil
		},
	)
	client := Client{Dialer: dialer, Deadline: time.Second, MediaSlotsPath: path,
		HTTPClient: httpDoerFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, ContentLength: int64(len(content)), Body: io.NopCloser(strings.NewReader(content))}, nil
		}),
	}
	if _, err := client.Run(t.Context(), []string{"attach-device", PowerTargetDomain, writeMediaXML(t, ConfigMediaTarget, true), "--persistent"}); err == nil {
		t.Fatal("replacement succeeded although the upload failed")
	}
	dialer.wait()
	slots, err := loadMediaSlots(path)
	if err != nil || len(slots) != 1 || slots["sdb"] != "os" {
		t.Fatalf("slots after failed replacement = %v (err %v), want only sdb=os", slots, err)
	}
}

// bmc-mock can run two media commands at once. A command that changes the
// record waits for the one holding the record lock before it reads the
// daemon's media, so neither overwrites the other's update.
func TestMediaChangesWaitForTheRecordLock(t *testing.T) {
	path := testMediaSlots(t)
	if err := (mediaSlots{"sdc": "config"}).save(path); err != nil {
		t.Fatal(err)
	}
	unlock, err := lockMediaSlots(path)
	if err != nil {
		t.Fatal(err)
	}
	dialer := newSequenceDialer(t,
		mediaExchange(t, "list", mediaResponse{Version: mediaProtocolVersion, Media: mediaDevices(mediaDevice{ID: "config", Inserted: true})}),
		mediaExchangeWithID(t, "eject", "config", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "config"}}),
		mediaExchangeWithID(t, "destroy", "config", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "config"}}),
	)
	client := Client{Dialer: dialer, Deadline: 5 * time.Second, MediaSlotsPath: path}
	done := make(chan error, 1)
	go func() {
		_, err := client.Run(t.Context(), []string{"detach-disk", PowerTargetDomain, ConfigMediaTarget, "--persistent"})
		done <- err
	}()
	select {
	case err := <-done:
		t.Fatalf("detach finished while another command held the record lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	dialer.mu.Lock()
	connections := len(dialer.ports)
	dialer.mu.Unlock()
	if connections != 0 {
		t.Fatalf("detach reached the daemon %d times while another command held the record lock", connections)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	dialer.wait()
	slots, err := loadMediaSlots(path)
	if err != nil || len(slots) != 0 {
		t.Fatalf("slots = %v (err %v), want none", slots, err)
	}
}

func TestSavingTheRecordLeavesNoPendingFile(t *testing.T) {
	path := testMediaSlots(t)
	for range 2 {
		if err := (mediaSlots{"sdc": "config"}).save(path); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("record directory = %v, want only %s", names, filepath.Base(path))
	}
}

// A BMC container run without run-bmc-mock's media volume has no record
// directory. Locking and saving the record create it (owner-only), so media
// changes still work; an existing directory keeps its mode.
func TestMediaRecordCreatesAMissingDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "var", "lib", "vm-bmc-virsh", "media-slots.json")
	unlock, err := lockMediaSlots(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := (mediaSlots{"sdc": "config"}).save(path); err != nil {
		t.Fatal(err)
	}
	if err := unlock(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Fatalf("record directory mode = %o, want 700", mode)
	}
	slots, err := loadMediaSlots(path)
	if err != nil || slots["sdc"] != "config" {
		t.Fatalf("record = %v, %v", slots, err)
	}

	existing := t.TempDir()
	if err := os.Chmod(existing, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (mediaSlots{}).save(filepath.Join(existing, "media-slots.json")); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o755 {
		t.Fatalf("existing directory mode changed to %o", mode)
	}
}

// Ejecting a medium rewrites the record, so it must work on a BMC whose record
// directory does not exist yet.
func TestDetachWorksWithoutTheMediaVolume(t *testing.T) {
	dialer := newSequenceDialer(t,
		mediaExchange(t, "list", mediaResponse{Version: mediaProtocolVersion, Media: mediaDevices(mediaDevice{ID: "media-1", Inserted: true})}),
		mediaExchangeWithID(t, "eject", "media-1", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "media-1"}}),
		mediaExchangeWithID(t, "destroy", "media-1", mediaResponse{Version: mediaProtocolVersion, Device: &mediaDevice{ID: "media-1"}}),
	)
	path := filepath.Join(t.TempDir(), "missing", "media-slots.json")
	client := Client{Dialer: dialer, Deadline: 5 * time.Second, MediaSlotsPath: path}
	if _, err := client.Run(t.Context(), []string{"detach-disk", PowerTargetDomain, ConfigMediaTarget, "--persistent"}); err != nil {
		t.Fatal(err)
	}
	dialer.wait()
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("record not written: %v", err)
	}
}
