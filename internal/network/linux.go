// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package network

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	toolwireguard "github.com/NVIDIA/vmctl/internal/clients/wireguard"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/identifier"
	"github.com/NVIDIA/vmctl/internal/macaddr"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type namespaceRuntime struct {
	Store *state.Store
	IP    toolip.Client
}

type AttachmentService struct {
	*namespaceRuntime
}

type RuntimeServices struct {
	Attachments *AttachmentService
	Exports     *ExportRuntime
	Links       *LinkRuntime
	Pairs       *PairRuntime
}

func NewRuntimeServices(store *state.Store, configs ...vmdconfig.VMDConfig) RuntimeServices {
	client := toolip.NewLive(configs...)
	return NewRuntimeServicesWithClients(store, client, toolwireguard.NewLive(client))
}

func NewRuntimeServicesWithClients(store *state.Store, client toolip.Client, wireguard toolwireguard.Client) RuntimeServices {
	runtime := &namespaceRuntime{Store: store, IP: client}
	return RuntimeServices{
		Attachments: &AttachmentService{namespaceRuntime: runtime},
		Exports:     &ExportRuntime{namespaceRuntime: runtime},
		Links:       &LinkRuntime{IP: client},
		Pairs:       &PairRuntime{namespaceRuntime: runtime, WireGuard: wireguard},
	}
}

func (m *namespaceRuntime) ipClient() toolip.Client {
	if m.IP == nil {
		m.IP = toolip.NewLive()
	}
	return m.IP
}

func (m *AttachmentService) Prepare(ctx context.Context, machine domain.Machine) (domain.NetworkAttachment, error) {
	attachment := domain.NetworkAttachment{AllowEgress: machine.AllowEgress}
	for _, nic := range machine.NICs {
		prepared, err := m.prepareNIC(ctx, machine, nic)
		if err != nil {
			cleanup := attachment.NICs
			if prepared.NetworkID != "" {
				cleanup = append(cleanup, prepared)
			}
			return domain.NetworkAttachment{}, networkPreparationCleanupError(machine, err, m.cleanupPrepared(ctx, cleanup))
		}
		attachment.NICs = append(attachment.NICs, prepared)
	}
	return attachment, nil
}

func (m *AttachmentService) PrepareNIC(ctx context.Context, machine domain.Machine, nic domain.MachineNIC) (domain.NICAttachment, error) {
	prepared, err := m.prepareNIC(ctx, machine, nic)
	if err == nil {
		return prepared, nil
	}
	var cleanup error
	if prepared.NetworkID != "" {
		cleanup = m.cleanupPrepared(ctx, []domain.NICAttachment{prepared})
	}
	return domain.NICAttachment{}, networkPreparationCleanupError(machine, err, cleanup)
}

func (m *AttachmentService) prepareNIC(ctx context.Context, machine domain.Machine, nic domain.MachineNIC) (domain.NICAttachment, error) {
	network, err := m.resolve(ctx, nic.NetworkName)
	if err != nil {
		return domain.NICAttachment{}, err
	}
	anchor, holder, err := m.networkNamespace(ctx, network)
	if err != nil {
		return domain.NICAttachment{}, networkPreparationError(machine, "create or recover isolated network namespace", network.Name, "", err)
	}
	prepared := domain.NICAttachment{
		NativeDevice: nic.NativeDevice, AttachmentID: nic.AttachmentID, Slot: nic.Slot, NetworkID: network.ID,
		NamespacePID: anchor, NamespaceHolderPID: holder,
	}
	if err := m.ensureBridge(ctx, anchor, network); err != nil {
		primary := networkPreparationError(machine, "prepare network bridge", network.Name, "", err)
		return prepared, primary
	}
	prepared.Bridge, prepared.MTU = network.Bridge, network.MTU
	prepared.Tap = tapName(machine.ID, network.ID, nic.Slot)
	if err := m.prepareTap(ctx, anchor, network, prepared.Tap); err != nil {
		primary := networkPreparationError(machine, "attach TAP interface to bridge", network.Name, prepared.Tap, err)
		return prepared, primary
	}
	tapFile, err := m.ipClient().OpenTap(ctx, anchor, prepared.Tap)
	if err != nil {
		primary := networkPreparationError(machine, "open TAP interface", network.Name, prepared.Tap, err)
		return prepared, primary
	}
	prepared.TapFile = tapFile
	return prepared, nil
}

