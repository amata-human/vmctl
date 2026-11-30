// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/clients/virsh"
)

const (
	username   = "root"
	password   = "redfish"
	systemPath = "/redfish/v1/Systems/1"
	resetPath  = systemPath + "/Actions/ComputerSystem.Reset"
)

type commandRunner func(context.Context, ...string) ([]byte, error)

type config struct {
	port      uint
	virshPath string
}

type redfishHandler struct {
	run    commandRunner
	logger *log.Logger
}

type computerSystem struct {
	ODataID    string `json:"@odata.id"`
	ID         string `json:"Id"`
	Name       string `json:"Name"`
	PowerState string `json:"PowerState"`
}

type bootOverride struct {
	Enabled string `json:"BootSourceOverrideEnabled"`
	Target  string `json:"BootSourceOverrideTarget"`
}

type systemPatch struct {
	Boot *bootOverride `json:"Boot"`
}

type resetRequest struct {
	ResetType string `json:"ResetType"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		if _, writeErr := fmt.Fprintf(os.Stderr, "command-pxe-redfish: %v\n", err); writeErr != nil {
			os.Exit(1)
		}
		os.Exit(1)
	}
}

func run(arguments []string) error {
	settings, err := parseConfig(arguments)
	if err != nil {
		return err
	}
	certificate, err := generateCertificate(time.Now())
	if err != nil {
		return fmt.Errorf("generate HTTPS certificate: %w", err)
	}
	listenAddress := fmt.Sprintf(":%d", settings.port)
	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listenAddress, err)
	}
	tlsListener := tls.NewListener(listener, &tls.Config{
		Certificates: []tls.Certificate{certificate},
		MinVersion:   tls.VersionTLS12,
	})
	logger := log.New(os.Stderr, "command-pxe-redfish: ", log.LstdFlags)
	server := &http.Server{
		Handler:           newRedfishHandler(newVirshRunner(settings.virshPath), logger),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       30 * time.Second,
		ErrorLog:          logger,
	}
	if err := server.Serve(tlsListener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve HTTPS: %w", err)
	}
	return nil
}

func parseConfig(arguments []string) (config, error) {
	settings := config{}
	flags := flag.NewFlagSet("command-pxe-redfish", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.UintVar(&settings.port, "port", 0, "HTTPS listen port")
	flags.StringVar(&settings.virshPath, "virsh-path", "", "virsh-compatible executable")
	if err := flags.Parse(arguments); err != nil {
		return config{}, fmt.Errorf("parse arguments: %w", err)
	}
	if flags.NArg() != 0 {
		return config{}, fmt.Errorf("unexpected positional arguments: %q", flags.Args())
	}
	if settings.port == 0 || settings.port > 65535 {
		return config{}, fmt.Errorf("invalid HTTPS port: %d", settings.port)
	}
	if strings.TrimSpace(settings.virshPath) == "" {
		return config{}, errors.New("virsh-compatible executable is required")
	}
	return settings, nil
}

func newRedfishHandler(runCommand commandRunner, logger *log.Logger) http.Handler {
	return &redfishHandler{run: runCommand, logger: logger}
}

func (handler *redfishHandler) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	if !authorized(request) {
		response.Header().Set("WWW-Authenticate", `Basic realm="command-pxe"`)
		http.Error(response, "authentication required", http.StatusUnauthorized)
		return
	}

	switch {
	case request.Method == http.MethodGet && request.URL.Path == systemPath:
		handler.getSystem(response, request)
	case request.Method == http.MethodPatch && request.URL.Path == systemPath:
		handler.patchSystem(response, request)
	case request.Method == http.MethodPost && request.URL.Path == resetPath:
		handler.resetSystem(response, request)
	default:
		http.NotFound(response, request)
	}
}

func authorized(request *http.Request) bool {
	providedUser, providedPassword, ok := request.BasicAuth()
	userMatches := subtle.ConstantTimeCompare([]byte(providedUser), []byte(username)) == 1
	passwordMatches := subtle.ConstantTimeCompare([]byte(providedPassword), []byte(password)) == 1
	return ok && userMatches && passwordMatches
}

func (handler *redfishHandler) getSystem(response http.ResponseWriter, request *http.Request) {
	output, err := handler.run(request.Context(), "--connect", "vm:///system", "domstate", "power-target")
	if err != nil {
		handler.logger.Printf("read power state: %v", err)
		http.Error(response, "power state unavailable", http.StatusBadGateway)
		return
	}

	var powerState string
	switch strings.TrimSpace(string(output)) {
	case "running":
		powerState = "On"
	case "shut off":
		powerState = "Off"
	default:
		http.Error(response, "power backend returned an invalid state", http.StatusBadGateway)
		return
	}
	handler.writeJSON(response, computerSystem{
		ODataID: systemPath, ID: "1", Name: "Command PXE target", PowerState: powerState,
	})
}

func (handler *redfishHandler) patchSystem(response http.ResponseWriter, request *http.Request) {
	var patch systemPatch
	if err := decodeRequest(response, request, &patch); err != nil {
		http.Error(response, "invalid boot override", http.StatusBadRequest)
		return
	}
	if patch.Boot == nil || patch.Boot.Enabled != "Once" || patch.Boot.Target != "Pxe" {
		http.Error(response, "only a one-shot PXE override is supported", http.StatusBadRequest)
		return
	}
	if err := handler.armNetworkBoot(request.Context()); err != nil {
		handler.logger.Printf("arm one-shot network boot: %v", err)
		http.Error(response, "boot override failed", http.StatusBadGateway)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *redfishHandler) armNetworkBoot(ctx context.Context) (returnErr error) {
	current, err := handler.run(ctx, "--connect", "vm:///system", "dumpxml", "--inactive", "power-target")
	if err != nil {
		return fmt.Errorf("read current boot order: %w", err)
	}
	if !strings.Contains(string(current), "<domain") {
		return errors.New("current boot order is not domain XML")
	}

	definition, err := os.CreateTemp("", "command-pxe-domain-*.xml")
	if err != nil {
		return fmt.Errorf("create temporary domain XML: %w", err)
	}
	definitionPath := definition.Name()
	closed := false
	defer func() {
		if !closed {
			returnErr = errors.Join(returnErr, definition.Close())
		}
		if removeErr := os.Remove(definitionPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			returnErr = errors.Join(returnErr, fmt.Errorf("remove temporary domain XML: %w", removeErr))
		}
	}()
	const networkDefinition = "<domain type=\"vm\"><name>power-target</name><os><boot dev=\"network\"/><boot dev=\"hd\"/></os></domain>\n"
	if _, err := io.WriteString(definition, networkDefinition); err != nil {
		return fmt.Errorf("write temporary domain XML: %w", err)
	}
	closeErr := definition.Close()
	closed = true
	if closeErr != nil {
		return fmt.Errorf("close temporary domain XML: %w", closeErr)
	}
	if _, err := handler.run(ctx, "--connect", "vm:///system", "define", definitionPath); err != nil {
		return fmt.Errorf("apply one-shot network boot: %w", err)
	}
	return nil
}

func (handler *redfishHandler) resetSystem(response http.ResponseWriter, request *http.Request) {
	var reset resetRequest
	if err := decodeRequest(response, request, &reset); err != nil {
		http.Error(response, "invalid reset request", http.StatusBadRequest)
		return
	}
	if reset.ResetType != "ForceRestart" {
		http.Error(response, "only ForceRestart is supported", http.StatusBadRequest)
		return
	}
	if _, err := handler.run(request.Context(), "--connect", "vm:///system", "reset", "power-target"); err != nil {
		handler.logger.Printf("reset power target: %v", err)
		http.Error(response, "power reset failed", http.StatusBadGateway)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func decodeRequest(response http.ResponseWriter, request *http.Request, destination any) error {
	decoder := json.NewDecoder(http.MaxBytesReader(response, request.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request contains trailing JSON")
	}
	return nil
}

func (handler *redfishHandler) writeJSON(response http.ResponseWriter, value any) {
	response.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(response).Encode(value); err != nil {
		handler.logger.Printf("write JSON response: %v", err)
	}
}

func newVirshRunner(path string) commandRunner {
	client := virsh.NewLive(path)
	return func(ctx context.Context, arguments ...string) ([]byte, error) {
		return client.Run(ctx, arguments...)
	}
}

func generateCertificate(now time.Time) (tls.Certificate, error) {
	privateKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("generate private key: %w", err)
	}
	serialLimit := new(big.Int).Lsh(big.NewInt(1), 128)
	serial, err := rand.Int(rand.Reader, serialLimit)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("generate serial number: %w", err)
	}
	template := x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "command-pxe-bmc"},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost", "command-pxe-bmc"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("10.78.0.3")},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("create certificate: %w", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(privateKey)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("marshal private key: %w", err)
	}
	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	certificate, err := tls.X509KeyPair(certificatePEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("load certificate: %w", err)
	}
	return certificate, nil
}
