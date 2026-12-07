// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package virsh

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
)

const (
	HostCID              uint32 = 2
	PowerPort            uint32 = 4051
	PowerTargetDomain           = "power-target"
	powerRequestTimeout         = 90 * time.Second
	maximumPowerResponse        = 4 << 10
	maximumDomainXML            = 64 << 10
)

type Dialer interface {
	DialContext(context.Context, uint32, uint32) (net.Conn, error)
}

type Client struct {
	ShowAcknowledgment bool
	Dialer             Dialer
	HTTPClient         HTTPDoer
	HostCID            uint32
	Port               uint32
	MediaPort          uint32
	Deadline           time.Duration
	// MediaSlotsPath records which medium backs each BMC virtual media target.
	// Empty selects a file in the system temporary directory.
	MediaSlotsPath string
	// GracefulRestartForceAfter opts this BMC into escalating its own accepted
	// GracefulRestart to ForceRestart (see GracefulRestartForceAfterEnv).
	// Zero leaves GracefulRestart unchanged.
	GracefulRestartForceAfter time.Duration
	// StartEscalation starts the watcher for an accepted GracefulRestart.
	StartEscalation EscalationStarter
	// EscalationPollInterval and Now are test seams for the watcher.
	EscalationPollInterval time.Duration
	Now                    func() time.Time
}

type powerRequest struct {
	Version     int    `json:"version,omitempty"`
	MediaID     string `json:"media_id,omitempty"`
	Operation   string `json:"operation"`
	OperationID string `json:"operation_id,omitempty"`
	Action      string `json:"action,omitempty"`
	BootDevice  string `json:"boot_device,omitempty"`
}

type powerResponse struct {
	TPMClearPending bool            `json:"tpm_clear_pending,omitempty"`
	Version         int             `json:"version,omitempty"`
	Selection       *BootSelection  `json:"selection,omitempty"`
	PowerState      string          `json:"power_state,omitempty"`
	BootDevice      string          `json:"boot_device,omitempty"`
	Operation       *PowerOperation `json:"operation,omitempty"`
	Error           string          `json:"error,omitempty"`
}

// PowerOperation is the durable host power operation observed by its BMC.
type PowerOperation struct {
	ID                 string                 `json:"id"`
	SourceBMCMachineID string                 `json:"source_bmc_machine_id"`
	TargetMachineID    string                 `json:"target_machine_id"`
	Action             string                 `json:"action"`
	Status             string                 `json:"status"`
	Phase              string                 `json:"phase,omitempty"`
	RetryOfOperationID string                 `json:"retry_of_operation_id,omitempty"`
	SupersededByID     string                 `json:"superseded_by_operation_id,omitempty"`
	Failure            *PowerOperationFailure `json:"failure,omitempty"`
	RecommendedAction  string                 `json:"recommended_action,omitempty"`
}

type PowerOperationFailure struct {
	Code    string `json:"code"`
	Summary string `json:"summary"`
}

// BootSelection describes pending intent and an independent reserved restart.
// These are BMC vsock values, not libvirt disk names or UEFI device paths.
type BootSelection struct {
	Pending  BootSource   `json:"pending"`
	Reserved *BootSource  `json:"reserved,omitempty"`
	Attempt  *BootAttempt `json:"attempt,omitempty"`
}

type BootSource struct {
	Device  string `json:"boot_device"`
	MediaID string `json:"media_id,omitempty"`
}

type BootAttempt struct {
	MediaID string `json:"media_id"`
	State   string `json:"state"`
}

type command struct {
	verboseReset    bool
	request         powerRequest
	renderState     bool
	renderOperation bool
	renderXML       bool
	domainXML       string
	renderSelection bool
	media           *mediaCommand
}

