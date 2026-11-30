// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/buildinfo"
	toolip "github.com/NVIDIA/vmctl/internal/clients/ip"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/invocation"
	"github.com/NVIDIA/vmctl/internal/machineview"
	"github.com/NVIDIA/vmctl/internal/projectconfig"
	"github.com/NVIDIA/vmctl/internal/state"
	"github.com/NVIDIA/vmctl/internal/vmd"
	"github.com/NVIDIA/vmctl/internal/vmdconfig"
)

type CLI struct {
	snapshotPasswordEnv     string
	snapshotPasswordSet     bool
	readSnapshotPassword    func() ([]byte, error)
	Stdout                  io.Writer
	Stderr                  io.Writer
	stdout                  *trackedWriter
	stderr                  *trackedWriter
	command                 string
	arguments               []string
	Stdin                   io.Reader
	BuildInfo               buildinfo.Info
	VMDConfig               vmdconfig.VMDConfig
	Now                     func() time.Time
	RuntimeFactory          app.RuntimeFactory
	application             app.Runtime
	applicationDir          string
	applicationOpen         bool
	executionMode           executionMode
	daemonDispatch          daemonDispatch
	requestedStateDirectory string
	resolvedStateDirectory  string
	stateDirectoryResolved  bool
	stateDirectorySelected  func(string) error
	stateList               func(context.Context) ([]vmd.RegisteredState, error)
	stateDefault            func(context.Context, string) (vmd.RegisteredState, error)
	stateRemove             func(context.Context, string) (vmd.RegisteredState, error)
	defaultStateDirectory   func() (string, bool, error)
	daemonStateDirectory    string
	workingDirectory        string
	environment             []string
	psColumns               []machineview.Column
}

func New(stdout, stderr io.Writer) *CLI {
	trackedStdout := newTrackedWriter(stdout)
	trackedStderr := newTrackedWriter(stderr)
	return &CLI{
		Stdin: os.Stdin, Stdout: trackedStdout, Stderr: trackedStderr,
		stdout: trackedStdout, stderr: trackedStderr,
		BuildInfo: buildinfo.Current(), VMDConfig: vmdconfig.Default(), Now: time.Now,
	}
}

// NewWithRuntimeFactory constructs a CLI that opens application services
// through the supplied typed factory. A nil factory intentionally leaves
// stateful application capabilities unavailable.
func NewWithRuntimeFactory(stdout, stderr io.Writer, factory app.RuntimeFactory) *CLI {
	c := New(stdout, stderr)
	c.RuntimeFactory = factory
	return c
}

// RunDaemonCommand executes one authenticated daemon request in the current
// process without redispatching it back to the daemon.
func RunDaemonCommand(ctx context.Context, factory app.RuntimeFactory, request vmd.CommandInvocation) (int, error) {
	if factory == nil || request.Stdin == nil || request.Stdout == nil || request.Stderr == nil {
		return 1, &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "in-process daemon command is not configured"}
	}
	command := NewWithRuntimeFactory(request.Stdout, request.Stderr, factory)
	command.Stdin = request.Stdin
	command.VMDConfig = request.Configuration
	command.executionMode = executionDaemon
	command.daemonStateDirectory = request.StateDir
	command.workingDirectory = request.Directory
	command.environment = append([]string(nil), request.Environment...)
	ctx = invocation.WithProcessState(ctx, request.Directory, request.Environment)
	return command.Run(ctx, request.Arguments), nil
}

