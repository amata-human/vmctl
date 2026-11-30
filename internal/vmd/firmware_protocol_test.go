// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT
package vmd

import "testing"

func TestFirmwareStateProtocolAccepted(t *testing.T) {
	if err := validateMediaRequest(mediaRequest{Version: 1, Operation: "firmware-state"}); err != nil {
		t.Fatal(err)
	}
}

func TestFirmwareWireDiagnostics(t *testing.T) {
	for _, test := range []struct {
		name    string
		request mediaRequest
		want    string
	}{
		{"state media", mediaRequest{Version: 1, Operation: "firmware-state", MediaID: "other"}, "BMC firmware state request must not include media fields"},
		{"activation digest", mediaRequest{Version: 1, Operation: "firmware-activate"}, "BMC firmware activation requires only a SHA256 digest"},
		{"missing stage manifest", mediaRequest{Version: 1, Operation: "firmware-stage", SizeBytes: 10}, "BMC firmware stage request is invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := validateMediaRequest(test.request)
			if err == nil || err.Error() != test.want {
				t.Fatalf("diagnostic = %v, want %q", err, test.want)
			}
		})
	}
	if got := firmwareFailure("broker is unavailable").Error(); got != "BMC firmware broker is unavailable" {
		t.Fatalf("firmware diagnostic = %q", got)
	}
	if got := hostPrivilegeFailure("broker is unavailable").Error(); got != "BMC host privilege broker is unavailable" {
		t.Fatalf("privilege diagnostic = %q", got)
	}
}
