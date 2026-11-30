// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	vmstack "github.com/NVIDIA/vmctl/internal/stack"
)

type stackOptions struct {
	format        string
	legacyQEMU    bool
	insecure      bool
	bundleInput   string
	bundleOutput  string
	file          string
	fileSet       bool
	buildImages   bool
	noCache       bool
	replace       bool
	pullPolicy    string
	pullPolicySet bool
	force         bool
	removeOrphans bool
	removeVolumes bool
	checkHealth   bool
	quiet         bool
	checkTimeout  time.Duration
	// identity selects one field of `vm stack identity`.
	identityPath   bool
	identityPublic bool
}

func (c *CLI) stack(ctx context.Context, args []string, options stackOptions) int {
	if len(args) == 0 {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "stack command is required", Fields: []diagnostic.Field{{Label: "usage", Value: "vm stack <validate|config|build|push|pull|up|list|inspect|identity|ps|repair-checkpoint|freeze|snapshot|restore|stop|down|rm>"}}, Hint: "run 'vm help' to see available commands"})
	}
	command := args[0]
	if command == "repair-checkpoint" {
		return c.stackRepairCheckpoint(ctx, args[1:], options)
	}
	if command == "push" && options.bundleInput != "" || command == "pull" && options.bundleOutput != "" {
		return c.stackBundleTransfer(ctx, command, args[1:], options)
	}
	if command == "freeze" || command == "snapshot" || command == "restore" {
		return c.stackCheckpoint(ctx, command, args[1:], options)
	}
	switch command {
	case "validate", "config", "build", "push", "pull", "up", "list", "inspect", "identity", "ps", "stop", "down", "rm":
	default:
		return c.usageFail(&diagnostic.Error{
			Code:    diagnostic.CodeInvalidInput,
			Summary: fmt.Sprintf("unknown stack command %q", command),
			Fields: []diagnostic.Field{{
				Label: "expected",
				Value: "validate, config, build, push, pull, up, list, inspect, identity, ps, freeze, snapshot, restore, stop, down, or rm",
			}},
			Hint: "run 'vm help'",
		})
	}
	positionals := args[1:]
	switch command {
	case "build", "push", "pull", "stop":
	case "inspect", "identity", "rm":
		if len(positionals) == 0 {
			return c.usageFail(requiredInput("stack", "vm stack "+command, "vm stack "+command+" <stack>"))
		}
		if len(positionals) > 1 {
			return c.usageFail(unexpectedArguments("vm stack "+command, positionals[1:], "vm stack "+command+" <stack>"))
		}
	case "down":
		if len(positionals) > 1 {
			return c.usageFail(unexpectedArguments("vm stack down", positionals[1:], "vm stack down [-f vm.yaml] [stack]"))
		}
	default:
		if len(positionals) != 0 {
			return c.usageFail(unexpectedArguments("vm stack "+command, positionals, "vm stack "+command+" [-f vm.yaml]"))
		}
	}
	manifestIndependent := command == "list" || command == "inspect" || command == "identity" || command == "rm" || command == "down" && len(positionals) == 1
	if manifestIndependent && options.fileSet {
		return c.usageFail(&diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "stack manifest option is not accepted with a stack name",
			Fields: []diagnostic.Field{{Label: "command", Value: "vm stack " + command}, {Label: "option", Value: "--file"}},
			Hint:   "remove '-f'; use the stack name recorded in the selected state directory",
		})
	}
	if command == "ps" && options.quiet && !options.checkHealth {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "option requires another option", Fields: []diagnostic.Field{{Label: "command", Value: "vm stack ps"}, {Label: "option", Value: "--quiet"}, {Label: "required option", Value: "--check"}}})
	}
	if command == "up" && options.noCache && !options.buildImages {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "option requires another option", Fields: []diagnostic.Field{{Label: "command", Value: "vm stack up"}, {Label: "option", Value: "--no-cache"}, {Label: "required option", Value: "--build"}}})
	}
	if command == "up" && options.pullPolicySet && options.pullPolicy != "missing" && options.pullPolicy != "never" {
		return c.usageFail(&diagnostic.Error{
			Code: diagnostic.CodeInvalidInput, Summary: "stack image pull policy is invalid",
			Fields: []diagnostic.Field{{Label: "command", Value: "vm stack up"}, {Label: "received policy", Value: fmt.Sprintf("%q", options.pullPolicy)}, {Label: "supported policies", Value: "missing, never"}},
		})
	}
	if command == "ps" && options.checkTimeout <= 0 {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "timeout must be greater than zero", Fields: []diagnostic.Field{{Label: "command", Value: "vm stack ps"}, {Label: "received timeout", Value: options.checkTimeout.String()}}})
	}
	switch command {
	case "list":
		return c.stackList(ctx, options.format)
	case "inspect":
		return c.stackInspect(ctx, positionals[0], options.format)
	case "identity":
		return c.stackIdentity(ctx, positionals[0], options.identityPath, options.identityPublic)
	case "rm":
		return c.stackDownRegistered(ctx, positionals[0], options.force, options.removeVolumes)
	case "down":
		if len(positionals) == 1 {
			return c.stackDownRegistered(ctx, positionals[0], options.force, options.removeVolumes)
		}
	}
	file := options.file
	if !filepath.IsAbs(file) {
		directory, err := c.currentWorkingDirectory()
		if err != nil {
			return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack working directory cannot be determined", Cause: err})
		}
		file = filepath.Join(directory, file)
	}
	config, err := vmstack.Load(file)
	if err != nil {
		return c.fail(err)
	}
	if command != "validate" && command != "config" {
		if err := config.RequireRuntimeSupport(command); err != nil {
			return c.fail(err)
		}
	}
	switch command {
	case "validate":
		c.printStdoutf("%s is valid\n", config.Source)
		return 0
	case "config":
		data, err := vmstack.Marshal(config)
		if err != nil {
			return c.fail(err)
		}
		_, err = c.Stdout.Write(data)
		if err != nil {
			return c.fail(err)
		}
		return 0
	case "build":
		return c.stackBuild(ctx, config, positionals, options.noCache)
	case "push":
		return c.stackPush(ctx, config, positionals, options.replace)
	case "pull":
		return c.stackPull(ctx, config, positionals, options.replace)
	case "up":
		return c.stackUp(ctx, config, options.buildImages, options.force, options.noCache, options.pullPolicy)
	case "ps":
		return c.stackPS(ctx, config, options.checkHealth, options.quiet, options.checkTimeout)
	case "stop":
		return c.stackStop(ctx, config, positionals)
	case "down":
		return c.stackDown(ctx, config, options.force, options.removeOrphans, options.removeVolumes)
	}
	return 2
}

