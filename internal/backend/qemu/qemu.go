// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

// Package qemu adapts VM domain values and diagnostics to the isolated QEMU
// tool client.
package qemu

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/NVIDIA/vmctl/internal/backend"
	"github.com/NVIDIA/vmctl/internal/bootselection"
	toolqemu "github.com/NVIDIA/vmctl/internal/clients/qemu"
	"github.com/NVIDIA/vmctl/internal/devicecore/transport"
	"github.com/NVIDIA/vmctl/internal/deviceipc"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/logging"
	"github.com/NVIDIA/vmctl/internal/pciplan"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type Backend struct {
	resolveRuntime func(context.Context, *domain.QEMURuntime) (*domain.QEMURuntime, error)
	Client         toolqemu.Client
	Config         vmdconfig.VMDConfig
}

func (b *Backend) Version(ctx context.Context, architecture string) (string, error) {
	if live, ok := b.tool().(*toolqemu.Live); ok {
		selected, err := b.selectRuntime(ctx, nil)
		if err != nil {
			return "", err
		}
		return live.LaunchVersion(ctx, toolqemu.StartRequest{Architecture: architecture, QEMU: selected})
	}
	client, ok := b.tool().(interface {
		Version(context.Context, string) (string, error)
	})
	if !ok {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU version inspection is unavailable"}
	}
	return client.Version(ctx, architecture)
}

var errInvalidPIDFile = toolqemu.ErrInvalidPIDFile

func New(runtimeDir string, configs ...vmdconfig.VMDConfig) *Backend {
	return &Backend{Client: toolqemu.NewLive(runtimeDir), Config: backendConfig(configs)}
}

func NewWithClient(client toolqemu.Client, configs ...vmdconfig.VMDConfig) *Backend {
	return &Backend{Client: client, Config: backendConfig(configs)}
}

func backendConfig(configs []vmdconfig.VMDConfig) vmdconfig.VMDConfig {
	if len(configs) > 0 && configs[0] != (vmdconfig.VMDConfig{}) {
		return configs[0]
	}
	return vmdconfig.Default()
}

func (b *Backend) PrepareStart(ctx context.Context, machine domain.Machine, attachment domain.NetworkAttachment, options backend.StartOptions) (*domain.Runtime, error) {
	machine = withBootMedia(machine, options)
	planner, ok := b.tool().(toolqemu.StartPlanner)
	if !ok {
		return nil, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine runtime launch cannot be prepared",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   "use a QEMU runtime that supports durable launch preparation",
		}
	}
	generation, err := identifier.NewCompact()
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine runtime generation cannot be created", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: err}
	}
	request := startRequest(machine, attachment, options)
	request.Generation = generation
	if _, live := b.tool().(*toolqemu.Live); live {
		request.QEMU, err = b.selectRuntime(ctx, request.QEMU)
		if err != nil {
			return nil, err
		}
		if request.QEMU != nil {
			request.MachineType, err = b.tool().(*toolqemu.Live).ResolveMachineType(ctx, request.Architecture, request.MachineType, request.QEMU.Directory)
			if err != nil {
				return nil, err
			}
			request.QEMU.MachineType = request.MachineType
		}
	}
	runtime, err := planner.PlanStart(ctx, request)
	if err != nil {
		return nil, startDiagnostic(machine, err)
	}
	prepared := runtimeResult(runtime, attachment)
	if prepared != nil {
		prepared.VolumeAttachments = &domain.RuntimeVolumeAttachments{Volumes: append([]domain.VolumeAttachment(nil), machine.Volumes...)}
		prepared.Phase = domain.RuntimePrepared
		for index := range prepared.NICs {
			prepared.NICs[index].Phase = domain.RuntimeNICPrepared
		}
	}
	return prepared, nil
}

type serialClient interface {
	OpenSerial(toolqemu.Target) (io.ReadCloser, error)
}

type consoleClient interface {
	ConnectSerial(context.Context, toolqemu.Target) (io.ReadWriteCloser, error)
}

func (b *Backend) tool() toolqemu.Client {
	if b.Client != nil {
		return b.Client
	}
	return toolqemu.NewLive("")
}

func (b *Backend) OpenConsole(machine domain.Machine) (io.ReadCloser, error) {
	client, ok := b.tool().(serialClient)
	if !ok {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine serial console is unavailable", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Hint: "start or restart the machine with a QEMU backend that records its serial console"}
	}
	target, targetErr := runtimeTarget(machine)
	if targetErr != nil {
		return nil, targetErr
	}
	reader, err := client.OpenSerial(target)
	if err == nil {
		return reader, nil
	}
	fields := []diagnostic.Field{{Label: "machine", Value: machine.Name}}
	var path *toolqemu.PathError
	if errors.As(err, &path) {
		fields = append(fields, diagnostic.Field{Label: "expected path", Value: path.Path})
	}
	code := diagnostic.CodeUnavailable
	if errors.Is(err, os.ErrNotExist) {
		code = diagnostic.CodeNotFound
	} else if errors.Is(err, os.ErrPermission) || errors.Is(err, toolqemu.ErrUnsafeRuntimeDirectory) {
		code = diagnostic.CodePermission
	}
	return nil, &diagnostic.Error{
		Code: code, Summary: "machine serial console is unavailable", Fields: fields,
		Hint: "start or restart the machine to create a managed serial console log", Cause: err,
	}
}

func (b *Backend) ConnectConsole(ctx context.Context, machine domain.Machine) (io.ReadWriteCloser, error) {
	client, ok := b.tool().(consoleClient)
	if !ok {
		return nil, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine interactive console is unavailable",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
			Hint:   "start or restart the machine with a QEMU backend that exposes its serial console",
		}
	}
	target, targetErr := runtimeTarget(machine)
	if targetErr != nil {
		return nil, targetErr
	}
	connection, err := client.ConnectSerial(ctx, target)
	if err == nil {
		return connection, nil
	}
	if d := diagnostic.Primary(err); d != nil {
		return nil, &diagnostic.Error{Code: d.Code, Summary: d.Summary, Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: err}
	}
	fields := []diagnostic.Field{{Label: "machine", Value: machine.Name}}
	var path *toolqemu.PathError
	if errors.As(err, &path) {
		fields = append(fields, diagnostic.Field{Label: "expected path", Value: path.Path})
	}
	code := diagnostic.CodeUnavailable
	hint := fmt.Sprintf("run 'vm inspect %s' to check the machine runtime", machine.Name)
	if errors.Is(err, os.ErrNotExist) {
		code = diagnostic.CodeNotFound
		hint = "start or restart the machine to create a managed interactive console"
	} else if errors.Is(err, os.ErrPermission) || errors.Is(err, toolqemu.ErrUnsafeRuntimeDirectory) {
		code = diagnostic.CodePermission
		hint = "verify ownership and permissions for the machine runtime directory"
	}
	return nil, &diagnostic.Error{
		Code: code, Summary: "machine interactive console is unavailable", Fields: fields,
		Hint: hint, Cause: err,
	}
}