func (c *CLI) Run(ctx context.Context, args []string) (exitCode int) {
	c.stdout.reset()
	c.stderr.reset()
	c.command = "vm"
	originalEnvironment := c.environment
	ctx = c.captureSnapshotPassword(ctx)
	defer func() {
		if c.executionMode != executionDaemon {
			c.environment = originalEnvironment
		}
	}()
	defer func() { c.snapshotPasswordEnv = ""; c.snapshotPasswordSet = false }()
	c.arguments = append(c.arguments[:0], args...)
	c.requestedStateDirectory = ""
	c.resolvedStateDirectory = ""
	c.stateDirectoryResolved = false
	c.psColumns = nil
	ctx = context.WithValue(ctx, commandNameSinkKey{}, func(command string) { c.command = command })
	defer func() {
		if c.applicationOpen {
			if err := c.closeApplicationRuntime(); err != nil && exitCode == 0 {
				exitCode = c.fail(err)
			}
		}
		if err := c.stdout.err(); err != nil && exitCode == 0 {
			exitCode = c.fail(outputWriteError("standard output", err))
		}
		if c.stderr.err() != nil && exitCode == 0 {
			exitCode = 1
		}
	}()
	err := c.harness().Run(ctx, append([]string{"vm"}, args...))
	if outputErr := c.stdout.err(); outputErr != nil && (err == nil || errors.Is(err, outputErr)) {
		err = &commandExit{code: 1, cause: outputWriteError("standard output", outputErr)}
	}
	exitCode = commandExitCode(err)
	var commandErr *commandExit
	if errors.As(err, &commandErr) && commandErr.cause != nil {
		c.printError(commandErr.cause)
	} else if err != nil && !errors.As(err, &commandErr) {
		c.printError(err)
	}
	return exitCode
}

func networkAnchor(ctx context.Context, args []string) int {
	if len(args) != 1 || strings.TrimSpace(args[0]) == "" {
		return 2
	}
	<-ctx.Done()
	return 0
}

func (c *CLI) initializeState(ctx context.Context, dir string) error {
	requested, err := state.New(dir, c.VMDConfig)
	if err != nil {
		return err
	}
	if err := requested.Close(); err != nil {
		return err
	}
	return c.initializeApplicationRuntime(ctx, requested.Dir())
}

func (c *CLI) initializeApplicationRuntime(ctx context.Context, stateDir string) error {
	if c.RuntimeFactory == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "application runtime is unavailable"}
	}
	if c.applicationOpen && c.applicationDir == stateDir {
		return nil
	}
	if c.applicationOpen {
		if err := c.closeApplicationRuntime(); err != nil {
			return err
		}
	}
	workingDir, err := c.currentWorkingDirectory()
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "command working directory cannot be determined", Cause: err}
	}
	runtime, err := c.RuntimeFactory(ctx, app.Scope{
		StateDir: stateDir, WorkingDir: workingDir,
		Environment:   append([]string(nil), c.environment...),
		DaemonRequest: c.executionMode == executionDaemon,
		VMDConfig:     c.VMDConfig,
		Stdin:         c.Stdin, Stdout: c.Stdout, Stderr: c.Stderr, Emit: c.emitApplicationEvent,
	})
	if err != nil {
		return err
	}
	if strings.TrimSpace(runtime.StateDir) == "" {
		if runtime.Close != nil {
			if closeErr := runtime.Close(); closeErr != nil {
				return errors.Join(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "application runtime did not provide state"}, closeErr)
			}
		}
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "application runtime did not provide state"}
	}
	c.application = runtime
	c.applicationDir = runtime.StateDir
	c.applicationOpen = true
	return nil
}

func (c *CLI) closeApplicationRuntime() error {
	closeRuntime := c.application.Close
	c.application = app.Runtime{}
	c.applicationDir = ""
	c.applicationOpen = false
	if closeRuntime == nil {
		return nil
	}
	return closeRuntime()
}

func (c *CLI) initializeProcessApplication(ctx context.Context) error {
	if c.RuntimeFactory == nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "application runtime is unavailable"}
	}
	workingDir, err := c.currentWorkingDirectory()
	if err != nil {
		return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "command working directory cannot be determined", Cause: err}
	}
	if c.executionMode != executionDaemon {
		configuration, err := projectconfig.Discover(workingDir)
		if err != nil {
			return err
		}
		if configuration.Path != "" {
			c.VMDConfig = configuration.VMDConfig
		}
	}
	runtime, err := c.RuntimeFactory(ctx, app.Scope{
		WorkingDir: workingDir, Environment: append([]string(nil), c.environment...), ProcessOnly: true, VMDConfig: c.VMDConfig,
		Stdin: c.Stdin, Stdout: c.Stdout, Stderr: c.Stderr, Emit: c.emitApplicationEvent,
	})
	if err != nil {
		return err
	}
	c.application = runtime
	c.applicationOpen = true
	return nil
}