func (m *AttachmentService) ReleaseNIC(ctx context.Context, nic domain.NICAttachment) error {
	return m.Release(ctx, domain.NetworkAttachment{NICs: []domain.NICAttachment{nic}})
}

func (m *AttachmentService) ObserveNIC(ctx context.Context, nic domain.RuntimeNIC) (NICRuntimeObservation, error) {
	observation, err := m.ipClient().ObserveTap(ctx, nic.NamespacePID, nic.NetworkID, nic.Tap)
	if err != nil {
		return NICRuntimeObservation{}, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "machine TAP interface could not be inspected",
			Fields: []diagnostic.Field{{Label: "network ID", Value: nic.NetworkID}, {Label: "interface", Value: nic.Tap}, {Label: "namespace PID", Value: strconv.Itoa(nic.NamespacePID)}},
			Hint:   "inspect the machine network namespace before retrying", Cause: err,
		}
	}
	return NICRuntimeObservation{NamespaceAlive: observation.NamespaceAlive, NamespaceOwned: observation.NamespaceOwned, TapPresent: observation.Present}, nil
}

func networkPreparationError(machine domain.Machine, stage, network, iface string, cause error) error {
	if diagnostic.Primary(cause) != nil {
		return cause
	}
	fields := []diagnostic.Field{{Label: "machine", Value: machine.Name}}
	if network != "" {
		fields = append(fields, diagnostic.Field{Label: "network", Value: network})
	}
	if iface != "" {
		fields = append(fields, diagnostic.Field{Label: "interface", Value: iface})
	}
	fields = append(fields, diagnostic.Field{Label: "stage", Value: stage})
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine network preparation failed", Fields: fields, Cause: cause}
}

func networkPreparationCleanupError(machine domain.Machine, primary, cleanup error) error {
	if cleanup == nil {
		return primary
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeInternal, Summary: "machine network preparation failed and cleanup was incomplete",
		Fields: []diagnostic.Field{
			{Label: "machine", Value: machine.Name},
			{Label: "recovery", Value: "network namespace or TAP state was preserved for inspection"},
		},
		Hint: "inspect saved machine state and its network namespaces before retrying", Cause: primary, Related: []error{cleanup},
	}
}

type attachmentCleanupFailure struct {
	operation string
	cause     error
}

func attachmentCleanupError(failures []attachmentCleanupFailure) error {
	if len(failures) == 0 {
		return nil
	}
	operations := make([]string, 0, len(failures))
	related := make([]error, 0, len(failures)-1)
	for index, failure := range failures {
		operations = append(operations, failure.operation)
		if index > 0 {
			related = append(related, failure.cause)
		}
	}
	return &diagnostic.Error{
		Code: diagnostic.CodeUnavailable, Summary: "machine network cleanup failed",
		Fields: []diagnostic.Field{{Label: "failed operations", Lines: operations}},
		Hint:   "inspect the machine network namespace before retrying",
		Cause:  failures[0].cause, Related: related,
	}
}

func tapCleanupFailure(nic domain.NICAttachment, cause error) attachmentCleanupFailure {
	return attachmentCleanupFailure{
		operation: fmt.Sprintf("delete TAP interface %q in namespace %d for network ID %q", nic.Tap, nic.NamespacePID, nic.NetworkID),
		cause:     cause,
	}
}

func stopNamespaceCleanupFailure(pid int, networkID string, cause error) attachmentCleanupFailure {
	return attachmentCleanupFailure{
		operation: fmt.Sprintf("stop namespace %d for network ID %q", pid, networkID),
		cause:     cause,
	}
}

func clearNamespaceCleanupFailure(pid int, networkID string, cause error) attachmentCleanupFailure {
	return attachmentCleanupFailure{
		operation: fmt.Sprintf("clear saved namespace %d for network ID %q", pid, networkID),
		cause:     cause,
	}
}