func (b *Backend) Start(ctx context.Context, machine domain.Machine, attachment domain.NetworkAttachment, options backend.StartOptions) (*domain.Runtime, error) {
	return b.start(ctx, machine, attachment, options, nil)
}

func (b *Backend) StartWithBootGate(ctx context.Context, machine domain.Machine, attachment domain.NetworkAttachment, options backend.StartOptions, commit func(context.Context) error) (*domain.Runtime, error) {
	return b.start(ctx, machine, attachment, options, commit)
}

func (b *Backend) start(ctx context.Context, machine domain.Machine, attachment domain.NetworkAttachment, options backend.StartOptions, commit func(context.Context) error) (_ *domain.Runtime, returnErr error) {
	machine = withBootMedia(machine, options)
	if bootOption(machine).Media != nil {
		if err := bootselection.ValidateMedia(machine, *bootOption(machine).Media); err != nil {
			return nil, err
		}
		if commit == nil {
			return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "media boot requires a durable execution gate"}
		}
	}
	started := false
	for _, nic := range attachment.NICs {
		if nic.TapFile != nil {
			defer func(file *os.File) {
				if closeErr := file.Close(); closeErr != nil && !started && returnErr != nil {
					returnErr = diagnostic.WithRelated(returnErr, fmt.Errorf("close TAP descriptor: %w", closeErr))
				}
				// QEMU duplicates the descriptor before Start returns. Once it is
				// running, a parent close failure cannot safely make Start fail.
			}(nic.TapFile)
		}
	}
	request := startRequest(machine, attachment, options)
	request.BeforeGuestStart = commit
	if request.QEMU != nil && request.QEMU.MachineType != "" {
		request.MachineType = request.QEMU.MachineType
	}
	if _, live := b.tool().(*toolqemu.Live); live {
		var err error
		request.QEMU, err = b.selectRuntime(ctx, request.QEMU)
		if err != nil {
			return nil, err
		}
	}
	client := b.tool()
	runtime, err := client.Start(ctx, request)
	result := runtimeResult(runtime, attachment)
	if result != nil {
		result.VolumeAttachments = &domain.RuntimeVolumeAttachments{Volumes: append([]domain.VolumeAttachment(nil), machine.Volumes...)}
	}
	if err != nil {
		identity := domain.ProcessIdentity{}
		if result != nil {
			identity = domain.ProcessIdentity{PID: result.PID, StartTime: result.ProcessStartTime, HostBootID: result.HostBootID}
		}
		if bootOption(machine).Media == nil && result != nil && identity.Complete() {
			state, observeErr := observedRuntimeState(ctx, client, toolqemu.Target{ID: machine.ID, Name: machine.Name, Runtime: runtime})
			if observeErr == nil && state == toolqemu.RuntimeRunning {
				started = true
				return result, nil
			}
			err = errors.Join(err, observeErr)
		}
		return nil, startDiagnostic(machine, err)
	}
	state, observeErr := observedRuntimeState(ctx, client, toolqemu.Target{ID: machine.ID, Name: machine.Name, Runtime: runtime})
	if observeErr != nil {
		return nil, startDiagnostic(machine, observeErr)
	}
	expected := toolqemu.RuntimeRunning
	if options.LeavePaused {
		expected = toolqemu.RuntimePaused
	}
	if state != expected {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine launch has not begun executing", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "observed execution state", Value: string(state)}}}
	}
	started = true
	return result, nil
}

func runtimeResult(runtime toolqemu.Runtime, attachment domain.NetworkAttachment) *domain.Runtime {
	if runtime.PIDFile == "" && runtime.QMPPath == "" && runtime.BootID == "" {
		return nil
	}
	result := &domain.Runtime{
		QEMU:        runtime.QEMU,
		Generation:  runtime.Generation,
		Phase:       domain.RuntimeRunning,
		Hardware:    runtime.Hardware,
		Accelerator: runtime.Accelerator,
		PIDFile:     runtime.PIDFile, PID: runtime.PID, ProcessStartTime: runtime.ProcessStartTime, HostBootID: runtime.HostBootID,
		QMPPath: runtime.QMPPath, LogPath: runtime.LogPath, BootID: runtime.BootID,
		GuestAgentPath: runtime.GuestAgentPath, SerialPath: runtime.SerialPath, NamespacePID: attachment.NamespacePID,
		NetworkTopologyVersion: runtime.NetworkTopologyVersion}
	for _, nic := range attachment.NICs {
		result.NICs = append(result.NICs, domain.RuntimeNIC{
			AttachmentID: nic.AttachmentID, Slot: nic.Slot, NetworkID: nic.NetworkID, Tap: nic.Tap,
			NamespacePID: nic.NamespacePID, DeviceID: deviceID(nic.Slot), NetdevID: netdevID(nic.Slot), Phase: domain.RuntimeNICAttached,
		})
		if nic.NativeDevice != "" {
			result.NICs[len(result.NICs)-1].DeviceID = ""
			result.NICs[len(result.NICs)-1].NetdevID = ""
		}
		if result.NamespacePID == 0 {
			result.NamespacePID = nic.NamespacePID
		}
	}
	return result
}