func (c *CLI) stackList(ctx context.Context, format string) int {
	if err := validateOutputFormat(c.command, format); err != nil {
		return c.usageFail(err)
	}
	service := c.stackApplicationService()
	if service.ListDeployments == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack list capability is unavailable"})
	}
	response, err := service.ListDeployments(ctx, app.StackCatalogRequest{})
	if err != nil {
		return c.fail(err)
	}

	if format == "json" {
		return c.writeJSON(nonNilList(response.Stacks))
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTable(w, "NAME\tMANIFEST\tSTATUS\tVMS\tNETWORKS\tVOLUMES")
	for _, deployment := range response.Stacks {
		source := deployment.Registration.Source
		if source == "" {
			source = "-"
		}
		c.printTablef(w, "%s\t%s\t%s\t%d\t%d\t%d\n", oneLine(deployment.Registration.Name), oneLine(source),
			c.stackManifestStatus(deployment), len(deployment.Machines), len(deployment.Networks), len(deployment.Volumes))
	}
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) stackInspect(ctx context.Context, name, format string) int {
	if err := validateOutputFormat(c.command, format); err != nil {
		return c.usageFail(err)
	}
	service := c.stackApplicationService()
	if service.Inspect == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack inspect capability is unavailable"})
	}
	response, err := service.Inspect(ctx, app.StackTargetRequest{Name: name})
	if err != nil {
		return c.fail(err)
	}

	if format == "json" {
		return c.writeJSON(response.Stack)
	}
	deployment := response.Stack
	source := deployment.Registration.Source
	if source == "" {
		source = "-"
	}
	machines := make([]string, 0, len(deployment.Machines))
	for _, machine := range deployment.Machines {
		machines = append(machines, oneLine(machine.Name))
	}
	networks := make([]string, 0, len(deployment.Networks))
	for _, network := range deployment.Networks {
		networks = append(networks, oneLine(network.Name))
	}
	if len(machines) == 0 {
		machines = append(machines, "-")
	}
	if len(networks) == 0 {
		networks = append(networks, "-")
	}
	volumes := make([]string, 0, len(deployment.Volumes))
	for _, volume := range deployment.Volumes {
		volumes = append(volumes, oneLine(volume.Name))
	}
	if len(volumes) == 0 {
		volumes = append(volumes, "-")
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTablef(w, "NAME\t%s\nMANIFEST\t%s\nSTATUS\t%s\nMACHINES\t%s\nNETWORKS\t%s\nVOLUMES\t%s\n",
		oneLine(deployment.Registration.Name), oneLine(source), c.stackManifestStatus(deployment), strings.Join(machines, ", "), strings.Join(networks, ", "), strings.Join(volumes, ", "))
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

// stackIdentity prints the stack's guest SSH identity for scripts that reach its
// machines without vm shell: the private key path (materialized from the state
// database when needed) and the OpenSSH public key. The key material itself is
// never printed.
func (c *CLI) stackIdentity(ctx context.Context, name string, pathOnly, publicOnly bool) int {
	if pathOnly && publicOnly {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "options are mutually exclusive",
			Fields: []diagnostic.Field{{Label: "command", Value: "vm stack identity"}, {Label: "options", Value: "--path, --public"}}})
	}
	service := c.stackApplicationService()
	if service.Identity == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack identity capability is unavailable"})
	}
	response, err := service.Identity(ctx, app.StackTargetRequest{Name: name})
	if err != nil {
		return c.fail(err)
	}
	switch {
	case pathOnly:
		c.printStdoutf("%s\n", response.PrivateKeyPath)
	case publicOnly:
		c.printStdoutf("%s\n", response.PublicKey)
	default:
		w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
		c.printTablef(w, "STACK\t%s\nIDENTITY FILE\t%s\nPUBLIC KEY\t%s\n", oneLine(response.Name), oneLine(response.PrivateKeyPath), oneLine(response.PublicKey))
		if err := w.Flush(); err != nil {
			return c.fail(err)
		}
	}
	return 0
}

