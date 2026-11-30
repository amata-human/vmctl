// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package pairing

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	OfferPrefix    = "vmp2o:"
	ResponsePrefix = "vmp2r:"
	maxPayloadSize = 16 * 1024
)

type Segment struct {
	ID   string `json:"segment_id"`
	VNI  int    `json:"vni"`
	MTU  int    `json:"mtu"`
	Port int    `json:"port"`
}

type NetworkIdentity struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	MTU  int    `json:"mtu"`
}

type Offer struct {
	PairID       string          `json:"pair_id" yaml:"-"`
	Network      NetworkIdentity `json:"network" yaml:"-"`
	PublicKey    string          `json:"public_key" yaml:"-"`
	Endpoint     string          `json:"advertised_endpoint" yaml:"-"`
	ListenPort   int             `json:"listen_port" yaml:"-"`
	WireGuardMTU int             `json:"wireguard_mtu" yaml:"-"`
	Segment      Segment         `json:"segment" yaml:"-"`
}

type Response struct {
	PairID    string          `json:"pair_id" yaml:"-"`
	OfferHash string          `json:"offer_hash" yaml:"-"`
	Network   NetworkIdentity `json:"network" yaml:"-"`
	PublicKey string          `json:"public_key" yaml:"-"`
	Endpoint  string          `json:"advertised_endpoint,omitempty" yaml:"-"`
}

type compactOffer struct {
	PairID       string `yaml:"p"`
	NetworkID    string `yaml:"n"`
	NetworkName  string `yaml:"a"`
	NetworkMTU   int    `yaml:"m"`
	PublicKey    string `yaml:"k"`
	Endpoint     string `yaml:"e"`
	ListenPort   int    `yaml:"l,omitempty"`
	WireGuardMTU int    `yaml:"w"`
	SegmentID    string `yaml:"s"`
	VNI          int    `yaml:"v"`
	VXLANPort    int    `yaml:"x,omitempty"`
}

type compactResponse struct {
	PairID      string `yaml:"p"`
	OfferHash   string `yaml:"h"`
	NetworkID   string `yaml:"n"`
	NetworkName string `yaml:"a"`
	NetworkMTU  int    `yaml:"m"`
	PublicKey   string `yaml:"k"`
	Endpoint    string `yaml:"e,omitempty"`
}

func EncodeOffer(offer Offer) (string, error) {
	payload, err := offerPayload(offer)
	if err != nil {
		return "", err
	}
	return OfferPrefix + base64.RawURLEncoding.EncodeToString(payload), nil
}

func offerPayload(offer Offer) ([]byte, error) {
	if err := ValidateOffer(offer); err != nil {
		return nil, err
	}
	pairID, err := compactUUID(offer.PairID)
	if err != nil {
		return nil, fmt.Errorf("pair ID: %w", err)
	}
	networkID, err := compactUUID(offer.Network.ID)
	if err != nil {
		return nil, fmt.Errorf("network ID: %w", err)
	}
	segmentID, err := compactUUID(offer.Segment.ID)
	if err != nil {
		return nil, fmt.Errorf("segment ID: %w", err)
	}
	listenPort := offer.ListenPort
	if endpoint, parseErr := netip.ParseAddrPort(offer.Endpoint); parseErr == nil && listenPort == int(endpoint.Port()) {
		listenPort = 0
	}
	vxlanPort := offer.Segment.Port
	if vxlanPort == 4789 {
		vxlanPort = 0
	}
	payload, err := yaml.Marshal(compactOffer{
		PairID: pairID, NetworkID: networkID, NetworkName: offer.Network.Name,
		NetworkMTU: offer.Network.MTU, PublicKey: offer.PublicKey, Endpoint: offer.Endpoint,
		ListenPort: listenPort, WireGuardMTU: offer.WireGuardMTU,
		SegmentID: segmentID, VNI: offer.Segment.VNI, VXLANPort: vxlanPort,
	})
	if err != nil {
		return nil, fmt.Errorf("encode offer: %w", err)
	}
	return payload, nil
}

func EncodeResponse(response Response) (string, error) {
	if err := ValidateResponse(response); err != nil {
		return "", err
	}
	pairID, err := compactUUID(response.PairID)
	if err != nil {
		return "", fmt.Errorf("pair ID: %w", err)
	}
	networkID, err := compactUUID(response.Network.ID)
	if err != nil {
		return "", fmt.Errorf("network ID: %w", err)
	}
	payload, err := yaml.Marshal(compactResponse{
		PairID: pairID, OfferHash: response.OfferHash, NetworkID: networkID,
		NetworkName: response.Network.Name, NetworkMTU: response.Network.MTU,
		PublicKey: response.PublicKey, Endpoint: response.Endpoint,
	})
	if err != nil {
		return "", fmt.Errorf("encode response: %w", err)
	}
	return ResponsePrefix + base64.RawURLEncoding.EncodeToString(payload), nil
}