func startRequest(machine domain.Machine, attachment domain.NetworkAttachment, options backend.StartOptions) toolqemu.StartRequest {
	boot := bootReservation(machine)
	domain.NormalizeMachineNICs(&machine)
	diskPath := machine.DiskPath
	if diskPath == "" {
		diskPath = machine.Image
	}
	request := toolqemu.StartRequest{
		QEMU:     machine.QEMU,
		Hardware: machine.Hardware,
		ID:       machine.ID, Name: machine.Name, Architecture: machine.Arch, BoardType: machine.BoardType, MachineType: machine.MachineType,
		CPUModel: machine.CPUModel, SMBIOSManufacturer: machine.SMBIOSManufacturer, SMBIOSProduct: machine.SMBIOSProduct, SMBIOSSerial: machine.SMBIOSSerial, NICModel: machine.NICModel, Disk: domain.DiskAttachment{Controller: machine.PrimaryDisk.Controller}, Firmware: machine.Firmware, NetbootProtocols: append([]string(nil), machine.NetbootProtocols...),
		RestoreExecution: options.RestoreExecution, LeavePaused: options.LeavePaused,
		CPUs: machine.CPUs, MemoryMiB: machine.MemoryMiB, HugetlbBacked: machine.HugetlbBacked, MemoryMergeDisabled: machine.MemoryMergeDisabled, DiskPath: diskPath, ConfigDrivePath: machine.ConfigDrivePath,
		// Lifecycle selects the request for this launch, including a reserved
		// restart. The image default was already seeded at machine creation.
		BootOnceNetwork: boot.Option.Source == domain.BootNetwork,
		BootPersistent:  boot.Lifetime == domain.BootPersistent,
		BootOrder:       effectiveBootOrder(boot), ResetBootOrder: resetBootOrder(boot), VsockCID: machine.VsockCID,
		GuestAgent: registeredProvider(machine, "guest-agent"), WaitForCloudInit: options.WaitForCloudInit,
		Accelerator: options.Accelerator,
		AllowEgress: attachment.AllowEgress,
	}
	if options.TPM != nil {
		request.TPMStateDir = options.TPM.StateDirectory
		request.TPMCADir = options.TPM.CertificateAuthorityDirectory
	}
	if boot.Option.Media != nil {
		request.BootOnceVolumeID = boot.Option.Media.MediaID
		request.BootOnceNetwork = false
	}
	if machine.Runtime != nil {
		if machine.Runtime.QEMU != nil {
			request.QEMU = machine.Runtime.QEMU
		}
		if machine.Runtime.Hardware != nil {
			request.Hardware = machine.Runtime.Hardware
		}
		request.Generation = machine.Runtime.Generation
		request.BootID = machine.Runtime.BootID
	}
	desiredByNetwork := make(map[string]domain.MachineNIC, len(machine.NICs))
	desiredByAttachment := make(map[string]domain.MachineNIC, len(machine.NICs))
	for _, nic := range machine.NICs {
		if nic.AttachmentName == "" {
			desiredByNetwork[nic.NetworkID] = nic
		}
		desiredByAttachment[nic.AttachmentID] = nic
	}
	for _, attachmentNIC := range attachment.NICs {
		desired := desiredByNetwork[attachmentNIC.NetworkID]
		if attachmentNIC.AttachmentID != "" {
			if named, exists := desiredByAttachment[attachmentNIC.AttachmentID]; exists {
				desired = named
			}
		}
		if desired.NativeDevice != "" {
			continue
		}
		nic := toolqemu.NIC{
			AttachmentID: desired.AttachmentID, Slot: desired.Slot, DeviceID: deviceID(desired.Slot), NetdevID: netdevID(desired.Slot),
			LinkDown: desired.LinkDown, Model: machine.NICModel, Tap: attachmentNIC.Tap, File: attachmentNIC.TapFile, NamespacePID: attachmentNIC.NamespacePID, MAC: desired.MAC,
		}
		request.NICs = append(request.NICs, nic)
	}
	request.PortForwards = portForwards(machine.Publications)
	for _, attached := range machine.Devices {
		if attached.Descriptor.Ports[attached.Port].Chip {
			continue
		}
		for _, grant := range attached.Lifecycle {
			if grant == "observe" {
				request.ObserveLifecycle = true
			}
		}
		// Two-port devices retain their persisted pairing policy. Local devices
		// with three or more ports supply membership derived from their own
		// identities (HydrateLocalPeers), already the full N-1 peer set: an
		// empty list here means hydration was skipped or the persisted state
		// is corrupt, not that the device legitimately has no peers.
		configuration := transport.Configuration{Port: attached.Port, Peers: attached.Peers}
		switch len(attached.Descriptor.Ports) {
		case 2:
			peerPort := ""
			for _, port := range attached.Descriptor.PortNames() {
				if port != attached.Port {
					peerPort = port
				}
			}
			configuration.Peers = []transport.PeerConfig{{Port: peerPort, Transport: attached.Policy}}
		case 1:
			// No other port exists to peer with; an empty membership is correct.
		default:
			if len(configuration.Peers) == 0 {
				// A device with three or more ports always has a non-empty N-1
				// peer set once HydrateLocalPeers has run; an empty one here means
				// hydration was skipped or the persisted state is corrupt. Force
				// Configuration.Validate to reject it below, the same way it
				// already rejects other malformed membership.
				configuration.Peers = []transport.PeerConfig{{}}
			}
		}
		var daemon *deviceipc.Configuration
		// A host may control a chip without observing its own VM. Authentication
		// exposes only the sibling grants that vmd checks on every operation.
		chipBound := false
		for _, port := range attached.Descriptor.Ports {
			chipBound = chipBound || port.Chip
		}
		if len(attached.Lifecycle) != 0 || chipBound {
			daemon = &deviceipc.Configuration{Attachment: deviceipc.Attachment{Directory: options.DeviceStateDirectory, DeviceID: attached.DeviceID, Port: attached.Port}}
		}
		// Power-only ports have no guest peer transport.
		peers := make([]transport.PeerConfig, 0, len(configuration.Peers))
		for _, peer := range configuration.Peers {
			if !attached.Descriptor.Ports[peer.Port].Chip {
				peers = append(peers, peer)
			}
		}
		configuration.Peers = peers
		var uplink *os.File
		networkRequired := false
		for _, nic := range attachment.NICs {
			desired := desiredByNetwork[nic.NetworkID]
			if nic.AttachmentID != "" {
				if named, exists := desiredByAttachment[nic.AttachmentID]; exists {
					desired = named
				}
			}
			if desired.NativeDevice == attached.Name {
				uplink = nic.TapFile
				networkRequired = true
			}
		}
		request.Devices = append(request.Devices, toolqemu.NativeDevice{Parameters: attached.Parameters, NetworkFile: uplink, NetworkRequired: networkRequired, ID: attached.Name, PCIAddress: attached.PCIAddress, Daemon: daemon, Filesystem: attached.Descriptor.Filesystem, FilesystemDirectory: options.DeviceFilesystems[attached.DeviceID], Library: attached.Library, Interface: attached.Descriptor.Ports[attached.Port], Configuration: configuration})
	}
	for _, attached := range withBootMedia(machine, options).Volumes {
		serial := domain.VolumeSerial(attached.VolumeID)
		if attached.Type == domain.VolumeTypeMedia && attached.OwnerBMCID != "" {
			serial = domain.MediaVolumeSerial(attached.OwnerBMCID, attached.OwnerTargetID, attached.MediaSlot)
		}
		request.Volumes = append(request.Volumes, toolqemu.Volume{
			AttachmentSlot: attached.AttachmentSlot, ID: attached.VolumeID, Path: attached.Path, Serial: serial, ReadOnly: attached.ReadOnly, Controller: attached.Controller,
			Media: attached.Type == domain.VolumeTypeMedia,
		})
	}
	return request
}