func (c *CLI) currentWorkingDirectory() (string, error) {
	if c.workingDirectory != "" {
		return c.workingDirectory, nil
	}
	return os.Getwd()
}

func (c *CLI) stateDirectory() string {
	return c.applicationDir
}

func (c *CLI) probeWarning(err error) error {
	detail := strings.ReplaceAll(err.Error(), "\n", "\n  ")
	return c.writeStderr("warning: probe cleanup failed; retrying\n  %s\n", detail)
}

func (c *CLI) emitApplicationEvent(ctx context.Context, event app.Event) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch event.Kind {
	case app.EventMachineWaiting:
		return c.writeStderr("Waiting for vm %s to be ready...\n", event.Machine)
	case app.EventMachineHealthWaiting:
		return c.writeStderr("Waiting for vm %s to be healthy...\n", event.Machine)
	case app.EventWarning:
		if event.Err == nil {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "application warning is empty"}
		}
		return c.probeWarning(event.Err)
	case app.EventDeviceQEMUVersionMismatch:
		if event.Err == nil {
			return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "application warning is empty"}
		}
		return c.writeStderr("warning: %s\n", event.Err)
	case app.EventImageExporting:
		return c.writeStderr("Exporting %s for %s\n", event.Target, event.Reference)
	case app.EventImagePushing:
		return c.writeStderr("Pushing %s\n", event.Reference)
	case app.EventImagePulling:
		return c.writeStderr("Pulling %s\n", event.Reference)
	case app.EventNetworkExportDrift:
		return c.writeStderr("warning: network %q was exported but its host veth is %s; run `vm network export %s` to repair it\n",
			event.Network, event.State, event.Network)
	default:
		return &diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "application event is unsupported",
			Fields: []diagnostic.Field{{Label: "event kind", Value: string(event.Kind)}},
		}
	}
}

func (c *CLI) tapOpen(_ context.Context, args []string) int {
	if len(args) != 2 {
		return 2
	}
	fd, err := strconv.Atoi(args[1])
	if err != nil || fd < 3 {
		return 2
	}
	if err := toolip.SendTapFile(args[0], fd); err != nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "TAP device cannot be opened", Fields: []diagnostic.Field{{Label: "expected path", Value: "/dev/net/tun"}}, Hint: "run 'vm doctor' to inspect host permissions", Cause: err})
	}
	return 0
}

func (c *CLI) network(_ context.Context, args []string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("network command", "vm network", "vm network <create|list|inspect|export|unexport|reconcile|destroy|link|pair> [options]"))
	}
	return c.usageFail(unknownSubcommand("network", args[0], "create, list, inspect, export, unexport, reconcile, destroy, link, or pair"))
}

func (c *CLI) networkCreate(ctx context.Context, args []string, mtu int, values []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("network name", "vm network create", "vm network create [--mtu <576-65535>] [--option forward-lldp=true|false] <name>"))
	}
	if mtu < 576 || mtu > 65535 {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network MTU is invalid", Fields: []diagnostic.Field{{Label: "received MTU", Value: strconv.Itoa(mtu)}, {Label: "expected range", Value: "576–65535"}}})
	}
	options, err := parseNetworkOptions(values)
	if err != nil {
		return c.usageFail(err)
	}
	service := c.networkApplicationService()
	if service.Create == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network create capability is unavailable"})
	}
	response, err := service.Create(ctx, app.CreateNetworkRequest{Name: args[0], MTU: mtu, Options: options})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(response.Network.ID)
	return 0
}

