// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/NVIDIA/vmctl/internal/app"
	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/domain"
	"github.com/NVIDIA/vmctl/internal/pairing"
)

func (c *CLI) networkPair(_ context.Context, args []string) int {
	if len(args) == 0 {
		return c.usageFail(requiredInput("network pair command", "vm network pair", "vm network pair <offer|accept|complete|decode|endpoints|list|inspect|hint|reconcile|cancel|remove>"))
	}
	return c.usageFail(unknownSubcommand("network pair", args[0], "offer, accept, complete, decode, endpoints, list, inspect, hint, reconcile, cancel, or remove"))
}

func (c *CLI) pairingApplicationService() app.PairingService {
	return c.application.Pairing
}

type pairOfferOptions struct {
	advertise  string
	listenPort int
	mtu        int
	quiet      bool
}

func (c *CLI) networkPairOffer(ctx context.Context, args []string, options pairOfferOptions) int {
	if len(args) != 1 || options.listenPort < 1 || options.listenPort > 65535 || options.mtu < 0 || options.mtu > 65535 {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network pair offer options are invalid", Fields: []diagnostic.Field{{Label: "usage", Value: "vm network pair offer [options] <network>"}, {Label: "expected listen port", Value: "1–65535"}}})
	}
	if options.advertise == "" {
		interactive := false
		var err error
		if !options.quiet {
			interactive, err = c.interactive()
			if err != nil {
				return c.fail(err)
			}
		}
		if options.quiet || !interactive {
			return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "advertised endpoint is required", Fields: []diagnostic.Field{{Label: "option", Value: "--advertise"}, {Label: "reason", Value: "input is non-interactive or quiet mode is enabled"}}, Hint: fmt.Sprintf("retry with '--advertise <IP>:%d'", options.listenPort)})
		}
		selected, err := c.selectEndpoint(ctx, options.listenPort)
		if err != nil {
			return c.fail(err)
		}
		options.advertise = selected
	}
	service := c.pairingApplicationService()
	if service.Offer == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair offer capability is unavailable"})
	}
	result, err := service.Offer(ctx, app.OfferNetworkPairRequest{Network: args[0], Options: pairing.OfferOptions{
		Endpoint: options.advertise, ListenPort: options.listenPort, MTU: options.mtu,
	}})
	if err != nil {
		return c.fail(err)
	}
	token, err := pairing.EncodeOffer(result.Offer)
	if err != nil {
		return c.fail(err)
	}
	if !options.quiet {
		fingerprint, err := pairing.Fingerprint(result.Offer)
		if err != nil {
			return c.fail(pairFingerprintError("offer", err))
		}
		if err := c.writeStderr("Network: %s\nPair: %s\nFingerprint: %s\nVerify this fingerprint with the responder.\n", result.Network.Name, result.Pair.ID, fingerprint); err != nil {
			return c.fail(err)
		}
	}
	if err := c.writeStdout("%s\n", token); err != nil {
		return c.fail(err)
	}
	return 0
}

type pairAcceptOptions struct {
	advertise  string
	listenPort int
	keepalive  time.Duration
	yes        bool
	quiet      bool
}