func (b *Backend) AttachNetwork(ctx context.Context, machine domain.Machine, nic domain.MachineNIC, attachment domain.NICAttachment) (_ domain.RuntimeNIC, returnErr error) {
	if machine.Runtime == nil || machine.Runtime.NetworkTopologyVersion != toolqemu.NetworkTopologyVersion {
		return domain.RuntimeNIC{}, &diagnostic.Error{
			Code: diagnostic.CodeConflict, Summary: "machine runtime does not support live network attachment",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "required topology", Value: "saved PCI topology with hotplug root ports"}},
			Hint:   fmt.Sprintf("stop and start %s once before retrying the attachment", machine.Name),
		}
	}

	if nic.Slot < 0 {
		return domain.RuntimeNIC{}, &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "managed NIC slot is invalid", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "slot", Value: fmt.Sprint(nic.Slot)}}}
	}
	if attachment.TapFile == nil {
		return domain.RuntimeNIC{}, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "prepared network attachment is incomplete", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "network", Value: nic.NetworkName}, {Label: "missing field", Value: "TAP descriptor"}}}
	}
	defer func() {
		if closeErr := attachment.TapFile.Close(); closeErr != nil && returnErr != nil {
			returnErr = diagnostic.WithRelated(returnErr, fmt.Errorf("close TAP descriptor: %w", closeErr))
		}
	}()
	target, err := runtimeTarget(machine)
	if err != nil {
		return domain.RuntimeNIC{}, err
	}
	request := toolqemu.NIC{
		AttachmentID: nic.AttachmentID, Slot: nic.Slot, DeviceID: deviceID(nic.Slot), NetdevID: netdevID(nic.Slot),
		Model: machine.NICModel, Tap: attachment.Tap, File: attachment.TapFile, NamespacePID: attachment.NamespacePID, MAC: nic.MAC,
	}
	position, err := machine.Runtime.Hardware.Lookup("nic:" + nic.AttachmentID)
	if err != nil {
		return domain.RuntimeNIC{}, err
	}
	request.PCIBus = pciplan.BusName(position.Address.Bus)
	request.PCIAddress = position.Address.QEMU()
	if err := b.tool().AttachNIC(ctx, target, request); err != nil {
		return domain.RuntimeNIC{}, controlDiagnostic(machine, err, ctx)
	}
	return domain.RuntimeNIC{
		AttachmentID: nic.AttachmentID, Slot: nic.Slot, NetworkID: nic.NetworkID, Tap: attachment.Tap,
		NamespacePID: attachment.NamespacePID, DeviceID: request.DeviceID, NetdevID: request.NetdevID, Phase: domain.RuntimeNICAttached,
	}, nil
}

func (b *Backend) SetNetworkLink(ctx context.Context, machine domain.Machine, nic domain.RuntimeNIC, up bool) error {
	target, err := runtimeTarget(machine)
	if err != nil {
		return err
	}
	setter, ok := b.tool().(toolqemu.NICLinkSetter)
	if !ok {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine network link control is unavailable", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "device ID", Value: nic.DeviceID}}}
	}
	if err := setter.SetNICLink(ctx, target, nic.DeviceID, up); err != nil {
		if errors.Is(err, toolqemu.ErrProcessIdentityMismatch) {
			return processIdentityDiagnostic(machine, err)
		}
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine network link could not be changed", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "device ID", Value: nic.DeviceID}}, Cause: err}
	}
	return nil
}

func (b *Backend) ObserveNetworkAttachment(ctx context.Context, machine domain.Machine, nic domain.RuntimeNIC) (backend.NetworkAttachmentObservation, error) {
	target, err := runtimeTarget(machine)
	if err != nil {
		return backend.NetworkAttachmentObservation{}, err
	}
	observer, ok := b.tool().(toolqemu.NICObserver)
	if !ok {
		return backend.NetworkAttachmentObservation{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine network attachment cannot be inspected",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "device ID", Value: nic.DeviceID}},
			Hint:   "stop and start the machine to reconcile its network attachments",
		}
	}
	observation, err := observer.ObserveNIC(ctx, target, toolqemu.NIC{Slot: nic.Slot, DeviceID: nic.DeviceID, NetdevID: nic.NetdevID})
	if err != nil {
		if errors.Is(err, toolqemu.ErrProcessIdentityMismatch) {
			return backend.NetworkAttachmentObservation{}, processIdentityDiagnostic(machine, err)
		}
		return backend.NetworkAttachmentObservation{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine network attachment cannot be inspected",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "device ID", Value: nic.DeviceID}, {Label: "netdev ID", Value: nic.NetdevID}},
			Hint:   fmt.Sprintf("stop and start %s if the runtime cannot be inspected", machine.Name), Cause: err,
		}
	}
	return backend.NetworkAttachmentObservation{DevicePresent: observation.DevicePresent, NetdevID: observation.NetdevID}, nil
}