func (c *CLI) networkList(ctx context.Context, args []string, format string) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm network list", args, "vm network list"))
	}
	service := c.networkApplicationService()
	if service.List == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network list capability is unavailable"})
	}
	response, err := service.List(ctx, app.ListNetworksRequest{})
	if err != nil {
		return c.fail(err)
	}
	if format == "json" {
		return c.writeJSON(nonNilList(response.Observations))
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTable(w, "ID\tNAME\tBRIDGE\tMTU\tEXPORT\tRUNTIME\tHOST IFACE\tMAC")
	for _, observation := range response.Observations {
		network := observation.Network
		if observation.Export == nil {
			c.printTablef(w, "%s\t%s\t%s\t%d\t-\t-\t-\t-\n", shortID(network.ID), network.Name, network.Bridge, network.MTU)
			continue
		}
		export := *observation.Export
		c.printTablef(w, "%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n", shortID(network.ID), network.Name,
			network.Bridge, network.MTU, export.DesiredState, observation.Runtime, export.HostInterface, export.HostMAC)
	}
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) networkDestroy(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("network", "vm network destroy", "vm network destroy <network>"))
	}
	service := c.networkApplicationService()
	if service.Destroy == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network destroy capability is unavailable"})
	}
	response, err := service.Destroy(ctx, app.NetworkTargetRequest{Target: args[0]})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(response.Network.ID)
	return 0
}

func (c *CLI) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func machineStatus(machine domain.Machine, now time.Time) string {
	suffix := ""
	if machine.Runtime != nil && !machine.Runtime.StartedAt.IsZero() {
		suffix = " " + conciseDuration(now.Sub(machine.Runtime.StartedAt))
	}
	switch machine.State {
	case domain.MachineRunning:
		return "Up" + suffix
	case domain.MachineFrozen:
		return "Up" + suffix + " (Frozen)"
	case domain.MachineStopped:
		return "Stopped"
	default:
		return string(machine.State)
	}
}

func conciseDuration(duration time.Duration) string {
	if duration < 0 {
		duration = 0
	}
	if duration < time.Second {
		return "<1s"
	}
	if duration < time.Minute {
		return duration.Truncate(time.Second).String()
	}
	if duration < 24*time.Hour {
		hours := duration / time.Hour
		minutes := duration % time.Hour / time.Minute
		if hours == 0 {
			return fmt.Sprintf("%dm", minutes)
		}
		if minutes == 0 {
			return fmt.Sprintf("%dh", hours)
		}
		return fmt.Sprintf("%dh%dm", hours, minutes)
	}
	days := duration / (24 * time.Hour)
	hours := duration % (24 * time.Hour) / time.Hour
	if hours == 0 {
		return fmt.Sprintf("%dd", days)
	}
	return fmt.Sprintf("%dd%dh", days, hours)
}

func machineNetworks(machine domain.Machine) string {
	values := make([]string, 0, len(machine.NICs))
	for _, nic := range machine.NICs {
		values = append(values, nic.NetworkName)
	}
	return valueOrDash(strings.Join(values, ","))
}

func machineIPs(machine domain.Machine) string {
	values := make([]string, 0, len(machine.NICs))
	for _, nic := range machine.NICs {
		if nic.IP != "" {
			values = append(values, nic.NetworkName+":"+nic.IP)
		}
	}
	return valueOrDash(strings.Join(values, ","))
}

func (c *CLI) clone(ctx context.Context, args []string, name string) int {
	if len(args) != 1 || name == "" {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "clone source and name are required", Fields: []diagnostic.Field{{Label: "command", Value: c.command}, {Label: "usage", Value: c.command + " <machine> --name <new-name>"}}})
	}
	service := c.machineApplicationService()
	if service.Clone == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine clone capability is unavailable"})
	}
	response, err := service.Clone(ctx, app.CloneMachineRequest{Source: args[0], Name: name})
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(response.Machine.ID)
	return 0
}