func consumerInspectionCleanupFailure(networkID string, cause error) attachmentCleanupFailure {
	return attachmentCleanupFailure{
		operation: fmt.Sprintf("inspect namespace consumers for network ID %q", networkID),
		cause:     cause,
	}
}

func tapDescriptorCleanupFailure(nic domain.NICAttachment, cause error) attachmentCleanupFailure {
	return attachmentCleanupFailure{
		operation: fmt.Sprintf("close TAP descriptor for interface %q and network ID %q", nic.Tap, nic.NetworkID),
		cause:     cause,
	}
}

func (m *AttachmentService) stopOwnedNamespace(ctx context.Context, pid int, networkID string) (bool, error) {
	observation, err := m.ipClient().ObserveNamespace(pid, networkID)
	if err != nil {
		return false, err
	}
	if !observation.Alive {
		return true, nil
	}
	if !observation.Owned {
		return false, nil
	}
	if networkID != "" {
		if identityErr := m.validateSavedNetworkNamespace(ctx, pid, networkID, observation); identityErr != nil {
			return false, identityErr
		}
	}
	err = m.ipClient().StopNamespace(ctx, pid)
	if err == nil || errors.Is(err, syscall.ESRCH) {
		return true, nil
	}
	return false, err
}

func (m *AttachmentService) cleanupPrepared(ctx context.Context, nics []domain.NICAttachment) error {
	cleanupCtx := context.WithoutCancel(ctx)
	holders := make(map[int]string)
	failures := make([]attachmentCleanupFailure, 0)
	for _, nic := range nics {
		if nic.TapFile != nil {
			if err := nic.TapFile.Close(); err != nil {
				failures = append(failures, tapDescriptorCleanupFailure(nic, err))
			}
		}
		if nic.NamespaceHolderPID > 0 {
			holders[nic.NamespaceHolderPID] = nic.NetworkID
		}
	}

	pendingTapFailures := make(map[int][]attachmentCleanupFailure)
	for _, nic := range nics {
		if nic.NamespacePID > 0 && nic.Tap != "" {
			if err := m.releaseTap(cleanupCtx, nic.NamespacePID, nic.Tap); err != nil {
				failure := tapCleanupFailure(nic, err)
				if _, owned := holders[nic.NamespacePID]; owned {
					pendingTapFailures[nic.NamespacePID] = append(pendingTapFailures[nic.NamespacePID], failure)
				} else {
					failures = append(failures, failure)
				}
			}
		}
	}

	holderPIDs := make([]int, 0, len(holders))
	for pid := range holders {
		holderPIDs = append(holderPIDs, pid)
	}
	sort.Ints(holderPIDs)
	for _, pid := range holderPIDs {
		networkID := holders[pid]
		stopped, err := m.stopOwnedNamespace(ctx, pid, networkID)
		if !stopped {
			failures = append(failures, pendingTapFailures[pid]...)
			failures = append(failures, stopNamespaceCleanupFailure(pid, networkID, err))
			continue
		}
		if err := m.Store.ClearNetworkNamespacePID(cleanupCtx, networkID, pid); err != nil && !errors.Is(err, identifier.ErrNotFound) {
			failures = append(failures, clearNamespaceCleanupFailure(pid, networkID, err))
		}
	}
	return attachmentCleanupError(failures)
}