func (b *Backend) RemoveNetworkAttachmentBackend(ctx context.Context, machine domain.Machine, nic domain.RuntimeNIC) error {
	target, err := runtimeTarget(machine)
	if err != nil {
		return err
	}
	cleaner, ok := b.tool().(toolqemu.NICBackendCleaner)
	if !ok {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine network backend cannot be cleaned up",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "netdev ID", Value: nic.NetdevID}},
			Hint:   fmt.Sprintf("stop and start %s to reconcile the prepared attachment", machine.Name),
		}
	}
	if err := cleaner.RemoveNICBackend(ctx, target, toolqemu.NIC{Slot: nic.Slot, DeviceID: nic.DeviceID, NetdevID: nic.NetdevID}); err != nil {
		if errors.Is(err, toolqemu.ErrProcessIdentityMismatch) {
			return processIdentityDiagnostic(machine, err)
		}
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine network backend could not be cleaned up",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "netdev ID", Value: nic.NetdevID}},
			Hint:   fmt.Sprintf("stop and start %s before retrying", machine.Name), Cause: err,
		}
	}
	return nil
}

func deviceID(slot int) string { return fmt.Sprintf("nic-device-%d", slot) }
func netdevID(slot int) string { return fmt.Sprintf("nic-netdev-%d", slot) }

func (b *Backend) Stop(ctx context.Context, machine domain.Machine) error {
	return b.transition(ctx, machine, toolqemu.RuntimeStopped, b.tool().Stop)
}

func (b *Backend) Kill(ctx context.Context, machine domain.Machine) error {
	return b.transition(ctx, machine, toolqemu.RuntimeStopped, b.tool().Kill)
}

func (b *Backend) Freeze(ctx context.Context, machine domain.Machine) error {
	return b.transition(ctx, machine, toolqemu.RuntimePaused, b.tool().Pause)
}

func (b *Backend) Unfreeze(ctx context.Context, machine domain.Machine) error {
	if err := b.setDevicesFrozen(ctx, machine, false); err != nil {
		return err
	}
	return b.transition(ctx, machine, toolqemu.RuntimeRunning, b.tool().Resume)
}

func (b *Backend) transition(ctx context.Context, machine domain.Machine, desired toolqemu.RuntimeState, mutate func(context.Context, toolqemu.Target) error) error {
	target, err := runtimeTarget(machine)
	if err != nil {
		return err
	}
	client := b.tool()
	mutationErr := mutate(ctx, target)
	if mutationErr == nil {
		return nil
	}
	config := b.Config
	if config == (vmdconfig.VMDConfig{}) {
		config = vmdconfig.Default()
	}
	observeCtx, cancelObserve := context.WithTimeout(context.WithoutCancel(ctx), config.RuntimeObservationTimeout)
	defer cancelObserve()
	observed, observeErr := observedRuntimeState(observeCtx, client, target)
	if observeErr == nil && observed == desired {
		if desired == toolqemu.RuntimeStopped {
			return b.CleanupExitedRuntime(observeCtx, machine)
		}
		return nil
	}
	primary := controlDiagnostic(machine, mutationErr, ctx)
	if observeErr != nil {
		return diagnostic.WithRelated(primary, observeErr)
	}
	return primary
}

func (b *Backend) CleanupExitedRuntime(ctx context.Context, machine domain.Machine) error {
	cleaner, ok := b.tool().(interface {
		CleanupExitedRuntime(context.Context, toolqemu.Target) error
	})
	if !ok {
		return nil
	}
	target, err := runtimeTarget(machine)
	if err != nil {
		return err
	}
	return cleaner.CleanupExitedRuntime(ctx, target)
}

func observedRuntimeState(ctx context.Context, client toolqemu.Client, target toolqemu.Target) (toolqemu.RuntimeState, error) {
	if observer, ok := client.(toolqemu.RuntimeStateObserver); ok {
		return observer.RuntimeState(ctx, target)
	}
	observation, err := client.Observe(ctx, target)
	return observation.State, err
}

func (b *Backend) PublicationPresent(ctx context.Context, machine domain.Machine, publication domain.PortPublication) (bool, error) {
	target, err := runtimeTarget(machine)
	if err != nil {
		return false, err
	}
	observer, ok := b.tool().(toolqemu.PortForwardObserver)
	if !ok {
		return false, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine port publications cannot be inspected",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
		}
	}
	present, err := observer.PortForwardPresent(ctx, target, portForward(publication))
	if err != nil {
		return false, controlDiagnostic(machine, err, ctx)
	}
	return present, nil
}

func (b *Backend) Alive(ctx context.Context, machine domain.Machine) (bool, error) {
	target, err := runtimeTarget(machine)
	if err != nil {
		return false, err
	}
	observation, err := b.tool().Observe(ctx, target)
	if err != nil {
		if errors.Is(err, toolqemu.ErrProcessIdentityMismatch) {
			return false, processIdentityDiagnostic(machine, err)
		}
		return false, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine process cannot be inspected", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: err}
	}
	return observation.State != toolqemu.RuntimeStopped, nil
}

func (b *Backend) RuntimeIdentity(ctx context.Context, machine domain.Machine) (domain.ProcessIdentity, bool, error) {
	target, err := runtimeTarget(machine)
	if err != nil {
		return domain.ProcessIdentity{}, false, err
	}
	observer, ok := b.tool().(toolqemu.ProcessObserver)
	if !ok {
		return domain.ProcessIdentity{}, false, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine process identity cannot be inspected",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
		}
	}
	observed, err := observer.ObserveProcess(ctx, target)
	if err != nil {
		return domain.ProcessIdentity{}, false, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine process identity cannot be inspected",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: err,
		}
	}
	identity := domain.ProcessIdentity{PID: observed.PID, StartTime: observed.StartTime, HostBootID: observed.HostBootID}
	arguments := []any{"machine", machine.Name, "machine_id", machine.ID, "pid_file", target.Runtime.PIDFile, "alive", observed.Alive}
	arguments = append(arguments, logging.ProcessIdentity("observed", identity.PID, identity.StartTime, identity.HostBootID)...)
	if observed.Alive && machine.Runtime != nil {
		saved := domain.ProcessIdentity{PID: machine.Runtime.PID, StartTime: machine.Runtime.ProcessStartTime, HostBootID: machine.Runtime.HostBootID}
		arguments = append(arguments, logging.ProcessIdentity("saved", saved.PID, saved.StartTime, saved.HostBootID)...)
		if saved.Complete() && saved != identity {
			logging.Debug(ctx, "machine runtime identity mismatch detected", arguments...)
			return domain.ProcessIdentity{}, false, processIdentityDiagnostic(machine, &toolqemu.ProcessIdentityError{
				SavedPID: saved.PID, SavedStartTime: saved.StartTime, SavedHostBootID: saved.HostBootID,
				ObservedPID: identity.PID, ObservedStartTime: identity.StartTime, ObservedHostBootID: identity.HostBootID,
			})
		}
	}
	logging.Debug(ctx, "machine runtime identity accepted", arguments...)
	return identity, observed.Alive, nil
}