func Decode(token string) (any, error) {
	switch {
	case strings.HasPrefix(token, OfferPrefix):
		return DecodeOffer(token)
	case strings.HasPrefix(token, ResponsePrefix):
		return DecodeResponse(token)
	default:
		return nil, errors.New("pair token prefix must be vmp2o or vmp2r")
	}
}

func DecodeOffer(token string) (Offer, error) {
	payload, err := decodePayload(token, OfferPrefix)
	if err != nil {
		return Offer{}, err
	}
	var compact compactOffer
	if err := strictYAML(payload, &compact); err != nil {
		return Offer{}, fmt.Errorf("decode offer: %w", err)
	}
	pairID, err := expandUUID(compact.PairID)
	if err != nil {
		return Offer{}, fmt.Errorf("pair ID: %w", err)
	}
	networkID, err := expandUUID(compact.NetworkID)
	if err != nil {
		return Offer{}, fmt.Errorf("network ID: %w", err)
	}
	segmentID, err := expandUUID(compact.SegmentID)
	if err != nil {
		return Offer{}, fmt.Errorf("segment ID: %w", err)
	}
	offer := Offer{
		PairID:    pairID,
		Network:   NetworkIdentity{ID: networkID, Name: compact.NetworkName, MTU: compact.NetworkMTU},
		PublicKey: compact.PublicKey, Endpoint: compact.Endpoint, ListenPort: compact.ListenPort,
		WireGuardMTU: compact.WireGuardMTU,
		Segment:      Segment{ID: segmentID, VNI: compact.VNI, MTU: compact.NetworkMTU, Port: compact.VXLANPort},
	}
	if offer.ListenPort == 0 {
		if endpoint, parseErr := netip.ParseAddrPort(offer.Endpoint); parseErr == nil {
			offer.ListenPort = int(endpoint.Port())
		}
	}
	if offer.Segment.Port == 0 {
		offer.Segment.Port = 4789
	}
	if err := ValidateOffer(offer); err != nil {
		return Offer{}, err
	}
	return offer, nil
}

func DecodeResponse(token string) (Response, error) {
	payload, err := decodePayload(token, ResponsePrefix)
	if err != nil {
		return Response{}, err
	}
	var compact compactResponse
	if err := strictYAML(payload, &compact); err != nil {
		return Response{}, fmt.Errorf("decode response: %w", err)
	}
	pairID, err := expandUUID(compact.PairID)
	if err != nil {
		return Response{}, fmt.Errorf("pair ID: %w", err)
	}
	networkID, err := expandUUID(compact.NetworkID)
	if err != nil {
		return Response{}, fmt.Errorf("network ID: %w", err)
	}
	response := Response{
		PairID: pairID, OfferHash: compact.OfferHash,
		Network:   NetworkIdentity{ID: networkID, Name: compact.NetworkName, MTU: compact.NetworkMTU},
		PublicKey: compact.PublicKey, Endpoint: compact.Endpoint,
	}
	if err := ValidateResponse(response); err != nil {
		return Response{}, err
	}
	return response, nil
}

func OfferHash(offer Offer) (string, error) {
	payload, err := offerPayload(offer)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	return base64.RawURLEncoding.EncodeToString(digest[:]), nil
}

func Fingerprint(value any) (string, error) {
	var payload []byte
	var err error
	switch typed := value.(type) {
	case Offer:
		payload, err = offerPayload(typed)
	case Response:
		token, encodeErr := EncodeResponse(typed)
		if encodeErr != nil {
			err = encodeErr
		} else {
			payload = []byte(token)
		}
	default:
		err = errors.New("unsupported pair fingerprint value")
	}
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(payload)
	encoded := strings.ToUpper(hex.EncodeToString(digest[:8]))
	return strings.Join([]string{encoded[0:4], encoded[4:8], encoded[8:12], encoded[12:16]}, "-"), nil
}