func (m *AttachmentService) Release(ctx context.Context, attachment domain.NetworkAttachment) error {
	if len(attachment.NICs) == 0 {
		return nil
	}
	failures := make([]attachmentCleanupFailure, 0)
	legacyTaps := make(map[string]struct{})
	for _, nic := range attachment.NICs {
		anchor := nic.NamespacePID
		if anchor == 0 {
			anchor = attachment.NamespacePID
			legacyTaps[nic.Tap] = struct{}{}
		}
		observation, observeErr := m.ipClient().ObserveNamespace(anchor, nic.NetworkID)
		if observeErr != nil {
			failures = append(failures, consumerInspectionCleanupFailure(nic.NetworkID, observeErr))
			continue
		}
		if nic.NamespacePID > 0 && anchor > 0 && (!observation.Alive || !observation.Owned) {
			if err := m.Store.ClearNetworkNamespacePID(ctx, nic.NetworkID, anchor); err != nil && !errors.Is(err, identifier.ErrNotFound) {
				failures = append(failures, clearNamespaceCleanupFailure(anchor, nic.NetworkID, err))
			}
			continue
		}
		if nic.NamespacePID > 0 && observation.Alive && observation.Owned {
			if identityErr := m.validateSavedNetworkNamespace(ctx, anchor, nic.NetworkID, observation); identityErr != nil {
				failures = append(failures, consumerInspectionCleanupFailure(nic.NetworkID, identityErr))
				continue
			}
		}
		var tapFailure *attachmentCleanupFailure
		if anchor > 0 && observation.Alive && nic.Tap != "" {
			if err := m.releaseTap(ctx, anchor, nic.Tap); err != nil {
				failure := tapCleanupFailure(nic, err)
				tapFailure = &failure
			}
		}
		if nic.NamespacePID == 0 {
			if tapFailure != nil {
				failures = append(failures, *tapFailure)
			}
			continue
		}
		retain, err := m.networkRuntimeInUse(ctx, nic.NetworkID, nic.Tap, "", "")
		if err != nil {
			if tapFailure != nil {
				failures = append(failures, *tapFailure)
			}
			failures = append(failures, consumerInspectionCleanupFailure(nic.NetworkID, err))
			continue
		}
		if retain {
			if tapFailure != nil {
				failures = append(failures, *tapFailure)
			}
			continue
		}
		if anchor > 0 {
			stopped, stopErr := m.stopOwnedNamespace(context.WithoutCancel(ctx), anchor, nic.NetworkID)
			if !stopped {
				if tapFailure != nil {
					failures = append(failures, *tapFailure)
				}
				failures = append(failures, stopNamespaceCleanupFailure(anchor, nic.NetworkID, stopErr))
				continue
			}
			if err := m.Store.ClearNetworkNamespacePID(ctx, nic.NetworkID, anchor); err != nil && !errors.Is(err, identifier.ErrNotFound) {
				failures = append(failures, clearNamespaceCleanupFailure(anchor, nic.NetworkID, err))
			}
		}
	}
	if attachment.NamespacePID > 0 && len(legacyTaps) != 0 {
		retain, err := m.legacyNamespaceInUse(ctx, attachment.NamespacePID, legacyTaps)
		if err != nil {
			failures = append(failures, consumerInspectionCleanupFailure("", err))
			return attachmentCleanupError(failures)
		}
		if !retain {
			stopped, stopErr := m.stopOwnedNamespace(context.WithoutCancel(ctx), attachment.NamespacePID, "")
			if !stopped {
				failures = append(failures, stopNamespaceCleanupFailure(attachment.NamespacePID, "", stopErr))
			}
		}
	}
	return attachmentCleanupError(failures)
}

func (m *AttachmentService) legacyNamespaceInUse(ctx context.Context, namespacePID int, excludedTaps map[string]struct{}) (bool, error) {
	machines, err := m.Store.List(ctx)
	if err != nil {
		return false, err
	}
	for _, machine := range machines {
		if machine.State == domain.MachineStopped || machine.Runtime == nil || machine.Runtime.NamespacePID != namespacePID {
			continue
		}
		for _, nic := range machine.Runtime.NICs {
			if _, excluded := excludedTaps[nic.Tap]; !excluded {
				return true, nil
			}
		}
	}
	return false, nil
}