func (c *CLI) stackManifestStatus(deployment vmstack.Deployment) string {
	if deployment.Teardown != nil {
		return "deleting"
	}
	status, err := inspectStackManifestStatus(deployment)
	if err != nil {
		detail := strings.ReplaceAll(err.Error(), "\n", "\n  ")
		c.printStderrf("warning: %s\n", detail)
	}
	return status
}

func inspectStackManifestStatus(deployment vmstack.Deployment) (string, error) {
	if !deployment.Registered {
		return "unregistered", nil
	}
	registration := deployment.Registration
	if registration.Source == "" || registration.SourceDigest == "" {
		return "unknown", nil
	}
	data, err := os.ReadFile(registration.Source) // #nosec G304 -- inspecting the recorded user-selected manifest is intentional
	if err != nil {
		status := "unavailable"
		code := diagnostic.CodeUnavailable
		summary := "recorded stack manifest cannot be read"
		if errors.Is(err, os.ErrNotExist) {
			status = "missing"
			code = diagnostic.CodeNotFound
			summary = "recorded stack manifest is missing"
		}
		return status, &diagnostic.Error{
			Code: code, Summary: summary,
			Fields: []diagnostic.Field{{Label: "stack", Value: registration.Name}, {Label: "recorded path", Value: registration.Source}},
			Hint:   fmt.Sprintf("restore access to the manifest or remove the stack with 'vm stack rm %q'", registration.Name),
			Cause:  err,
		}
	}
	if vmstack.ManifestDigest(data) != registration.SourceDigest {
		return "changed", nil
	}
	return "current", nil
}

func (c *CLI) stackDownRegistered(ctx context.Context, name string, force, volumes bool) int {
	service := c.stackApplicationService()
	if service.DownRegistered == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "named stack destruction capability is unavailable"})
	}
	response, err := service.DownRegistered(ctx, app.StackTargetRequest{Name: name, Force: force, Volumes: volumes})
	if err != nil {
		return c.fail(err)
	}
	for _, id := range response.Result.ResourceIDs {
		c.printStdout(id)
	}
	return 0
}