func (c *CLI) networkPairAccept(ctx context.Context, args []string, options pairAcceptOptions) int {
	if len(args) != 2 || options.listenPort < 0 || options.listenPort > 65535 || options.keepalive < 0 || options.keepalive%time.Second != 0 {
		return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "network pair acceptance options are invalid", Fields: []diagnostic.Field{{Label: "usage", Value: "vm network pair accept [options] <network> TOKEN"}, {Label: "expected", Value: "one local network, one offer token, a valid listen port, and a whole-second non-negative keepalive"}}})
	}
	offer, err := pairing.DecodeOffer(args[1])
	if err != nil {
		return c.fail(pairTokenError("offer", err))
	}
	fingerprint, err := pairing.Fingerprint(offer)
	if err != nil {
		return c.fail(pairFingerprintError("offer", err))
	}
	if !options.yes {
		interactive := false
		var err error
		if !options.quiet {
			interactive, err = c.interactive()
			if err != nil {
				return c.fail(err)
			}
		}
		if options.quiet || !interactive {
			return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "fingerprint confirmation is required", Fields: []diagnostic.Field{{Label: "peer fingerprint", Value: fingerprint}}, Hint: "verify the fingerprint with the peer and retry with '--yes'"})
		}
		confirmed, err := c.confirmFingerprint(ctx, fingerprint)
		if err != nil {
			return c.fail(err)
		}
		if !confirmed {
			return c.fail(&diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network pair acceptance was cancelled"})
		}
	}
	service := c.pairingApplicationService()
	if service.Accept == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair accept capability is unavailable"})
	}
	result, err := service.Accept(ctx, app.AcceptNetworkPairRequest{Network: args[0], Offer: offer, Options: pairing.AcceptOptions{
		Endpoint: options.advertise, ListenPort: options.listenPort, PersistentKeepalive: int(options.keepalive.Seconds()),
	}})
	if err != nil {
		return c.fail(err)
	}
	c.printPairRuntimeWarning(result.Pair, result.RuntimeWarning)
	token, err := pairing.EncodeResponse(result.Response)
	if err != nil {
		return c.fail(err)
	}
	if !options.quiet {
		responseFingerprint, err := pairing.Fingerprint(result.Response)
		if err != nil {
			return c.fail(pairFingerprintError("response", err))
		}
		if err := c.writeStderr("Configured network pair %s for %s. Response fingerprint: %s\n", result.Pair.ID, result.Network.Name, responseFingerprint); err != nil {
			return c.fail(err)
		}
	}
	if err := c.writeStdout("%s\n", token); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) networkPairComplete(ctx context.Context, args []string, yes bool) int {
	if len(args) != 2 {
		return c.usageFail(requiredInput("network and response token", "vm network pair complete", "vm network pair complete [--yes] <network> TOKEN"))
	}
	response, err := pairing.DecodeResponse(args[1])
	if err != nil {
		return c.fail(pairTokenError("response", err))
	}
	fingerprint, err := pairing.Fingerprint(response)
	if err != nil {
		return c.fail(pairFingerprintError("response", err))
	}
	if !yes {
		interactive, err := c.interactive()
		if err != nil {
			return c.fail(err)
		}
		if !interactive {
			return c.usageFail(&diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "fingerprint confirmation is required", Fields: []diagnostic.Field{{Label: "peer fingerprint", Value: fingerprint}}, Hint: "verify the fingerprint with the peer and retry with '--yes'"})
		}
		confirmed, err := c.confirmFingerprint(ctx, fingerprint)
		if err != nil {
			return c.fail(err)
		}
		if !confirmed {
			return c.fail(&diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "network pair completion was cancelled"})
		}
	}
	service := c.pairingApplicationService()
	if service.Complete == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair complete capability is unavailable"})
	}
	result, err := service.Complete(ctx, app.CompleteNetworkPairRequest{Network: args[0], Response: response})
	if err != nil {
		return c.fail(err)
	}
	c.printPairRuntimeWarning(result.Pair, result.RuntimeWarning)
	c.printStdoutf("configured %s %s %s\n", result.Pair.ID, result.Network.Name, result.Pair.RemoteNetworkName)
	return 0
}

func (c *CLI) networkPairDecode(_ context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("pair token", "vm network pair decode", "vm network pair decode TOKEN"))
	}
	decoded, err := pairing.Decode(args[0])
	if err != nil {
		return c.fail(pairTokenError("offer or response", err))
	}
	data, err := json.MarshalIndent(decoded, "", "  ")
	if err != nil {
		return c.fail(err)
	}
	c.printStdout(string(data))
	return 0
}