func ValidateOffer(offer Offer) error {
	if _, err := compactUUID(offer.PairID); err != nil {
		return fmt.Errorf("pair ID: %w", err)
	}
	if err := validateNetworkIdentity(offer.Network); err != nil {
		return err
	}
	if err := validatePublicKey(offer.PublicKey); err != nil {
		return err
	}
	endpoint, err := netip.ParseAddrPort(offer.Endpoint)
	if err != nil || !endpoint.Addr().IsValid() || endpoint.Port() == 0 {
		return fmt.Errorf("endpoint %q must be a numeric IP and port", offer.Endpoint)
	}
	if offer.ListenPort == 0 {
		offer.ListenPort = int(endpoint.Port())
	}
	if offer.ListenPort < 1 || offer.ListenPort > 65535 {
		return errors.New("listen port must be between 1 and 65535")
	}
	if offer.WireGuardMTU < 576 || offer.WireGuardMTU > 65535 {
		return errors.New("WireGuard MTU must be between 576 and 65535")
	}
	if _, err := compactUUID(offer.Segment.ID); err != nil {
		return fmt.Errorf("segment ID: %w", err)
	}
	if offer.Segment.MTU != offer.Network.MTU {
		return errors.New("segment MTU must match network MTU")
	}
	if offer.Segment.VNI < 1 || offer.Segment.VNI > 0xffffff || offer.Segment.Port < 1 || offer.Segment.Port > 65535 {
		return errors.New("segment has an invalid VNI or port")
	}
	if offer.Segment.MTU+70 > offer.WireGuardMTU {
		return fmt.Errorf("network MTU %d requires a WireGuard MTU of at least %d", offer.Segment.MTU, offer.Segment.MTU+70)
	}
	return nil
}

func ValidateResponse(response Response) error {
	if _, err := compactUUID(response.PairID); err != nil {
		return fmt.Errorf("pair ID: %w", err)
	}
	if err := validateNetworkIdentity(response.Network); err != nil {
		return err
	}
	if err := validatePublicKey(response.PublicKey); err != nil {
		return err
	}
	digest, err := base64.RawURLEncoding.DecodeString(response.OfferHash)
	if err != nil || len(digest) != sha256.Size {
		return errors.New("offer hash must be an unpadded base64url SHA-256 digest")
	}
	if response.Endpoint != "" {
		if endpoint, err := netip.ParseAddrPort(response.Endpoint); err != nil || endpoint.Port() == 0 {
			return fmt.Errorf("endpoint %q must be a numeric IP and port", response.Endpoint)
		}
	}
	return nil
}

func validateNetworkIdentity(network NetworkIdentity) error {
	if _, err := compactUUID(network.ID); err != nil {
		return fmt.Errorf("network ID: %w", err)
	}
	if strings.TrimSpace(network.Name) == "" || strings.ContainsAny(network.Name, "\r\n\x00") {
		return errors.New("network name must be non-empty and contain no control characters")
	}
	if network.MTU < 576 || network.MTU > 65535 {
		return errors.New("network MTU must be between 576 and 65535")
	}
	return nil
}

func decodePayload(token, prefix string) ([]byte, error) {
	if !strings.HasPrefix(token, prefix) {
		return nil, fmt.Errorf("token must start with %s", prefix)
	}
	encoded := strings.TrimPrefix(token, prefix)
	if len(encoded) > base64.RawURLEncoding.EncodedLen(maxPayloadSize) {
		return nil, fmt.Errorf("pair token payload exceeds %d bytes", maxPayloadSize)
	}
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("decode pair token base64url: %w", err)
	}
	if len(payload) == 0 || len(payload) > maxPayloadSize {
		return nil, fmt.Errorf("pair token payload must be between 1 and %d bytes", maxPayloadSize)
	}
	return payload, nil
}

func strictYAML(payload []byte, target any) error {
	var document yaml.Node
	if err := yaml.Unmarshal(payload, &document); err != nil {
		return err
	}
	if err := validateYAMLNode(&document); err != nil {
		return err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(payload))
	decoder.KnownFields(true)
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("multiple YAML documents are not allowed")
		}
		return err
	}
	return nil
}

func validateYAMLNode(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode || node.Anchor != "" {
		return errors.New("YAML aliases and anchors are not allowed")
	}
	if node.Kind == yaml.MappingNode {
		seen := map[string]bool{}
		for index := 0; index+1 < len(node.Content); index += 2 {
			key := node.Content[index]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
				return errors.New("YAML keys must be strings")
			}
			if seen[key.Value] {
				return fmt.Errorf("duplicate YAML key %q", key.Value)
			}
			seen[key.Value] = true
		}
	}
	for _, child := range node.Content {
		if err := validateYAMLNode(child); err != nil {
			return err
		}
	}
	return nil
}

func validatePublicKey(value string) error {
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil || len(decoded) != 32 {
		return errors.New("WireGuard public key must be 32 bytes of padded base64")
	}
	return nil
}

func compactUUID(value string) (string, error) {
	text := strings.ReplaceAll(strings.ToLower(value), "-", "")
	if len(text) != 32 {
		return "", fmt.Errorf("%q is not a UUID", value)
	}
	decoded, err := hex.DecodeString(text)
	if err != nil {
		return "", fmt.Errorf("%q is not a UUID", value)
	}
	return base64.RawURLEncoding.EncodeToString(decoded), nil
}

func expandUUID(value string) (string, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(decoded) != 16 {
		return "", fmt.Errorf("%q is not a compact UUID", value)
	}
	text := hex.EncodeToString(decoded)
	return text[:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:], nil
}