func (c *CLI) stackBuild(ctx context.Context, config vmstack.Config, selected []string, noCache bool) int {
	service := c.stackApplicationService()
	if service.Build == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack build capability is unavailable"})
	}
	response, err := service.Build(ctx, app.StackBuildRequest{Config: config, Targets: selected, NoCache: noCache})
	for _, image := range response.Images {
		c.printStdout(image.Hash)
	}
	if err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) stackPush(ctx context.Context, config vmstack.Config, selected []string, replace bool) int {
	service := c.stackApplicationService()
	if service.Push == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack push capability is unavailable"})
	}
	response, err := service.Push(ctx, app.StackPushRequest{Config: config, Targets: selected, Replace: replace})
	c.printStackImageTransfers("pushed", response)
	if err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) stackPull(ctx context.Context, config vmstack.Config, selected []string, replace bool) int {
	service := c.stackApplicationService()
	if service.Pull == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack pull capability is unavailable"})
	}
	response, err := service.Pull(ctx, app.StackPullRequest{Config: config, Targets: selected, Replace: replace})
	c.printStackImageTransfers("pulled", response)
	if err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) printStackImageTransfers(operation string, response app.StackImageTransferResponse) {
	for _, transfer := range response.Transferred {
		identity := transfer.Image.Hash
		if operation == "pushed" {
			identity = transfer.Metadata.ManifestDigest
		}
		c.printStdoutf("%s\t%s\t%s\n", operation, oneLine(transfer.Reference), oneLine(identity))
	}
	for _, transfer := range response.Packages {
		c.printStdoutf("%s\t%s\t%s\t%s\t%s\n", operation, oneLine(transfer.Kind), oneLine(transfer.Reference), oneLine(transfer.Digest), oneLine(transfer.Architecture))
	}
	for _, skipped := range response.Skipped {
		c.printStdoutf("skipped\t%s\t%s\t%s\n", oneLine(skipped.Machine), oneLine(skipped.Image), oneLine(skipped.Reason))
	}
}

func (c *CLI) stackUp(ctx context.Context, config vmstack.Config, rebuild, force, noCache bool, pullPolicy string) int {
	service := c.stackApplicationService()
	if service.PrepareUp == nil || service.Up == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack up capability is unavailable"})
	}
	plan, err := service.PrepareUp(ctx, app.StackUpRequest{Config: config, RebuildImages: rebuild, ForceRestart: force, NoCache: noCache, PullPolicy: pullPolicy})
	for _, image := range plan.BuiltImages {
		c.printStdout(image.Hash)
	}
	if err != nil {
		return c.fail(err)
	}
	response, err := service.Up(ctx, app.ApplyStackUpRequest{Plan: plan})
	var restartRequired *vmstack.GuestRestartRequiredError
	if errors.As(err, &restartRequired) && !force {
		interactive, inspectErr := c.interactive()
		if inspectErr != nil {
			return c.fail(inspectErr)
		}
		if !interactive {
			return c.usageFail(stackRestartConfirmationRequired(config.Name, restartRequired.Machines))
		}
		confirmed, confirmErr := c.confirmStackGuestRestarts(ctx, restartRequired.Machines)
		if confirmErr != nil {
			return c.fail(confirmErr)
		}
		if !confirmed {
			return c.fail(&diagnostic.Error{
				Code: diagnostic.CodeConflict, Summary: "stack reconciliation was cancelled",
				Fields: []diagnostic.Field{{Label: "stack", Value: config.Name}, {Label: "guests requiring restart", Lines: restartRequired.Machines}},
				Hint:   "no stack machine or network state was changed",
			})
		}
		response, err = service.Up(ctx, app.ApplyStackUpRequest{Plan: plan, RestartAuthorized: true})
	}
	if err != nil {
		return c.fail(err)
	}
	for _, id := range response.Result.ResourceIDs {
		c.printStdout(id)
	}
	return 0
}