func (c *CLI) networkPairEndpoints(ctx context.Context, args []string, port int, jsonOutput bool) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm network pair endpoints", args, "vm network pair endpoints [--port PORT] [--json]"))
	}
	service := c.pairingApplicationService()
	if service.Endpoints == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair endpoints capability is unavailable"})
	}
	response, err := service.Endpoints(ctx, app.ListPairEndpointsRequest{Port: port})
	if err != nil {
		return c.fail(err)
	}
	candidates := response.Candidates
	if jsonOutput {
		return c.writeJSON(candidates)
	}
	if err := c.printEndpointCandidates(c.Stdout, candidates); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) networkPairList(ctx context.Context, args []string, format string) int {
	if len(args) != 0 {
		return c.usageFail(unexpectedArguments("vm network pair list", args, "vm network pair list"))
	}
	service := c.pairingApplicationService()
	if service.List == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair list capability is unavailable"})
	}
	response, err := service.List(ctx, app.ListNetworkPairsRequest{})
	if err != nil {
		return c.fail(err)
	}
	if format == "json" {
		return c.writeJSON(nonNilList(response.Statuses))
	}
	w := tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0)
	c.printTable(w, "PAIR\tLOCAL NETWORK\tREMOTE NETWORK\tEXCHANGE\tRUNTIME\tLAST HANDSHAKE\tENDPOINT")
	for _, status := range response.Statuses {
		pair, observation := status.Configuration, status.Runtime
		c.printTablef(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", pair.ID, pair.LocalNetworkName(),
			pair.RemoteNetworkName, pair.ExchangeState, observation.Runtime,
			formatPairHandshake(observation.LatestHandshake), pair.RemoteEndpoint)
	}
	if err := w.Flush(); err != nil {
		return c.fail(err)
	}
	return 0
}

func (c *CLI) networkPairInspect(ctx context.Context, args []string, format string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("network pair", "vm network pair inspect", "vm network pair inspect <pair>"))
	}
	service := c.pairingApplicationService()
	if service.Inspect == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair inspect capability is unavailable"})
	}
	response, err := service.Inspect(ctx, app.PairTargetRequest{Target: args[0]})
	if err != nil {
		return c.fail(err)
	}
	if format == "text" {
		pair := response.Status.Configuration
		c.printStdoutf("PAIR\t%s\nLOCAL NETWORK\t%s\nREMOTE NETWORK\t%s\nSTATE\t%s\nRUNTIME\t%s\n", pair.ID, pair.LocalNetworkName(), pair.RemoteNetworkName, pair.ExchangeState, response.Status.Runtime.Runtime)
		return 0
	}
	return c.writeJSON(response.Status)
}

func (c *CLI) networkPairHint(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("network pair", "vm network pair hint", "vm network pair hint <pair>"))
	}
	service := c.pairingApplicationService()
	if service.Hint == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair hint capability is unavailable"})
	}
	response, err := service.Hint(ctx, app.PairTargetRequest{Target: args[0]})
	if err != nil {
		return c.fail(err)
	}
	c.printPairHint(response.Hint)
	return 0
}

func (c *CLI) printPairHint(hint pairing.RepairHint) {
	pair, observation := hint.Status.Configuration, hint.Status.Runtime
	stateDir := c.stateDirectory()
	switch hint.Action {
	case pairing.HintCompleteExchange:
		c.printStdoutf("pair %s: identity exchange is incomplete\n", pair.ID)
		c.printStdout("  next: send or regenerate the offer, accept it on the peer, then complete with the response token")
		c.printStdoutf("  offer command: `vm --state-dir %q network pair offer --advertise %q --listen-port %d --mtu %d %q`\n",
			stateDir, pair.AdvertisedEndpoint, pair.ListenPort, pair.WireGuardMTU, pair.LocalNetworkName())
		c.printStdoutf("  complete command: `vm --state-dir %q network pair complete %q TOKEN`\n", stateDir, pair.LocalNetworkName())
	case pairing.HintRecreatePair:
		c.printStdoutf("pair %s: saved configuration cannot be repaired in place\n", pair.ID)
		c.printStdout("  next: remove the pair on both hosts, then create a new v2 network-pair exchange")
		c.printStdoutf("  command: `sudo vm --state-dir %q network pair remove %s`\n", stateDir, pair.ID)
	case pairing.HintReconcileRuntime:
		c.printStdoutf("pair %s: local runtime is %s\n", pair.ID, observation.Runtime)
		if observation.Detail != "" {
			c.printStdoutf("  detail: %s\n", observation.Detail)
		}
		c.printStdout("  next: reconcile the saved pair configuration into host runtime")
		c.printStdoutf("  command: `sudo vm --state-dir %q network pair reconcile %s`\n", stateDir, pair.ID)
	case pairing.HintInspectRuntime:
		c.printStdoutf("pair %s: local runtime could not be inspected\n", pair.ID)
		if observation.Detail != "" {
			c.printStdoutf("  detail: %s\n", observation.Detail)
		}
		c.printStdout("  next: inspect again with host-network privileges")
		c.printStdoutf("  command: `sudo vm --state-dir %q network pair hint %s`\n", stateDir, pair.ID)
	case pairing.HintRepairPeer:
		c.printStdoutf("pair %s: local runtime is ready, but no peer handshake has been observed\n", pair.ID)
		if pair.RemoteEndpoint != "" {
			c.printStdoutf("  remote endpoint: %s\n", pair.RemoteEndpoint)
		} else {
			c.printStdout("  detail: the peer must initiate because it did not advertise an endpoint")
		}
		c.printStdout("  next: reconcile this pair on the peer and verify the WireGuard UDP path")
		c.printStdoutf("  peer command: `sudo vm --state-dir PEER_STATE_DIR network pair reconcile %s`\n", pair.ID)
	case pairing.HintNoRepair:
		c.printStdoutf("pair %s: no local topology repair is indicated\n", pair.ID)
		c.printStdoutf("  latest handshake: %s\n", formatPairHandshake(observation.LatestHandshake))
		c.printStdout("  next: if guest traffic still fails, inspect the peer and verify traffic from the guests")
	}
}

