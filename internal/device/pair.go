// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package device

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
)

type Token struct {
	Version     int    `json:"version"`
	Kind        string `json:"kind"`
	PairID      string `json:"pair_id"`
	Model       string `json:"model"`
	Port        string `json:"port"`
	BindingID   string `json:"binding_id"`
	Certificate []byte `json:"certificate"`
	Address     string `json:"address"`
	Target      string `json:"target,omitempty"`
	OfferDigest string `json:"offer_digest,omitempty"`
}

func encodeToken(t Token) (string, error) {
	data, err := json.Marshal(t)
	if err != nil {
		return "", failure("device pairing token cannot be encoded", err)
	}
	return "vmd1." + base64.RawURLEncoding.EncodeToString(data), nil
}

func DecodeToken(value string) (Token, error) {
	var t Token
	if len(value) > 16384 || !strings.HasPrefix(value, "vmd1.") {
		return t, failure("device pairing token is invalid", nil)
	}
	data, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(value, "vmd1."))
	if err != nil {
		return t, failure("device pairing token is invalid", err)
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&t); err != nil {
		return t, failure("device pairing token is invalid", err)
	}
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return t, failure("device pairing token has trailing data", err)
	}
	if t.Version != 1 || (t.Kind != "offer" && t.Kind != "response") || t.PairID == "" || t.BindingID == "" || !ValidName(t.Model) || !ValidName(t.Port) {
		return t, failure("device pairing token has invalid fields", nil)
	}
	cert, err := x509.ParseCertificate(t.Certificate)
	if err != nil {
		return t, failure("device pairing certificate is invalid", err)
	}
	if cert.Subject.CommonName != t.BindingID || time.Now().Before(cert.NotBefore) || time.Now().After(cert.NotAfter) {
		return t, failure("device pairing certificate does not identify a current binding", nil)
	}
	if err := cert.CheckSignature(cert.SignatureAlgorithm, cert.RawTBSCertificate, cert.Signature); err != nil {
		return t, failure("device pairing certificate signature is invalid", err)
	}
	if t.Kind == "offer" {
		if err := endpoint(t.Address); err != nil {
			return t, err
		}
	}
	return t, nil
}

func endpoint(address string) error {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return failure("device peer endpoint must be IP:port", err)
	}
	n, err := strconv.Atoi(port)
	ip := net.ParseIP(host)
	if err != nil || ip == nil || ip.IsUnspecified() || ip.IsMulticast() || n < 1 || n > 65535 {
		return failure("device peer endpoint must contain a unicast IP and port 1–65535", err)
	}
	return nil
}

func (s Service) port(ctx context.Context, target string) (domain.VirtualDevice, domain.DevicePort, error) {
	separator := strings.LastIndex(target, ":")
	if separator < 1 || !ValidName(target[separator+1:]) {
		return domain.VirtualDevice{}, domain.DevicePort{}, failure("device target must be stack/device:port", nil)
	}
	name, port := target[:separator], target[separator+1:]
	d, err := s.Resolve(ctx, name)
	if err != nil {
		return d, domain.DevicePort{}, err
	}
	if len(d.Descriptor.Ports) != 2 {
		return d, domain.DevicePort{}, failure("cross-catalog device pairing requires a two-port device", nil)
	}
	for _, p := range d.Ports {
		if p.Name == port {
			return d, p, nil
		}
	}
	return d, domain.DevicePort{}, failure("device port does not exist", nil)
}

func (s Service) Offer(ctx context.Context, target, listen, advertise string) (string, error) {
	if err := endpoint(advertise); err != nil {
		return "", err
	}
	if err := endpoint(listen); err != nil {
		return "", err
	}
	d, p, err := s.port(ctx, target)
	if err != nil {
		return "", err
	}
	if p.Offer != "" {
		return "", failure("device already has a pending pairing offer", nil)
	}
	id, err := identifier.New()
	if err != nil {
		return "", unavailable("device pairing identity could not be created", err)
	}
	token, err := encodeToken(Token{Version: 1, Kind: "offer", PairID: id, Model: d.Descriptor.Name, Port: p.Name, BindingID: p.BindingID, Certificate: p.Policy.Certificate, Address: advertise})
	if err != nil {
		return "", err
	}
	policy := p.Policy
	policy.Network, policy.Address, policy.Server = "tcp", listen, true
	if err := s.Store.SetDevicePeer(ctx, d.ID, p.Name, p.Offer, token, p.Policy, policy); err != nil {
		return "", err
	}
	return token, nil
}