func (c Client) Run(ctx context.Context, arguments []string) (stdout string, returnErr error) {
	command, err := parseCommand(arguments)
	if err != nil {
		return "", err
	}
	if command.domainXML != "" {
		bootDevice, readErr := bootDeviceFromDomainXML(command.domainXML)
		if readErr != nil {
			return "", readErr
		}
		command.request.BootDevice = bootDevice
		if bootDevice == "media" {
			mediaID, mediaErr := c.bootMediaID(ctx)
			if mediaErr != nil {
				return "", mediaErr
			}
			// vmctl refuses to replace a pending selection (e.g. the provisioning network
			// boot); a Redfish one-time CD boot replaces it, so cancel it first.
			if _, cancelErr := c.Run(ctx, []string{"boot-default", PowerTargetDomain}); cancelErr != nil {
				return "", cancelErr
			}
			command.request = powerRequest{Version: 1, Operation: "set_boot_media", MediaID: mediaID}
		}
	}
	if command.media != nil {
		return c.runMediaCommand(ctx, *command.media)
	}
	if c.Dialer == nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virsh shim is unavailable"}
	}
	hostCID := c.HostCID
	if hostCID == 0 {
		hostCID = HostCID
	}
	port := c.Port
	if port == 0 {
		port = PowerPort
	}
	deadline := c.Deadline
	if deadline <= 0 {
		deadline = powerRequestTimeout
	}
	requestCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	connection, err := c.Dialer.DialContext(requestCtx, hostCID, port)
	if err != nil {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "BMC power socket cannot be connected",
			Fields: []diagnostic.Field{{Label: "host vsock endpoint", Value: fmt.Sprintf("%d:%d", hostCID, port)}}, Cause: err,
		}
	}
	defer func() {
		if closeErr := connection.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power socket cannot be closed", Cause: closeErr})
		}
	}()
	if err := connection.SetDeadline(time.Now().Add(deadline)); err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power socket deadline cannot be set", Cause: err}
	}
	if err := json.NewEncoder(connection).Encode(command.request); err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power request cannot be sent", Cause: err}
	}
	decoder := json.NewDecoder(io.LimitReader(connection, maximumPowerResponse+1))
	var response powerResponse
	if err := decoder.Decode(&response); err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power response cannot be read", Cause: err}
	}
	if decoder.InputOffset() > maximumPowerResponse {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC power response is too large"}
	}
	if response.Error != "" {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "BMC power request was rejected",
			Fields: []diagnostic.Field{{Label: "daemon response", Value: response.Error}},
		}
	}
	if command.request.Operation == "set_boot_media" && !command.renderSelection {
		return "", validateBootSelectionResponse(command.request, response)
	}
	if command.request.Operation == "stage_tpm_clear" && (response.Version != 1 || !response.TPMClearPending) {
		return "", fmt.Errorf("daemon did not acknowledge pending TPM clear")
	}
	if command.renderSelection {
		if err := validateBootSelectionResponse(command.request, response); err != nil {
			return "", err
		}
		encoded, err := json.Marshal(response.Selection)
		if err != nil {
			return "", &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "BMC boot selection cannot be encoded", Cause: err}
		}
		return string(encoded) + "\n", nil
	}
	if command.renderOperation {
		return renderPowerOperation(command.request, response)
	}
	if command.renderXML {
		return renderDomainXML(response.BootDevice)
	}
	if command.request.Operation == "apply" && command.request.Action == "GracefulRestart" {
		return "", c.armGracefulRestartEscalation(ctx)
	}
	if command.request.Action == "ForceRestart" && (c.ShowAcknowledgment || command.verboseReset) {
		return "Reset request accepted for power-target.\n", nil
	}
	if !command.renderState {
		return "", nil
	}
	switch response.PowerState {
	case "on":
		return "running\n", nil
	case "off":
		return "shut off\n", nil
	default:
		return "", &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "BMC power response is invalid",
			Fields: []diagnostic.Field{{Label: "received power state", Value: response.PowerState}},
		}
	}
}