func (c *CLI) networkPairReconcile(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("network pair", "vm network pair reconcile", "vm network pair reconcile <pair>"))
	}
	service := c.pairingApplicationService()
	if service.Reconcile == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair reconcile capability is unavailable"})
	}
	response, err := service.Reconcile(ctx, app.PairTargetRequest{Target: args[0]})
	if err != nil {
		return c.fail(err)
	}
	pair, observation := response.Status.Configuration, response.Status.Runtime
	c.printStdoutf("applied %s %s runtime=%s last-handshake=%s\n", pair.ID,
		pair.LocalNetworkName(), observation.Runtime, formatPairHandshake(observation.LatestHandshake))
	return 0
}

func (c *CLI) networkPairCancel(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("network pair", "vm network pair cancel", "vm network pair cancel <pair>"))
	}
	service := c.pairingApplicationService()
	if service.Cancel == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair cancel capability is unavailable"})
	}
	response, err := service.Cancel(ctx, app.PairTargetRequest{Target: args[0]})
	if err != nil {
		return c.fail(err)
	}
	c.printStdoutf("cancelled %s\n", response.Pair.ID)
	return 0
}

func (c *CLI) networkPairRemove(ctx context.Context, args []string) int {
	if len(args) != 1 {
		return c.usageFail(requiredInput("network pair", "vm network pair remove", "vm network pair remove <pair>"))
	}
	service := c.pairingApplicationService()
	if service.Remove == nil {
		return c.fail(&diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair remove capability is unavailable"})
	}
	response, err := service.Remove(ctx, app.PairTargetRequest{Target: args[0]})
	if err != nil {
		return c.fail(err)
	}
	c.printStdoutf("removed %s\n", response.Pair.ID)
	return 0
}

func (c *CLI) printPairRuntimeWarning(pair domain.NetworkPair, err error) {
	if err == nil {
		return
	}
	c.printStderrf("warning: network pair %s is configured but its runtime is not active: %v\n", pair.ID, err)
	c.printStderrf("  hint: run `sudo vm --state-dir %q network pair reconcile %s`\n", c.stateDirectory(), pair.ID)
}

func formatPairHandshake(value time.Time) string {
	if value.IsZero() {
		return "never"
	}
	return value.UTC().Format(time.RFC3339)
}

func (c *CLI) interactive() (bool, error) {
	input, inputOK := c.Stdin.(*os.File)
	errorOutput, errorOK := c.stderr.writer.(*os.File)
	if !inputOK || !errorOK {
		return false, nil
	}
	inputInfo, inputErr := input.Stat()
	errorInfo, errorErr := errorOutput.Stat()
	if err := errors.Join(inputErr, errorErr); err != nil {
		return false, &diagnostic.Error{
			Code: diagnostic.CodeUnavailable, Summary: "interactive terminal could not be inspected",
			Fields: []diagnostic.Field{{Label: "streams", Value: "standard input and standard error"}}, Cause: err,
		}
	}
	return inputInfo.Mode()&os.ModeCharDevice != 0 && errorInfo.Mode()&os.ModeCharDevice != 0, nil
}

func (c *CLI) confirmFingerprint(ctx context.Context, fingerprint string) (bool, error) {
	if err := c.writeStderr("Verify peer fingerprint %s. Press Enter to accept the displayed fingerprint, or type it to confirm: ", fingerprint); err != nil {
		return false, err
	}
	line, err := bufio.NewReader(contextConsoleInput(ctx, c.Stdin)).ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return false, inputReadError("read fingerprint confirmation", err)
	}
	input := strings.TrimSpace(line)
	return input == "" || strings.EqualFold(input, fingerprint), nil
}