func (b *Backend) RuntimeLaunchPresent(ctx context.Context, machine domain.Machine) (bool, error) {
	target, err := runtimeTarget(machine)
	if err != nil {
		return false, err
	}
	observer, ok := b.tool().(toolqemu.LaunchObserver)
	if !ok {
		return false, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine runtime launch cannot be inspected",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}},
		}
	}
	observed, err := observer.ObserveLaunch(ctx, target)
	if err != nil {
		return false, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine runtime launch cannot be inspected",
			Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: err,
		}
	}
	return observed.Present, nil
}

func (b *Backend) DiscoverRuntimes(ctx context.Context, machine domain.Machine) ([]backend.RuntimeDiscovery, error) {
	discoverer, ok := b.tool().(toolqemu.RuntimeDiscoverer)
	if !ok {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine runtime discovery is unavailable", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}}
	}
	discovered, err := discoverer.DiscoverRuntimes(ctx, machine.ID)
	if err != nil {
		return nil, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine runtime discovery failed", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: err}
	}
	result := make([]backend.RuntimeDiscovery, 0, len(discovered))
	for _, candidate := range discovered {
		runtime := runtimeResult(candidate.Runtime, domain.NetworkAttachment{})
		if runtime == nil {
			continue
		}
		runtime.Phase = domain.RuntimeOrphaned
		result = append(result, backend.RuntimeDiscovery{Runtime: *runtime, Alive: candidate.Alive, LaunchPresent: candidate.LaunchPresent})
	}
	return result, nil
}

func processIdentityDiagnostic(machine domain.Machine, cause error) error {
	fields := []diagnostic.Field{{Label: "machine", Value: machine.Name}}
	if machine.Runtime != nil {
		fields = append(fields,
			diagnostic.Field{Label: "machine ID", Value: machine.ID},
			diagnostic.Field{Label: "PID file", Value: machine.Runtime.PIDFile},
			diagnostic.Field{Label: "saved PID", Value: fmt.Sprint(machine.Runtime.PID)},
			diagnostic.Field{Label: "saved process start time", Value: fmt.Sprint(machine.Runtime.ProcessStartTime)},
			diagnostic.Field{Label: "saved host boot ID", Value: machine.Runtime.HostBootID},
		)
	}
	var mismatch *toolqemu.ProcessIdentityError
	if errors.As(cause, &mismatch) {
		fields = append(fields,
			diagnostic.Field{Label: "observed PID", Value: fmt.Sprint(mismatch.ObservedPID)},
			diagnostic.Field{Label: "observed process start time", Value: fmt.Sprint(mismatch.ObservedStartTime)},
			diagnostic.Field{Label: "observed host boot ID", Value: mismatch.ObservedHostBootID},
		)
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "machine runtime process identity does not match saved state",
		Fields: fields, Hint: "inspect the saved QEMU runtime before retrying", Cause: cause,
	}
}

func runtimeTarget(machine domain.Machine) (toolqemu.Target, error) {
	if machine.Runtime == nil || machine.Runtime.QMPPath == "" {
		return toolqemu.Target{}, &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "machine runtime information is incomplete", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "missing field", Value: "QMP endpoint"}}, Hint: "inspect the machine and recreate it if its runtime state is corrupt"}
	}
	return toolqemu.Target{ID: machine.ID, Name: machine.Name, Runtime: toolqemu.Runtime{
		Generation: machine.Runtime.Generation,
		PIDFile:    machine.Runtime.PIDFile, PID: machine.Runtime.PID, ProcessStartTime: machine.Runtime.ProcessStartTime, HostBootID: machine.Runtime.HostBootID,
		QMPPath: machine.Runtime.QMPPath, LogPath: machine.Runtime.LogPath,
		BootID: machine.Runtime.BootID, GuestAgentPath: machine.Runtime.GuestAgentPath, SerialPath: machine.Runtime.SerialPath,
	}}, nil
}

func startDiagnostic(machine domain.Machine, err error) error {
	if detail := diagnostic.Primary(err); detail != nil && (detail.Code == diagnostic.CodeInvalidInput || detail.Code == diagnostic.CodeConflict) {
		return err
	}
	var accelerator *toolqemu.AccelerationError
	if errors.As(err, &accelerator) {
		code := diagnostic.CodeInvalidInput
		hint := "select an accelerator compatible with the machine architecture and image metadata"
		if errors.Is(err, toolqemu.ErrKVMUnavailable) {
			code = diagnostic.CodeUnavailable
			hint = "enable KVM on this host or retry with '--accelerator auto' or '--accelerator tcg'"
		}
		return &diagnostic.Error{
			Code: code, Summary: "machine accelerator policy cannot be satisfied",
			Fields: []diagnostic.Field{
				{Label: "machine", Value: machine.Name},
				{Label: "requested accelerator", Value: string(accelerator.Policy)},
				{Label: "reason", Value: accelerator.Reason},
			},
			Hint: hint, Cause: err,
		}
	}
	var architecture *toolqemu.ArchitectureError
	if errors.As(err, &architecture) {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "machine architecture is not supported", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "received architecture", Value: architecture.Architecture}, {Label: "supported architectures", Value: "host, x86_64, aarch64"}}, Cause: err}
	}
	var path *toolqemu.PathError
	if errors.As(err, &path) {
		if path.Operation == toolqemu.PathValidateRuntimeDirectory {
			return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "machine runtime directory is unsafe", Fields: []diagnostic.Field{
				{Label: "machine", Value: machine.Name}, {Label: "expected path", Value: path.Path}, {Label: "reason", Value: path.Reason},
			}, Hint: "set XDG_RUNTIME_DIR to an absolute directory owned by the current user with permissions 0700", Cause: err}
		}
		if path.Operation == toolqemu.PathCreateRuntimeDirectory {
			return pathDiagnostic("machine runtime directory cannot be created", machine.Name, "", path.Path, path.Cause)
		}
		if path.Artifact == "PID file" || path.Artifact == "QMP socket" || path.Artifact == "QEMU log" {
			return runtimePathDiagnostic("stale machine runtime path cannot be removed", machine.Name, path.Artifact, path.Path, path.Cause)
		}
		socket := strings.TrimSuffix(path.Artifact, " socket")
		return pathDiagnostic("stale machine runtime socket cannot be removed", machine.Name, socket, path.Path, path.Cause)
	}
	var start *toolqemu.StartError
	if errors.As(err, &start) {
		return qemuStartError(machine, start.LogPath, err)
	}
	return qemuStartError(machine, "", err)
}