func stackRestartConfirmationRequired(stackName string, machines []string) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "stack changes require guest restart confirmation",
		Fields: []diagnostic.Field{{Label: "stack", Value: stackName}, {Label: "guests requiring restart", Lines: machines}},
		Hint:   "rerun with '--force' to force-stop and restart the listed guests non-interactively",
	}
}

func (c *CLI) confirmStackGuestRestarts(ctx context.Context, machines []string) (bool, error) {
	if err := c.writeStderr("Stack changes will stop and restart these guests, discarding their in-memory state:\n"); err != nil {
		return false, err
	}
	for _, machine := range machines {
		if err := c.writeStderr("  %s\n", machine); err != nil {
			return false, err
		}
	}
	if err := c.writeStderr("Continue? [y/N]: "); err != nil {
		return false, err
	}
	line, err := bufio.NewReader(contextConsoleInput(ctx, c.Stdin)).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return false, inputReadError("read stack guest restart confirmation", err)
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

func (c *CLI) stackPS(ctx context.Context, config vmstack.Config, checkHealth, quiet bool, timeout time.Duration) int {
	service := c.stackApplicationService()
	if service.List == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack list capability is unavailable"})
	}
	response, err := service.List(ctx, app.StackListRequest{Config: config, CheckHealth: checkHealth, Timeout: timeout})
	if err != nil {
		return c.fail(err)
	}
	if !checkHealth {
		w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
		c.printTable(w, "NAME\tSTATE\tIMAGE\tNETWORKS")
		for _, result := range response.Machines {
			machine := result.Machine
			c.printTablef(w, "%s\t%s\t%s\t%s\n", machine.Name, machine.State, machine.Image, machineNetworks(machine))
		}
		if err := w.Flush(); err != nil {
			return c.fail(err)
		}
		return 0
	}
	if quiet {
		for _, result := range response.Machines {
			c.printStdoutf("%s\t%s\n", result.Machine.Name, result.Health)
		}
	} else {
		w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
		c.printTable(w, "NAME\tSTATE\tHEALTH\tIMAGE\tNETWORKS\tDETAIL")
		for _, result := range response.Machines {
			machine := result.Machine
			c.printTablef(w, "%s\t%s\t%s\t%s\t%s\t%s\n",
				machine.Name, machine.State, result.Health, machine.Image,
				machineNetworks(machine), oneLine(result.Detail))
		}
		if err := w.Flush(); err != nil {
			return c.fail(err)
		}
	}
	if response.Failed {
		return 1
	}
	return 0
}

func oneLine(value string) string {
	return strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(value)
}

func (c *CLI) stackStop(ctx context.Context, config vmstack.Config, selected []string) int {
	service := c.stackApplicationService()
	if service.Stop == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack stop capability is unavailable"})
	}
	response, err := service.Stop(ctx, config, selected)
	if err != nil {
		return c.fail(err)
	}
	for _, id := range response.Result.ResourceIDs {
		c.printStdout(id)
	}
	return 0
}

func (c *CLI) stackDown(ctx context.Context, config vmstack.Config, force, removeOrphans, removeVolumes bool) int {
	service := c.stackApplicationService()
	if service.Down == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "stack down capability is unavailable"})
	}
	response, err := service.Down(ctx, config, vmstack.DownOptions{
		Force: force, RemoveOrphans: removeOrphans, RemoveVolumes: removeVolumes, Source: config.Source,
	})
	if err != nil {
		return c.fail(err)
	}
	for _, id := range response.Result.ResourceIDs {
		c.printStdout(id)
	}
	c.printStackOrphanWarning(config, response.Result)
	return 0
}

func (c *CLI) printStackOrphanWarning(config vmstack.Config, result vmstack.Result) {
	if len(result.OrphanMachines) == 0 && len(result.OrphanNetworks) == 0 {
		return
	}
	c.printStderr("warning: stack has retained orphan resources")
	c.printStderrf("  stack: %s\n  source: %s\n", config.Name, config.Source)
	if len(result.OrphanMachines) != 0 {
		c.printStderrf("  machines: %s\n", strings.Join(result.OrphanMachines, ", "))
	}
	if len(result.OrphanNetworks) != 0 {
		c.printStderrf("  networks: %s\n", strings.Join(result.OrphanNetworks, ", "))
	}
	c.printStderr("  hint: rerun with '--remove-orphans' to delete them")
}