func (c *CLI) destroy(ctx context.Context, args []string, force bool, commandName string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("machine", commandName, commandName+" [-f] <machine> [machine...]"))
	}
	service := c.machineApplicationService()
	if service.Destroy == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "machine destroy capability is unavailable"})
	}
	response, err := service.Destroy(ctx, app.DestroyMachinesRequest{Targets: args, Force: force})
	for _, machine := range response.Machines {
		c.printStdout(machine.ID)
	}
	if err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) fail(err error) int {
	c.printError(err)
	if structured := diagnostic.Primary(err); structured != nil && structured.Code == diagnostic.CodeInvalidInput {
		return 2
	}
	return 1
}

func (c *CLI) usageFail(err error) int {
	c.printError(err)
	return 2
}

func requiredInput(resource, command, usage string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: resource + " is required", Fields: []diagnostic.Field{{Label: "command", Value: command}, {Label: "usage", Value: usage}}}
}

func unexpectedArguments(command string, args []string, usage string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "command does not accept these arguments", Fields: []diagnostic.Field{{Label: "command", Value: command}, {Label: "unexpected arguments", Value: strings.Join(args, " ")}, {Label: "usage", Value: usage}}}
}

func unknownSubcommand(resource, received, accepted string) error {
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: fmt.Sprintf("unknown %s command %q", resource, received), Fields: []diagnostic.Field{{Label: "requested command", Value: received}, {Label: "expected", Value: accepted}}, Hint: "run 'vm help' to see available commands"}
}

func flagParseError(command string, err error) error {
	message := err.Error()
	if option, found := strings.CutPrefix(message, "flag provided but not defined: -"); found {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "option is not supported", Fields: []diagnostic.Field{{Label: "command", Value: command}, {Label: "received option", Value: "--" + strings.TrimSpace(option)}}, Hint: "run 'vm help' for command usage", Cause: err}
	}
	if option, found := strings.CutPrefix(message, "flag needs an argument: -"); found {
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "option value is required", Fields: []diagnostic.Field{{Label: "command", Value: command}, {Label: "option", Value: "--" + strings.TrimSpace(option)}}, Hint: "run 'vm help' for command usage", Cause: err}
	}
	if strings.HasPrefix(message, "invalid value ") {
		option := ""
		received := ""
		if quoted := strings.TrimPrefix(message, "invalid value "); strings.HasPrefix(quoted, "\"") {
			if end := strings.Index(quoted[1:], "\""); end >= 0 {
				received = quoted[1 : end+1]
			}
		}
		if marker := strings.Index(message, " for flag -"); marker >= 0 {
			remainder := message[marker+len(" for flag -"):]
			option, _, _ = strings.Cut(remainder, ":")
		}
		fields := []diagnostic.Field{{Label: "command", Value: command}}
		if option != "" {
			fields = append(fields, diagnostic.Field{Label: "option", Value: "--" + option})
		}
		if received != "" {
			fields = append(fields, diagnostic.Field{Label: "received value", Value: received})
		}
		if strings.Contains(option, "timeout") || option == "persistent-keepalive" {
			fields = append(fields, diagnostic.Field{Label: "expected", Value: "a duration such as '30s' or '2m'"})
		}
		return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "option value is invalid", Fields: fields, Hint: "run 'vm help' for command usage", Cause: err}
	}
	return &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "command options are invalid", Fields: []diagnostic.Field{{Label: "command", Value: command}}, Hint: "run 'vm help' for command usage", Cause: err}
}