func (m *AttachmentService) Destroy(ctx context.Context, network domain.Network) error {
	if network.Bridge == "" || network.NamespacePID == 0 {
		return nil
	}
	anchor := network.NamespacePID
	observation, err := m.ipClient().ObserveNamespace(anchor, network.ID)
	if err != nil {
		return &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "network runtime cleanup failed",
			Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "stage", Value: "inspect network namespace"}},
			Hint:   "inspect the network namespace before retrying", Cause: err,
		}
	}
	if !observation.Alive || !observation.Owned {
		return nil
	}
	if err := validateNetworkProcessIdentity(network, observation); err != nil {
		return err
	}
	if err := m.ipClient().DeleteBridge(ctx, anchor, network.Bridge); err != nil {
		if isPermissionError(err) {
			return &HostPrivilegeError{Network: network.Name, Operation: "delete managed bridge", Capability: "CAP_SYS_ADMIN", Err: syscall.EPERM}
		}
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network runtime cleanup failed", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "stage", Value: "delete bridge"}}, Hint: "inspect the network namespace before retrying", Cause: err}
	}
	if err := m.ipClient().StopNamespace(ctx, anchor); err != nil {
		if isPermissionError(err) {
			return &HostPrivilegeError{Network: network.Name, Operation: "stop managed network namespace", Capability: "CAP_SYS_ADMIN", Err: syscall.EPERM}
		}
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network runtime cleanup failed", Fields: []diagnostic.Field{{Label: "network", Value: network.Name}, {Label: "stage", Value: "stop network namespace"}}, Hint: "inspect the network namespace before retrying", Cause: err}
	}
	return nil
}

func (m *namespaceRuntime) networkNamespace(ctx context.Context, network domain.Network) (anchor, holder int, err error) {
	for {
		current, err := m.Store.ResolveNetwork(ctx, network.ID)
		if err != nil {
			return 0, 0, err
		}
		observation, err := m.ipClient().ObserveNamespace(current.NamespacePID, current.ID)
		if err != nil {
			return 0, 0, err
		}
		if current.NamespacePID > 0 && observation.Alive && observation.Owned {
			observedIdentity := domain.ProcessIdentity{PID: current.NamespacePID, StartTime: observation.ProcessStartTime, HostBootID: observation.HostBootID}
			savedIdentity := domain.ProcessIdentity{PID: current.NamespacePID, StartTime: current.NamespaceProcessStartTime, HostBootID: current.NamespaceHostBootID}
			if err := validateNetworkProcessIdentity(current, observation); err != nil {
				return 0, 0, err
			}
			if !savedIdentity.Complete() && observedIdentity.Complete() {
				updated, updateErr := m.Store.CompareAndSwapNetworkNamespacePID(ctx, current.ID, current.NamespacePID, current.NamespacePID, observedIdentity)
				if updateErr != nil {
					return 0, 0, updateErr
				}
				if !updated {
					continue
				}
			}
			return current.NamespacePID, 0, nil
		}
		if current.NamespacePID > 0 {
			cleared, err := m.Store.CompareAndSwapNetworkNamespacePID(ctx, current.ID, current.NamespacePID, 0)
			if err != nil {
				return 0, 0, err
			}
			if !cleared {
				continue
			}
		}
		legacy, err := m.legacyNetworkConsumers(ctx, current.ID)
		if err != nil {
			return 0, 0, err
		}
		if len(legacy) != 0 {
			return 0, 0, &diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "network runtime requires namespace migration",
				Fields: []diagnostic.Field{{Label: "network", Value: current.Name}, {Label: "running machines", Lines: legacy}},
				Hint:   "stop the listed machines, then retry so the network can start in its isolated namespace",
			}
		}
		holder, err = m.ipClient().StartNamespace(ctx, current.ID)
		if err != nil {
			return 0, 0, namespaceStartError(err)
		}
		started, err := m.ipClient().ObserveNamespace(holder, current.ID)
		identity := domain.ProcessIdentity{PID: holder, StartTime: started.ProcessStartTime, HostBootID: started.HostBootID}
		if err != nil || !started.Alive || !started.Owned || !identity.Complete() {
			cleanupErr := m.ipClient().StopNamespace(context.WithoutCancel(ctx), holder)
			if err == nil {
				err = fmt.Errorf("started network namespace identity is unavailable: network %q, PID %d, alive=%t, owned=%t, process start time=%d, host boot ID=%q", current.ID, holder, started.Alive, started.Owned, started.ProcessStartTime, started.HostBootID)
			}
			return 0, 0, diagnostic.WithRelated(err, cleanupErr)
		}
		claimed, err := m.Store.CompareAndSwapNetworkNamespacePID(ctx, current.ID, 0, holder, identity)
		if err != nil {
			cleanupErr := m.ipClient().StopNamespace(context.WithoutCancel(ctx), holder)
			return 0, 0, diagnostic.WithRelated(err, cleanupErr)
		}
		if claimed {
			return holder, holder, nil
		}
		if err := m.ipClient().StopNamespace(context.WithoutCancel(ctx), holder); err != nil {
			return 0, 0, fmt.Errorf("stop superseded network namespace: %w", err)
		}
	}
}