func compatible(d domain.VirtualDevice, p domain.DevicePort, t Token) error {
	if t.Model != d.Descriptor.Name || t.Port == p.Name || t.BindingID == p.BindingID {
		return failure("device pairing endpoints are incompatible", nil)
	}
	_, found := d.Descriptor.Ports[t.Port]
	if !found {
		return failure("device pairing peer port is unknown", nil)
	}
	return nil
}

func digest(value string) string {
	hash := sha256.Sum256([]byte(value))
	return hex.EncodeToString(hash[:])
}

func (s Service) Accept(ctx context.Context, target, offer string) (string, error) {
	t, err := DecodeToken(offer)
	if err != nil {
		return "", err
	}
	if t.Kind != "offer" {
		return "", failure("expected a device pairing offer", nil)
	}
	d, p, err := s.port(ctx, target)
	if err != nil {
		return "", err
	}
	if err := compatible(d, p, t); err != nil {
		return "", err
	}
	if p.Offer != "" {
		return "", failure("device already has a pending pairing offer", nil)
	}
	response, err := encodeToken(Token{Version: 1, Kind: "response", PairID: t.PairID, Model: d.Descriptor.Name, Port: p.Name, BindingID: p.BindingID, Certificate: p.Policy.Certificate, Target: t.BindingID, OfferDigest: digest(offer)})
	if err != nil {
		return "", err
	}
	policy := p.Policy
	policy.PeerID, policy.PeerCertificate = t.BindingID, t.Certificate
	policy.Network, policy.Address, policy.Server = "tcp", t.Address, false
	if err := s.Store.SetDevicePeer(ctx, d.ID, p.Name, p.Offer, "", p.Policy, policy); err != nil {
		return "", err
	}
	return response, nil
}

func (s Service) Complete(ctx context.Context, target, response string) error {
	t, err := DecodeToken(response)
	if err != nil {
		return err
	}
	if t.Kind != "response" {
		return failure("expected a device pairing response", nil)
	}
	d, p, err := s.port(ctx, target)
	if err != nil {
		return err
	}
	if err := compatible(d, p, t); err != nil {
		return err
	}
	if p.Offer == "" {
		return failure("device has no pending pairing offer", nil)
	}
	offer, err := DecodeToken(p.Offer)
	if err != nil {
		return err
	}
	if t.Target != p.BindingID || t.PairID != offer.PairID || t.OfferDigest != digest(p.Offer) {
		return failure("device pairing response does not match the pending offer", nil)
	}
	policy := p.Policy
	policy.PeerID, policy.PeerCertificate = t.BindingID, t.Certificate
	return s.Store.SetDevicePeer(ctx, d.ID, p.Name, p.Offer, "", p.Policy, policy)
}

// Cancel restores the locally declared peer before attachment. A cancelled
// offer cannot be completed because its nonce is no longer stored.
func (s Service) Cancel(ctx context.Context, target string) error {
	d, p, err := s.port(ctx, target)
	if err != nil {
		return err
	}
	// Cancelling only the pending offer avoids silently breaking a completed pair.
	if p.Offer == "" {
		return failure("device has no pending pairing offer", nil)
	}
	for _, other := range d.Ports {
		if other.Name != p.Name {
			policy := p.Policy
			policy.PeerID, policy.PeerCertificate = other.BindingID, other.Policy.Certificate
			policy.Network, policy.Address, policy.Server = "unix", "@vmctl-device-"+d.ID, p.Name == d.Descriptor.PortNames()[0]
			return s.Store.SetDevicePeer(ctx, d.ID, p.Name, p.Offer, "", p.Policy, policy)
		}
	}
	return failure("device peer declaration is missing", errors.New("expected exactly two ports"))
}
