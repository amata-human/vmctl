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
	username                    = "root"
	password                    = "redfish"
	systemPath                  = "/redfish/v1/Systems/1"
	resetPath                   = systemPath + "/Actions/ComputerSystem.Reset"
	disconnectAfterCommitHeader = "X-VM-Test-Disconnect-After-Commit"
)

type commandRunner func(context.Context, ...string) ([]byte, error)

type config struct {
	port            uint
	machineRole     string
	stateBackend    string
	hardwareProfile string
	dpuCount        uint
	instanceIndex   uint
	dpuIndex        uint
	libvirtDomain   string
	libvirtURI      string
	virshPath       string
	stateFile       string
	dpuBMCFirmware  string
	dpuUEFIFirmware string
	dpuBSPFirmware  string
	dpuCECFirmware  string
	dpuNICFirmware  string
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

type resetRequest struct {
	ResetType string `json:"ResetType"`
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "vm-library-redfish: %v\n", err)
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
	logger := log.New(os.Stderr, "vm-library-redfish: ", log.LstdFlags)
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
	flags := flag.NewFlagSet("vm-library-redfish", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.UintVar(&settings.port, "port", 0, "HTTPS listen port")
	flags.StringVar(&settings.machineRole, "machine-role", "", "machine role")
	flags.StringVar(&settings.stateBackend, "state-backend", "", "state backend")
	flags.StringVar(&settings.hardwareProfile, "hardware-profile", "", "hardware profile")
	flags.UintVar(&settings.dpuCount, "dpu-count", 0, "DPU count")
	flags.UintVar(&settings.instanceIndex, "instance-index", 0, "instance index")
	flags.UintVar(&settings.dpuIndex, "dpu-index", 0, "DPU index")
	flags.StringVar(&settings.libvirtDomain, "libvirt-domain", "", "power target")
	flags.StringVar(&settings.libvirtURI, "libvirt-uri", "", "libvirt-compatible URI")
	flags.StringVar(&settings.virshPath, "virsh-path", "", "virsh-compatible executable")
	// This power-only fixture accepts the shared launcher's account storage option.
	// Account persistence is tested against the real Rust mock.
	flags.StringVar(&settings.stateFile, "state-file", "", "BMC state storage path")
	flags.StringVar(&settings.dpuBMCFirmware, "dpu-bmc-firmware", "", "DPU BMC firmware")
	flags.StringVar(&settings.dpuUEFIFirmware, "dpu-uefi-firmware", "", "DPU UEFI firmware")
	flags.StringVar(&settings.dpuBSPFirmware, "dpu-bsp-firmware", "", "DPU BSP firmware")
	flags.StringVar(&settings.dpuCECFirmware, "dpu-cec-firmware", "", "DPU CEC firmware")
	flags.StringVar(&settings.dpuNICFirmware, "dpu-nic-firmware", "", "DPU NIC firmware")
	if err := flags.Parse(arguments); err != nil {
		return config{}, fmt.Errorf("parse bmc-mock arguments: %w", err)
	}
	if flags.NArg() != 0 {
		return config{}, fmt.Errorf("unexpected positional bmc-mock arguments: %q", flags.Args())
	}
	if settings.port == 0 || settings.port > 65535 {
		return config{}, fmt.Errorf("invalid bmc-mock port: %d", settings.port)
	}
	if settings.machineRole != "host" {
		return config{}, fmt.Errorf("invalid bmc-mock machine role: %q", settings.machineRole)
	}
	if settings.stateBackend != "libvirt" {
		return config{}, fmt.Errorf("invalid bmc-mock state backend: %q", settings.stateBackend)
	}
	if settings.hardwareProfile == "" {
		return config{}, errors.New("bmc-mock hardware profile is required")
	}
	if settings.libvirtDomain != "power-target" {
		return config{}, fmt.Errorf("invalid bmc-mock power target: %q", settings.libvirtDomain)
	}
	if settings.libvirtURI != "vm:///system" {
		return config{}, fmt.Errorf("invalid bmc-mock libvirt-compatible URI: %q", settings.libvirtURI)
	}
	if settings.virshPath != "/usr/local/libexec/vm-bmc-virsh" {
		return config{}, fmt.Errorf("invalid bmc-mock virsh path: %q", settings.virshPath)
	}
	if settings.dpuCount == 0 && (settings.dpuBMCFirmware != "" || settings.dpuUEFIFirmware != "" || settings.dpuBSPFirmware != "" || settings.dpuCECFirmware != "" || settings.dpuNICFirmware != "") {
		return config{}, errors.New("DPU firmware options require at least one DPU")
	}
	if settings.dpuCount > 0 && (settings.dpuBMCFirmware == "" || settings.dpuUEFIFirmware == "" || settings.dpuBSPFirmware == "" || settings.dpuCECFirmware == "" || settings.dpuNICFirmware == "") {
		return config{}, errors.New("bmc-mock DPU firmware versions are required")
	}
	return settings, nil
}

func newRedfishHandler(runCommand commandRunner, logger *log.Logger) http.Handler {
	return &redfishHandler{run: runCommand, logger: logger}
}

func (handler *redfishHandler) ServeHTTP(response http.ResponseWriter, request *http.Request) {
	if !authorized(request) {
		response.Header().Set("WWW-Authenticate", `Basic realm="bmc-redfish-power"`)
		http.Error(response, "authentication required", http.StatusUnauthorized)
		return
	}

	switch {
	case request.Method == http.MethodGet && request.URL.Path == systemPath:
		handler.getSystem(response, request)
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
		ODataID:    systemPath,
		ID:         "1",
		Name:       "Integration power target",
		PowerState: powerState,
	})
}

func (handler *redfishHandler) resetSystem(response http.ResponseWriter, request *http.Request) {
	decoder := json.NewDecoder(http.MaxBytesReader(response, request.Body, 4096))
	decoder.DisallowUnknownFields()
	var reset resetRequest
	if err := decoder.Decode(&reset); err != nil {
		http.Error(response, "invalid reset request", http.StatusBadRequest)
		return
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		http.Error(response, "invalid reset request", http.StatusBadRequest)
		return
	}
	verb := ""
	switch reset.ResetType {
	case "ForceRestart":
		verb = "reset"
	case "GracefulRestart":
		verb = "reboot"
	case "ForceOff":
		verb = "destroy"
	case "GracefulShutdown":
		verb = "shutdown"
	case "On":
		verb = "start"
	default:
		http.Error(response, "reset type is not supported", http.StatusBadRequest)
		return
	}
	if _, err := handler.run(request.Context(), "--connect", "vm:///system", verb, "power-target"); err != nil {
		handler.logger.Printf("reset power target: %v", err)
		http.Error(response, "power reset failed", http.StatusBadGateway)
		return
	}
	if request.Header.Get(disconnectAfterCommitHeader) == "1" {
		select {
		case <-request.Context().Done():
			return
		case <-time.After(2 * time.Second):
		}
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *redfishHandler) writeJSON(response http.ResponseWriter, value computerSystem) {
	payload, err := json.Marshal(value)
	if err != nil {
		http.Error(response, "encode response", http.StatusInternalServerError)
		return
	}
	response.Header().Set("Content-Type", "application/json")
	if _, err := response.Write(payload); err != nil {
		handler.logger.Printf("write response: %v", err)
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
		Subject:      pkix.Name{CommonName: "library-bmc"},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"localhost", "library-bmc"},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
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