func parseCommand(arguments []string) (command, error) {
	remaining := append([]string(nil), arguments...)
	if len(remaining) >= 2 && (remaining[0] == "--connect" || remaining[0] == "-c") {
		if remaining[1] != "vm:///system" {
			return command{}, invalidArguments("connection URI must be vm:///system")
		}
		remaining = remaining[2:]
	}
	// bmc-mock reads the saved definition (--inactive) and, while the target
	// runs, the live one. The vm daemon keeps one definition for both.
	if len(remaining) >= 2 && remaining[0] == "dumpxml" && (len(remaining) == 2 || len(remaining) == 3 && remaining[1] == "--inactive") {
		if remaining[len(remaining)-1] != PowerTargetDomain {
			return command{}, invalidArguments("domain must be " + PowerTargetDomain)
		}
		return command{request: powerRequest{Operation: "boot_device"}, renderXML: true}, nil
	}
	if len(remaining) == 2 && remaining[0] == "define" {
		if strings.TrimSpace(remaining[1]) == "" {
			return command{}, invalidArguments("domain XML path is required")
		}
		return command{request: powerRequest{Operation: "set_boot_device"}, domainXML: remaining[1]}, nil
	}
	if len(remaining) == 3 && remaining[0] == "boot-once-media" {
		if remaining[1] != PowerTargetDomain || strings.TrimSpace(remaining[2]) == "" {
			return command{}, invalidArguments("boot-once-media requires power-target and an exact media ID")
		}
		return command{request: powerRequest{Version: 1, Operation: "set_boot_media", MediaID: remaining[2]}, renderSelection: true}, nil
	}
	if len(remaining) >= 2 && len(remaining) <= 3 && remaining[0] == "power-query" {
		if remaining[1] != PowerTargetDomain {
			return command{}, invalidArguments("domain must be " + PowerTargetDomain)
		}
		request := powerRequest{Version: 2, Operation: "query"}
		if len(remaining) == 3 {
			if strings.TrimSpace(remaining[2]) == "" {
				return command{}, invalidArguments("operation ID cannot be empty")
			}
			request.OperationID = remaining[2]
		}
		return command{request: request, renderOperation: true}, nil
	}
	if len(remaining) == 3 && remaining[0] == "domblklist" && remaining[1] == "--details" {
		if remaining[2] != PowerTargetDomain {
			return command{}, invalidArguments("domain must be " + PowerTargetDomain)
		}
		return command{media: &mediaCommand{operation: mediaList}}, nil
	}
	if len(remaining) == 4 && remaining[0] == "detach-disk" && remaining[3] == "--persistent" {
		if remaining[1] != PowerTargetDomain {
			return command{}, invalidArguments("domain must be " + PowerTargetDomain)
		}
		if !validMediaTarget(remaining[2]) {
			return command{}, invalidArguments("virtual media target must be " + OSMediaTarget + " or " + ConfigMediaTarget)
		}
		return command{media: &mediaCommand{operation: mediaDetach, target: remaining[2]}}, nil
	}
	if len(remaining) == 4 && remaining[0] == "attach-device" && remaining[3] == "--persistent" {
		if remaining[1] != PowerTargetDomain {
			return command{}, invalidArguments("domain must be " + PowerTargetDomain)
		}
		if strings.TrimSpace(remaining[2]) == "" {
			return command{}, invalidArguments("virtual media XML path is required")
		}
		return command{media: &mediaCommand{operation: mediaAttach, deviceXML: remaining[2]}}, nil
	}
	// bmc-mock changes media in place with update-device and creates a missing
	// CD-ROM with attach-device, both with libvirt's configuration flags.
	if len(remaining) >= 4 && (remaining[0] == "update-device" || remaining[0] == "attach-device") {
		if remaining[1] != PowerTargetDomain {
			return command{}, invalidArguments("domain must be " + PowerTargetDomain)
		}
		if strings.TrimSpace(remaining[2]) == "" {
			return command{}, invalidArguments("virtual media XML path is required")
		}
		if err := validateDeviceConfigurationFlags(remaining[0], remaining[3:]); err != nil {
			return command{}, err
		}
		operation := mediaUpdate
		if remaining[0] == "attach-device" {
			operation = mediaAttachEmpty
		}
		return command{media: &mediaCommand{operation: operation, deviceXML: remaining[2]}}, nil
	}
	if len(remaining) == 3 && remaining[0] == "reset" && remaining[1] == "--verbose" && remaining[2] == PowerTargetDomain {
		return command{request: powerRequest{Operation: "apply", Action: "ForceRestart"}, verboseReset: true}, nil
	}
	if len(remaining) != 2 {
		return command{}, invalidArguments("expected one power command and the bound domain")
	}
	if remaining[1] != PowerTargetDomain {
		return command{}, invalidArguments("domain must be " + PowerTargetDomain)
	}
	request := powerRequest{Operation: "apply"}
	switch remaining[0] {
	case "tpm-clear-on-reset":
		return command{request: powerRequest{Version: 1, Operation: "stage_tpm_clear"}}, nil
	case "boot-selection":
		return command{request: powerRequest{Version: 1, Operation: "boot_selection"}, renderSelection: true}, nil
	case "boot-once-network":
		return command{request: powerRequest{Operation: "set_boot_device", BootDevice: "network"}}, nil
	case "boot-default":
		return command{request: powerRequest{Operation: "set_boot_device", BootDevice: "disk"}}, nil
	case "domstate":
		request.Operation = "state"
		return command{request: request, renderState: true}, nil
	case "start":
		request.Action = "On"
	case "shutdown":
		request.Action = "GracefulShutdown"
	case "destroy":
		request.Action = "ForceOff"
	case "reboot":
		request.Action = "GracefulRestart"
	case "reset":
		request.Action = "ForceRestart"
	default:
		return command{}, invalidArguments("unsupported command " + remaining[0])
	}
	return command{request: request}, nil
}

