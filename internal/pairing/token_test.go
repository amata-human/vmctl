// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"encoding/base64"
	"reflect"
	"strings"
	"testing"
)

func testOffer(t *testing.T) Offer {
	t.Helper()
	keys, err := (X25519KeyGenerator{}).Generate()
	if err != nil {
		t.Fatal(err)
	}
	return Offer{
		PairID:    "9a8f5d98-7f87-4a75-9f67-dbe3113e2687",
		Network:   NetworkIdentity{ID: "3c22cc4d-d96c-4707-b254-4aecbfd9cc3d", Name: "lab", MTU: 1300},
		PublicKey: keys.Public, Endpoint: "203.0.113.10:51820", ListenPort: 51820, WireGuardMTU: 1380,
		Segment: Segment{ID: "e804ffc0-4c66-49d0-a99c-4914f38e8c55", VNI: 7700, MTU: 1300, Port: 4789},
	}
}

func TestOfferTokenRoundTripIsCanonicalAndCompact(t *testing.T) {
	offer := testOffer(t)
	token, err := EncodeOffer(offer)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, OfferPrefix) || strings.Contains(strings.TrimPrefix(token, OfferPrefix), "=") {
		t.Fatalf("token is not unpadded base64url: %q", token)
	}
	decoded, err := DecodeOffer(token)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(decoded, offer) {
		t.Fatalf("decoded offer = %#v, want %#v", decoded, offer)
	}
	again, err := EncodeOffer(decoded)
	if err != nil || again != token {
		t.Fatalf("canonical token = %q, %v; want %q", again, err, token)
	}
}

func TestResponseBindsExactOffer(t *testing.T) {
	offer := testOffer(t)
	hash, err := OfferHash(offer)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := (X25519KeyGenerator{}).Generate()
	if err != nil {
		t.Fatal(err)
	}
	response := Response{PairID: offer.PairID, OfferHash: hash,
		Network: NetworkIdentity{ID: "b0598aaf-7e44-4288-b552-09b6c7960ac5", Name: "remote-lab", MTU: 1300}, PublicKey: keys.Public}
	token, err := EncodeResponse(response)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := DecodeResponse(token)
	if err != nil || !reflect.DeepEqual(decoded, response) {
		t.Fatalf("decoded response = %#v, %v; want %#v", decoded, err, response)
	}
}

func TestTokensRejectZeroAdvertisedPorts(t *testing.T) {
	offer := testOffer(t)
	offer.Endpoint = "203.0.113.10:0"
	if err := ValidateOffer(offer); err == nil || !strings.Contains(err.Error(), "numeric IP and port") {
		t.Fatalf("ValidateOffer error = %v", err)
	}
	hash, err := OfferHash(testOffer(t))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := (X25519KeyGenerator{}).Generate()
	if err != nil {
		t.Fatal(err)
	}
	response := Response{
		PairID: offer.PairID, OfferHash: hash,
		Network:   NetworkIdentity{ID: "b0598aaf-7e44-4288-b552-09b6c7960ac5", Name: "remote-lab", MTU: 1300},
		PublicKey: keys.Public, Endpoint: "203.0.113.20:0",
	}
	if err := ValidateResponse(response); err == nil || !strings.Contains(err.Error(), "numeric IP and port") {
		t.Fatalf("ValidateResponse error = %v", err)
	}
}

func TestDecodeRejectsUnknownDuplicateAndAliasedYAML(t *testing.T) {
	for name, payload := range map[string]string{
		"unknown":   "p: x\nn: x\na: lab\nm: 1300\nk: x\ne: x\nw: 1380\ns: x\nv: 1\nz: nope\n",
		"duplicate": "p: x\np: x\nn: x\na: lab\nm: 1300\nk: x\ne: x\nw: 1380\ns: x\nv: 1\n",
		"alias":     "p: &pair x\nn: *pair\na: lab\nm: 1300\nk: x\ne: x\nw: 1380\ns: x\nv: 1\n",
	} {
		t.Run(name, func(t *testing.T) {
			token := OfferPrefix + base64.RawURLEncoding.EncodeToString([]byte(payload))
			if _, err := DecodeOffer(token); err == nil {
				t.Fatal("DecodeOffer succeeded")
			}
		})
	}
}

func TestGeneratedWireGuardKeysHaveExpectedEncoding(t *testing.T) {
	keys, err := (X25519KeyGenerator{}).Generate()
	if err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"private": keys.Private, "public": keys.Public} {
		decoded, decodeErr := base64.StdEncoding.DecodeString(value)
		if decodeErr != nil || len(decoded) != 32 {
			t.Fatalf("%s key = %q, %v", name, value, decodeErr)
		}
	}
}

func TestGenericDecodeAndFingerprintCoverBothTokenKinds(t *testing.T) {
	offer := testOffer(t)
	offerToken, err := EncodeOffer(offer)
	if err != nil {
		t.Fatal(err)
	}
	decodedOffer, err := Decode(offerToken)
	if err != nil || !reflect.DeepEqual(decodedOffer, offer) {
		t.Fatalf("Decode(offer) = %#v, %v", decodedOffer, err)
	}
	hash, err := OfferHash(offer)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := (X25519KeyGenerator{}).Generate()
	if err != nil {
		t.Fatal(err)
	}
	response := Response{PairID: offer.PairID, OfferHash: hash,
		Network: NetworkIdentity{ID: "b0598aaf-7e44-4288-b552-09b6c7960ac5", Name: "remote-lab", MTU: 1300}, PublicKey: keys.Public}
	responseToken, err := EncodeResponse(response)
	if err != nil {
		t.Fatal(err)
	}
	decodedResponse, err := Decode(responseToken)
	if err != nil || !reflect.DeepEqual(decodedResponse, response) {
		t.Fatalf("Decode(response) = %#v, %v", decodedResponse, err)
	}
	for name, value := range map[string]any{"offer": offer, "response": response} {
		fingerprint, err := Fingerprint(value)
		if err != nil || len(strings.Split(fingerprint, "-")) != 4 {
			t.Fatalf("Fingerprint(%s) = %q, %v", name, fingerprint, err)
		}
	}
	if _, err := Decode("unknown"); err == nil {
		t.Fatal("Decode accepted unknown prefix")
	}
	if _, err := Fingerprint(struct{}{}); err == nil {
		t.Fatal("Fingerprint accepted unsupported value")
	}
}