func (c *CLI) selectEndpoint(ctx context.Context, port int) (string, error) {
	service := c.pairingApplicationService()
	if service.Endpoints == nil {
		return "", &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "network pair endpoint discovery capability is unavailable"}
	}
	response, err := service.Endpoints(ctx, app.ListPairEndpointsRequest{Port: port})
	if err != nil {
		return "", err
	}
	candidates := response.Candidates
	if err := c.writeStderr("Select the endpoint the other host can reach:\n"); err != nil {
		return "", err
	}
	for index, candidate := range candidates {
		label := candidate.Scope
		if candidate.DefaultRoute {
			label += ", default route"
		}
		if err := c.writeStderr("  %d. %-24s %-12s %s\n", index+1, candidate.Endpoint, candidate.Interface, label); err != nil {
			return "", err
		}
	}
	if err := c.writeStderr("  %d. Enter another endpoint\n  q. Cancel\nSelection: ", len(candidates)+1); err != nil {
		return "", err
	}
	reader := bufio.NewReader(contextConsoleInput(ctx, c.Stdin))
	line, err := reader.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", inputReadError("read endpoint selection", err)
	}
	choice := strings.TrimSpace(line)
	if strings.EqualFold(choice, "q") {
		return "", &diagnostic.Error{Code: diagnostic.CodeConflict, Summary: "endpoint selection was cancelled"}
	}
	index, err := strconv.Atoi(choice)
	if err != nil || index < 1 || index > len(candidates)+1 {
		return "", &diagnostic.Error{Code: diagnostic.CodeInvalidInput, Summary: "endpoint selection is invalid", Hint: "select a listed endpoint number or enter another endpoint", Cause: err}
	}
	if index <= len(candidates) {
		if candidates[index-1].Scope == "private" {
			if err := c.writeStderr("Private endpoints must be routed from the peer or backed by an explicit UDP port forward.\n"); err != nil {
				return "", err
			}
		}
		return candidates[index-1].Endpoint, nil
	}
	if err := c.writeStderr("Endpoint: "); err != nil {
		return "", err
	}
	line, err = reader.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || line == "") {
		return "", inputReadError("read advertised endpoint", err)
	}
	endpoint := strings.TrimSpace(line)
	return endpoint, nil
}

func (c *CLI) printEndpointCandidates(output io.Writer, candidates []pairing.EndpointCandidate) error {
	w := tabwriter.NewWriter(output, 0, 4, 2, ' ', 0)
	c.printTable(w, "ENDPOINT\tINTERFACE\tSCOPE\tDEFAULT ROUTE")
	for _, candidate := range candidates {
		c.printTablef(w, "%s\t%s\t%s\t%t\n", candidate.Endpoint, candidate.Interface, candidate.Scope, candidate.DefaultRoute)
	}
	if err := w.Flush(); err != nil {
		return outputWriteError("standard output", err)
	}
	return nil
}

func inputReadError(stage string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeUnavailable, Summary: "interactive input could not be read", Fields: []diagnostic.Field{{Label: "stream", Value: "standard input"}, {Label: "stage", Value: stage}}, Cause: cause}
}

func pairFingerprintError(kind string, cause error) error {
	return &diagnostic.Error{Code: diagnostic.CodeInternal, Summary: "network pair fingerprint could not be generated", Fields: []diagnostic.Field{{Label: "exchange material", Value: kind}}, Cause: cause}
}

func pairTokenError(kind string, cause error) error {
	return &diagnostic.Error{
		Code: diagnostic.CodeInvalidInput, Summary: "network pair token is invalid",
		Fields: []diagnostic.Field{{Label: "expected token", Value: kind}, {Label: "reason", Value: cause.Error()}},
		Hint:   "copy the complete token exactly as printed",
		Cause:  cause,
	}
}