func renderPowerOperation(request powerRequest, response powerResponse) (string, error) {
	invalid := func(reason string) (string, error) {
		return "", &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "BMC power operation response is invalid",
			Fields: []diagnostic.Field{{Label: "reason", Value: reason}},
		}
	}
	if response.Version != 2 {
		return invalid("unsupported protocol version")
	}
	switch response.PowerState {
	case "on", "off", "unknown":
	default:
		return invalid("invalid physical power state")
	}
	operation := response.Operation
	if operation == nil {
		if request.Operation == "query" && request.OperationID == "" {
			encoded, err := json.Marshal(response)
			if err != nil {
				return "", &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "BMC power query cannot be encoded", Cause: err}
			}
			return string(encoded) + "\n", nil
		}
		return invalid("operation record is missing")
	}
	if operation.ID == "" || operation.SourceBMCMachineID == "" || operation.TargetMachineID == "" {
		return invalid("operation identity is incomplete")
	}
	switch operation.Action {
	case "On", "ForceOn", "ForceOff", "GracefulShutdown", "GracefulRestart", "ForceRestart", "PowerCycle", "ACPowerCycle":
	default:
		return invalid("operation action is unsupported")
	}
	switch operation.Status {
	case "accepted", "running", "succeeded", "failed", "canceled", "superseded":
	default:
		return invalid("operation status is unsupported")
	}
	if request.Action != "" && operation.Action != request.Action {
		return invalid("operation action does not match the request")
	}
	if request.OperationID != "" && operation.ID != request.OperationID {
		return invalid("operation ID does not match the query")
	}
	if operation.Status == "failed" {
		if operation.Failure == nil || operation.Failure.Code == "" || operation.Failure.Summary == "" {
			return invalid("failed operation has no failure")
		}
	} else if operation.Failure != nil {
		return invalid("non-failed operation contains a failure")
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "BMC power operation cannot be encoded", Cause: err}
	}
	return string(encoded) + "\n", nil
}

func validateBootSelectionResponse(request powerRequest, response powerResponse) error {
	invalid := func() error {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC boot selection response is invalid or unsupported"}
	}
	if response.Version != 1 || response.Selection == nil {
		return invalid()
	}
	sources := []BootSource{response.Selection.Pending}
	if response.Selection.Reserved != nil {
		sources = append(sources, *response.Selection.Reserved)
	}
	for _, source := range sources {
		switch source.Device {
		case "disk", "network":
			if source.MediaID != "" {
				return invalid()
			}
		case "media":
			if source.MediaID == "" {
				return invalid()
			}
		default:
			return invalid()
		}
	}
	if attempt := response.Selection.Attempt; attempt != nil &&
		(attempt.MediaID == "" || attempt.State != "started" && attempt.State != "uncertain") {
		return invalid()
	}
	if request.Operation == "set_boot_media" && (response.Selection.Pending.Device != "media" || response.Selection.Pending.MediaID != request.MediaID) {
		return invalid()
	}
	return nil
}

type domainDefinition struct {
	XMLName xml.Name `xml:"domain"`
	OS      struct {
		Boot []struct {
			Device string `xml:"dev,attr"`
		} `xml:"boot"`
	} `xml:"os"`
}