func (c *CLI) printError(err error) {
	if structured := diagnostic.Primary(err); structured != nil {
		c.printStderrf("vm: %s\n", structured.Error())
		return
	}
	var structured *diagnostic.Error
	fields := []diagnostic.Field(nil)
	if c.command != "" {
		fields = append(fields, diagnostic.Field{Label: "command", Value: c.command})
	}
	switch {
	case diagnostic.IsPrimary(err, context.DeadlineExceeded):
		structured = &diagnostic.Error{Code: diagnostic.CodeTimeout, Summary: "operation timed out", Fields: fields, Hint: "retry the command or increase its timeout", Cause: err}
	case diagnostic.IsPrimary(err, context.Canceled):
		structured = &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "operation was canceled", Fields: fields, Cause: err}
	case diagnostic.IsPrimary(err, os.ErrPermission):
		structured = &diagnostic.Error{Code: diagnostic.CodePermission, Summary: "command cannot access a required resource", Fields: fields, Hint: "inspect the resource ownership and permissions before retrying", Cause: err}
	case diagnostic.IsPrimary(err, os.ErrNotExist):
		structured = &diagnostic.Error{Code: diagnostic.CodeNotFound, Summary: "command requires a resource that was not found", Fields: fields, Cause: err}
	default:
		summary := err.Error()
		if summary == "" {
			summary = "command failed"
		}
		structured = &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: summary, Fields: fields, Cause: err}
	}
	c.printStderrf("vm: %s\n", structured.Error())
}

func shortID(id string) string {
	if len(id) <= 12 {
		return id
	}
	return id[:12]
}

func shortHash(hash string) string {
	hash = strings.TrimPrefix(hash, "sha256:")
	return shortID(hash)
}

func valueOrDash(value string) string {
	if strings.TrimSpace(value) == "" {
		return "-"
	}
	return value
}

func Main(ctx context.Context) {
	os.Exit(ExitCode(ctx))
}

func ExitCode(ctx context.Context) int {
	return ExitCodeWithRuntimeFactory(ctx, nil)
}

// ExitCodeWithRuntimeFactory executes the process arguments with an injected
// application runtime factory.
func ExitCodeWithRuntimeFactory(ctx context.Context, factory app.RuntimeFactory) int {
	return ExitCodeWithRuntimeFactoryAndConfig(ctx, factory, vmdconfig.Default())
}

// ExitCodeWithRuntimeFactoryAndConfig executes one process with an immutable
// vm daemon configuration snapshot.
func ExitCodeWithRuntimeFactoryAndConfig(ctx context.Context, factory app.RuntimeFactory, config vmdconfig.VMDConfig) int {
	arguments := os.Args[1:]
	command := NewWithRuntimeFactory(os.Stdout, os.Stderr, factory)
	command.VMDConfig = config
	registry := vmd.NewFileStateRegistry()
	command.defaultStateDirectory = registry.DefaultDirectory
	switch {
	case os.Geteuid() == 0:
		command.executionMode = executionLocal
		command.stateList = func(context.Context) ([]vmd.RegisteredState, error) { return registry.States() }
		command.stateDefault = registry.SetDefault
		command.stateRemove = func(removeCtx context.Context, id string) (vmd.RegisteredState, error) {
			return registry.Remove(removeCtx, id, vmd.RemoveRegisteredStateDirectory)
		}
	default:
		command.executionMode = executionClient
		command.daemonDispatch = func(dispatchCtx context.Context, dispatchArguments []string, stateDirectory string, config vmdconfig.VMDConfig) (int, error) {
			client := vmd.NewClient()
			client.StateDirectory = stateDirectory
			client.Config = config
			return client.Execute(dispatchCtx, dispatchArguments, os.Stdin, os.Stdout, os.Stderr)
		}
		command.stateList = func(stateCtx context.Context) ([]vmd.RegisteredState, error) {
			client := vmd.NewClient()
			client.Config = command.VMDConfig
			return client.States(stateCtx)
		}
		command.stateDefault = func(stateCtx context.Context, target string) (vmd.RegisteredState, error) {
			client := vmd.NewClient()
			client.Config = command.VMDConfig
			return client.SetDefaultState(stateCtx, target)
		}
		command.stateRemove = func(stateCtx context.Context, id string) (vmd.RegisteredState, error) {
			client := vmd.NewClient()
			client.Config = command.VMDConfig
			return client.RemoveState(stateCtx, id)
		}
	}
	return command.Run(ctx, arguments)
}