func qemuStartError(machine domain.Machine, logPath string, cause error) error {
	if cause == nil {
		cause = errors.New("QEMU startup ended without a result")
	}
	executable := "qemu-system-x86_64"
	if machine.Arch == "aarch64" || machine.Arch == "arm64" {
		executable = "qemu-system-aarch64"
	}
	summary, hint := "machine could not be started", ""
	if errors.Is(cause, toolqemu.ErrNotInstalled) {
		summary, hint = "QEMU is not installed", "install QEMU and retry"
	}
	fields := []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "executable", Value: executable}}
	if logPath != "" {
		fields = append(fields, diagnostic.Field{Label: "QEMU log", Value: logPath})
	}
	if os.Getenv("VM_SHOW_ORIGINAL_ERROR") != "" {
		if original := strings.TrimSpace(cause.Error()); original != "" {
			fields = append(fields, diagnostic.Field{Label: "original error", Value: original})
		}
		var detailed interface{ DebugOutput() string }
		if errors.As(cause, &detailed) {
			if output := strings.TrimSpace(detailed.DebugOutput()); output != "" {
				fields = append(fields, diagnostic.Field{Label: "QEMU stderr", Value: output})
			}
		}
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: summary, Fields: fields, Hint: hint, Cause: cause}
}

func controlDiagnostic(machine domain.Machine, err error, ctx context.Context) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, toolqemu.ErrProcessIdentityMismatch) {
		return processIdentityDiagnostic(machine, err)
	}
	var wait *toolqemu.WaitError
	if errors.As(err, &wait) {
		return processWaitError(machine, wait.Mode, wait.Cause, ctx)
	}
	var control *toolqemu.ControlError
	if errors.As(err, &control) {
		return qmpControlError(machine, control.Operation, control.Cause)
	}
	return err
}

func qmpControlError(machine domain.Machine, operation string, cause error) error {
	path := ""
	if machine.Runtime != nil {
		path = machine.Runtime.QMPPath
	}
	if errors.Is(cause, os.ErrNotExist) {
		return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "machine control socket was not found", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "expected path", Value: path}}, Hint: fmt.Sprintf("run 'vm inspect %s' to check whether the machine is still running", machine.Name), Cause: cause}
	}
	if errors.Is(cause, os.ErrPermission) {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "machine control socket cannot be opened", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "expected path", Value: path}, {Label: "reason", Value: "permission denied"}}, Hint: "verify ownership and permissions for the state directory", Cause: cause}
	}
	if errors.Is(cause, context.DeadlineExceeded) {
		return &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: "machine control operation timed out", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "operation", Value: operation}}, Cause: cause}
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine control channel is unavailable", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "operation", Value: operation}}, Hint: fmt.Sprintf("run 'vm inspect %s' to check the machine runtime", machine.Name), Cause: cause}
}

func processWaitError(machine domain.Machine, mode string, cause error, ctx context.Context) error {
	if cause == nil {
		return nil
	}
	pidPath := machine.Runtime.PIDFile
	if errors.Is(cause, os.ErrNotExist) {
		return &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "machine process information was not found", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "expected path", Value: pidPath}}, Hint: fmt.Sprintf("run 'vm inspect %s' to reconcile its runtime state", machine.Name), Cause: cause}
	}
	if errors.Is(cause, errInvalidPIDFile) {
		return &diagnostic.Error{Code: diagnostic.CodeCorrupt, Summary: "machine process information is invalid", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}, {Label: "source", Value: pidPath}}, Hint: "recreate the machine if its runtime state cannot be reconciled", Cause: cause}
	}
	if ctx.Err() != nil {
		summary, hint := "machine did not stop before the timeout", fmt.Sprintf("run 'vm kill %s' to force the machine to stop", machine.Name)
		if mode == "forced" {
			summary, hint = "machine did not exit after a forced stop", "inspect the process and QEMU log before retrying"
		}
		return &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: summary, Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Hint: hint, Cause: cause}
	}
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine process cannot be inspected", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}, Cause: cause}
}

func pathDiagnostic(summary, machine, socket, path string, cause error) error {
	reason, code := "filesystem error", diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		reason, code = "permission denied", diagnostic.CodePermission
	}
	fields := []diagnostic.Field{{Label: "machine", Value: machine}}
	if socket != "" {
		fields = append(fields, diagnostic.Field{Label: "socket", Value: socket})
	}
	fields = append(fields, diagnostic.Field{Label: "expected path", Value: path}, diagnostic.Field{Label: "reason", Value: reason})
	return &diagnostic.Error{Code: code, Summary: summary, Fields: fields, Cause: cause}
}

func runtimePathDiagnostic(summary, machine, artifact, path string, cause error) error {
	reason, code := "filesystem error", diagnostic.CodeUnavailable
	if errors.Is(cause, os.ErrPermission) {
		reason, code = "permission denied", diagnostic.CodePermission
	}
	return &diagnostic.Error{Code: code, Summary: summary, Fields: []diagnostic.Field{
		{Label: "machine", Value: machine}, {Label: "runtime artifact", Value: artifact},
		{Label: "expected path", Value: path}, {Label: "reason", Value: reason},
	}, Cause: cause}
}

func waitForExit(ctx context.Context, pidFile string) error {
	return toolqemu.WaitForExit(ctx, pidFile)
}