func (m *namespaceRuntime) legacyNetworkConsumers(ctx context.Context, networkID string) ([]string, error) {
	machines, err := m.Store.List(ctx)
	if err != nil {
		return nil, err
	}
	var consumers []string
	for _, machine := range machines {
		if machine.State == domain.MachineStopped || machine.Runtime == nil || machine.Runtime.NamespacePID < 1 {
			continue
		}
		observation, err := m.ipClient().ObserveNamespace(machine.Runtime.NamespacePID, "")
		if err != nil {
			return nil, err
		}
		if !observation.Alive {
			continue
		}
		for _, nic := range machine.Runtime.NICs {
			if nic.NetworkID == networkID && nic.NamespacePID == 0 {
				consumers = append(consumers, machine.Name)
				break
			}
		}
	}
	sort.Strings(consumers)
	return consumers, nil
}

func (m *namespaceRuntime) networkRuntimeInUse(ctx context.Context, networkID, excludedTap, excludedPair, excludedExport string) (bool, error) {
	machines, err := m.Store.List(ctx)
	if err != nil {
		return false, err
	}
	for _, machine := range machines {
		if machine.State == domain.MachineStopped || machine.Runtime == nil {
			continue
		}
		for _, nic := range machine.Runtime.NICs {
			if nic.NetworkID == networkID && nic.Tap != excludedTap {
				return true, nil
			}
		}
	}
	pairs, err := m.Store.ListNetworkPairs(ctx)
	if err != nil {
		return false, err
	}
	for _, pair := range pairs {
		if pair.ID == excludedPair || pair.LocalNetworkID != networkID || pair.NamespacePID < 1 {
			continue
		}
		observation, err := m.ipClient().ObserveNamespace(pair.NamespacePID, "")
		if err != nil {
			return false, err
		}
		if observation.Alive {
			return true, nil
		}
	}
	exports, err := m.Store.ListNetworkExports(ctx)
	if err != nil {
		return false, err
	}
	for _, export := range exports {
		if export.ID != excludedExport && export.NetworkID == networkID && (export.DesiredState == domain.ExportVisible || export.OperationState == domain.ExportApplying) {
			return true, nil
		}
	}
	return false, nil
}

func (m *namespaceRuntime) networkAnchorOwned(ctx context.Context, pid int, networkID string) (bool, error) {
	observation, err := m.ipClient().ObserveNamespace(pid, networkID)
	if err != nil {
		return false, err
	}
	if !observation.Owned {
		return false, nil
	}
	network, err := m.Store.ResolveNetwork(ctx, networkID)
	if err != nil {
		return false, err
	}
	if network.NamespacePID != pid {
		return false, nil
	}
	if err := validateNetworkProcessIdentity(network, observation); err != nil {
		return false, err
	}
	return true, nil
}

func (m *namespaceRuntime) validateSavedNetworkNamespace(ctx context.Context, pid int, networkID string, observation toolip.NamespaceObservation) error {
	network, err := m.Store.ResolveNetwork(ctx, networkID)
	if err != nil {
		return err
	}
	if network.NamespacePID != pid {
		return networkProcessIdentityConflict(network, pid, "the saved namespace PID changed before use")
	}
	return validateNetworkProcessIdentity(network, observation)
}