func bootDeviceFromDomainXML(path string) (bootDevice string, returnErr error) {
	file, err := os.Open(path) // #nosec G304 -- path is the explicit domain XML supplied to virsh define
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC domain XML cannot be read", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil {
			returnErr = errors.Join(returnErr, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC domain XML cannot be closed", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: closeErr})
		}
	}()
	info, err := file.Stat()
	if err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC domain XML cannot be inspected", Fields: []diagnostic.Field{{Label: "expected path", Value: path}}, Cause: err}
	}
	if info.Size() > maximumDomainXML {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC domain XML is too large"}
	}
	decoder := xml.NewDecoder(io.LimitReader(file, maximumDomainXML+1))
	var definition domainDefinition
	if err := decoder.Decode(&definition); err != nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC domain XML is invalid", Cause: err}
	}
	for {
		token, trailingErr := decoder.Token()
		if trailingErr == io.EOF {
			break
		}
		if trailingErr != nil {
			return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC domain XML is invalid", Cause: trailingErr}
		}
		if characters, ok := token.(xml.CharData); ok && strings.TrimSpace(string(characters)) == "" {
			continue
		}
		if _, ok := token.(xml.Comment); ok {
			continue
		}
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC domain XML is invalid", Cause: errors.New("domain XML contains trailing data")}
	}
	if len(definition.OS.Boot) == 0 {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC domain XML has no boot device"}
	}
	for _, boot := range definition.OS.Boot {
		switch boot.Device {
		case "network", "hd", "cdrom":
		default:
			return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC domain XML boot device is not supported", Fields: []diagnostic.Field{{Label: "received boot device", Value: boot.Device}}}
		}
	}
	switch definition.OS.Boot[0].Device {
	case "network":
		return "network", nil
	case "cdrom":
		return "media", nil
	}
	return "disk", nil
}

// bootMediaID selects the medium for a one-time CD boot: the operating-system
// target's medium, or the configuration target's when only that one is inserted.
func (c Client) bootMediaID(ctx context.Context) (string, error) {
	listed, err := c.sendMediaRequest(ctx, mediaRequest{Version: mediaProtocolVersion, Operation: "list"}, nil)
	if err != nil {
		return "", err
	}
	if listed.Media == nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC virtual media list response is invalid"}
	}
	slots, err := loadMediaSlots(c.mediaSlotsFile())
	if err != nil {
		return "", err
	}
	for _, target := range []string{OSMediaTarget, ConfigMediaTarget} {
		for _, device := range *listed.Media {
			if device.ID != "" && device.Inserted && slots.targetFor(device.ID) == target {
				return device.ID, nil
			}
		}
	}
	return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "BMC CD boot requires inserted virtual media",
		Hint: "insert the operating-system or configuration CD before selecting a CD boot"}
}

// validateDeviceConfigurationFlags accepts the flag sets bmc-mock sends with
// update-device and attach-device. The daemon keeps one media state, so each
// set changes the same medium.
func validateDeviceConfigurationFlags(command string, flags []string) error {
	switch received := strings.Join(flags, " "); received {
	case "--config", "--live", "--live --config":
		return nil
	default:
		return &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "BMC virsh command is invalid",
			Fields: []diagnostic.Field{
				{Label: "reason", Value: command + " flags must be --config, --live, or --live --config"},
				{Label: "received flags", Value: received},
			},
		}
	}
}

func renderDomainXML(bootDevice string) (string, error) {
	var boot string
	switch bootDevice {
	case "disk":
		boot = "    <boot dev=\"hd\"/>\n"
	case "network":
		boot = "    <boot dev=\"network\"/>\n    <boot dev=\"hd\"/>\n"
	case "media":
		boot = "    <boot dev=\"cdrom\"/>\n    <boot dev=\"hd\"/>\n"
	default:
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "BMC boot device response is invalid", Fields: []diagnostic.Field{{Label: "received boot device", Value: bootDevice}}}
	}
	return "<domain type=\"vm\">\n  <name>" + PowerTargetDomain + "</name>\n  <os>\n" + boot + "  </os>\n" + renderMediaDevices() + "</domain>\n", nil
}

func invalidArguments(reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "BMC virsh command is invalid",
		Fields: []diagnostic.Field{{Label: "reason", Value: strings.TrimSpace(reason)}},
	}
}