func registeredProvider(machine domain.Machine, provider string) bool {
	if machine.Probes == nil {
		return false
	}
	return machine.Probes.Readiness != nil && machine.Probes.Readiness.Provider == provider ||
		machine.Probes.Health != nil && machine.Probes.Health.Provider == provider
}

func (b *Backend) ObserveBoot(ctx context.Context, machine domain.Machine) (backend.BootObservation, error) {
	identity, alive, err := b.RuntimeIdentity(ctx, machine)
	if err != nil {
		return backend.BootObservation{}, err
	}
	if !alive {
		present, err := b.RuntimeLaunchPresent(ctx, machine)
		if err != nil {
			return backend.BootObservation{}, err
		}
		if present {
			return backend.BootObservation{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine launch has not published its process identity", Fields: []diagnostic.Field{{Label: "machine", Value: machine.Name}}}
		}
		return backend.BootObservation{State: backend.BootAbsent}, nil
	}
	if !identity.Complete() {
		return backend.BootObservation{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "boot runtime process identity is incomplete"}
	}
	exact := machine
	exact.Runtime = cloneBootRuntime(machine.Runtime, identity)
	target, err := runtimeTarget(exact)
	if err != nil {
		return backend.BootObservation{}, err
	}
	observer, ok := b.tool().(toolqemu.RuntimeStateObserver)
	if !ok {
		return backend.BootObservation{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "boot runtime execution cannot be observed"}
	}
	state, err := observer.RuntimeState(ctx, target)
	if err != nil {
		return backend.BootObservation{}, controlDiagnostic(machine, err, ctx)
	}
	switch state {
	case toolqemu.RuntimeRunning:
		return backend.BootObservation{State: backend.BootExecuting, Identity: identity}, nil
	case toolqemu.RuntimePaused:
		return backend.BootObservation{State: backend.BootPaused, Identity: identity}, nil
	default:
		return backend.BootObservation{}, &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "boot runtime changed during observation"}
	}
}

func cloneBootRuntime(runtime *domain.Runtime, identity domain.ProcessIdentity) *domain.Runtime {
	result := *runtime
	result.PID, result.ProcessStartTime, result.HostBootID = identity.PID, identity.StartTime, identity.HostBootID
	return &result
}

func (b *Backend) ResumeBoot(ctx context.Context, machine domain.Machine, options backend.StartOptions, gate func(context.Context) error) error {
	target, err := runtimeTarget(machine)
	if err != nil {
		return err
	}
	finisher, ok := b.tool().(interface {
		FinishStart(context.Context, toolqemu.StartRequest, toolqemu.Runtime) error
	})
	if !ok {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "paused boot setup cannot be resumed"}
	}
	attachment := domain.NetworkAttachment{NamespacePID: machine.Runtime.NamespacePID, AllowEgress: machine.AllowEgress}
	for _, nic := range machine.Runtime.NICs {
		attachment.NICs = append(attachment.NICs, domain.NICAttachment{AttachmentID: nic.AttachmentID, Slot: nic.Slot, NetworkID: nic.NetworkID, Tap: nic.Tap, NamespacePID: nic.NamespacePID})
	}
	request := startRequest(machine, attachment, options)
	request.BeforeGuestStart = gate
	if err := finisher.FinishStart(ctx, request, target.Runtime); err != nil {
		return controlDiagnostic(machine, err, ctx)
	}
	return nil
}

func bootReservation(machine domain.Machine) domain.BootIntent {
	if machine.BootIntent != nil {
		return *machine.BootIntent
	}
	return bootselection.Reserve(machine, "")
}

func bootOption(machine domain.Machine) domain.BootOption {
	return bootReservation(machine).Option
}

func effectiveBootOrder(intent domain.BootIntent) []string {
	if intent.SettingID != "" {
		return nil
	}
	return append([]string(nil), intent.DefaultBootOrder...)
}

func resetBootOrder(intent domain.BootIntent) []string {
	if intent.Lifetime != domain.BootOnce {
		return nil
	}
	return append([]string(nil), intent.DefaultBootOrder...)
}

// ReconcileTransport runs under the machine claim after process observation.
func (b *Backend) ReconcileTransport(ctx context.Context, machine domain.Machine) error {
	target, err := runtimeTarget(machine)
	if err != nil {
		return err
	}
	if transport, ok := b.tool().(interface {
		ReconcileTransport(context.Context, toolqemu.Target, []toolqemu.PortForward) error
	}); ok {
		return transport.ReconcileTransport(ctx, target, portForwards(machine.Publications))
	}
	return nil
}

// withBootMedia combines the resolved boot attachment with persistent volumes.
// Existing slots keep their order; transient media precedes them so interrupted
// launches from older catalogs retain their runtime device index.
func withBootMedia(machine domain.Machine, options backend.StartOptions) domain.Machine {
	selection := bootOption(machine).Media
	if selection == nil || options.BootMedia == nil {
		return machine
	}
	machine.Volumes = append([]domain.VolumeAttachment(nil), machine.Volumes...)
	for i, v := range machine.Volumes {
		if v.VolumeID == selection.MediaID {
			boot := *options.BootMedia
			boot.MediaSlot = v.MediaSlot
			machine.Volumes[i] = boot
			return machine
		}
	}
	machine.Volumes = append([]domain.VolumeAttachment{*options.BootMedia}, machine.Volumes...)
	return machine
}

// RunningVersion reports the emulator already running this machine.
func (b *Backend) RunningVersion(ctx context.Context, machine domain.Machine) (string, error) {
	target, err := runtimeTarget(machine)
	if err != nil {
		return "", err
	}
	client, ok := b.tool().(interface {
		RunningVersion(context.Context, toolqemu.Target) (string, error)
	})
	if !ok {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "running QEMU version inspection is unavailable"}
	}
	return client.RunningVersion(ctx, target)
}

// LaunchVersion inspects the executable that would restore this machine.
func (b *Backend) LaunchVersion(ctx context.Context, machine domain.Machine) (string, error) {
	client, ok := b.tool().(interface {
		LaunchVersion(context.Context, toolqemu.StartRequest) (string, error)
	})
	if !ok {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "QEMU launch version inspection is unavailable"}
	}
	request := startRequest(machine, domain.NetworkAttachment{}, backend.StartOptions{})
	request.QEMU = machine.QEMU
	return client.LaunchVersion(ctx, request)
}