func validateNetworkProcessIdentity(network domain.Network, observation toolip.NamespaceObservation) error {
	if !observation.Alive || !observation.Owned {
		return nil
	}
	saved := domain.ProcessIdentity{
		PID: network.NamespacePID, StartTime: network.NamespaceProcessStartTime, HostBootID: network.NamespaceHostBootID,
	}
	if !saved.Complete() {
		return nil
	}
	observed := domain.ProcessIdentity{
		PID: network.NamespacePID, StartTime: observation.ProcessStartTime, HostBootID: observation.HostBootID,
	}
	if observed.Complete() && observed == saved {
		return nil
	}
	return networkProcessIdentityConflict(network, network.NamespacePID, "the saved PID was reused by another network anchor")
}

func networkProcessIdentityConflict(network domain.Network, observedPID int, reason string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeConflict, Summary: "network namespace process identity does not match saved state",
		Fields: []diagnostic.Field{
			{Label: "network", Value: network.Name},
			{Label: "saved PID", Value: strconv.Itoa(network.NamespacePID)},
			{Label: "observed PID", Value: strconv.Itoa(observedPID)},
			{Label: "reason", Value: reason},
		},
		Hint: "inspect the saved network namespace before retrying",
	}
}

func (m *namespaceRuntime) ensureBridge(ctx context.Context, anchor int, network domain.Network) error {
	return m.ipClient().EnsureBridge(ctx, anchor, toolip.Bridge{
		Name: network.Bridge, MTU: network.MTU, GroupForwardMask: groupForwardMask(network.Options),
	})
}

func (m *AttachmentService) prepareTap(ctx context.Context, anchor int, network domain.Network, tap string) error {
	return m.ipClient().EnsureTap(ctx, anchor, toolip.Tap{Name: tap, Bridge: network.Bridge, MTU: network.MTU})
}

func (m *AttachmentService) releaseTap(ctx context.Context, anchor int, tap string) error {
	return m.ipClient().DeleteTap(ctx, anchor, tap)
}

func namespaceStartError(err error) error {
	var start *toolip.StartError
	if !errors.As(err, &start) {
		return err
	}
	if start.Missing {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "a required networking tool is not installed", Fields: []diagnostic.Field{{Label: "required executable", Value: start.Executable}, {Label: "provided by", Value: "util-linux"}}, Hint: "install util-linux and retry", Cause: err}
	}
	if start.Policy {
		return &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "rootless network namespace could not start", Fields: []diagnostic.Field{{Label: "executable", Value: start.Executable}, {Label: "reason", Value: "blocked by host security policy"}}, Hint: "run 'sudo vm host setup --apply --development --skip-deps' to authorize the vm executable", Cause: err}
	}
	code := diagnostic.CodeUnavailable
	fields := []diagnostic.Field{{Label: "executable", Value: start.Executable}}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		code = diagnostic.CodeTimeout
		fields = []diagnostic.Field{{Label: "timeout", Value: "15s"}}
	}
	return &diagnostic.Error{Code: code, Summary: "rootless network namespace could not start", Fields: fields, Hint: "run 'vm doctor' to inspect host networking support", Cause: err}
}

func (m *AttachmentService) resolve(ctx context.Context, name string) (domain.Network, error) {
	return Resolve(ctx, m.Store, name)
}

func Resolve(ctx context.Context, store *state.Store, name string) (domain.Network, error) {
	if name == "" {
		name = "default"
	}
	if name != "default" {
		return store.ResolveNetwork(ctx, name)
	}
	id, err := identifier.New()
	if err != nil {
		return domain.Network{}, err
	}
	network := domain.Network{ID: id, Name: "default", Bridge: interfaceName("vmb", id), MTU: 1500, CreatedAt: time.Now().UTC()}
	return store.EnsureDefaultNetwork(ctx, network)
}

func interfaceName(prefix, id string) string {
	compact := strings.ReplaceAll(id, "-", "")
	length := 15 - len(prefix)
	if len(compact) > length {
		compact = compact[:length]
	}
	return prefix + compact
}

func tapName(machineID, networkID string, index int) string {
	compact := strings.ReplaceAll(macaddr.ForID(machineID+"\x00"+networkID+"\x00"+strconv.Itoa(index)), ":", "")
	return "vmt" + compact
}

func MACForID(id string) string {
	return macaddr.ForID(id)
}

func MACForAttachment(machineID, networkID string) string {
	return macaddr.ForAttachment(machineID, networkID)
}
