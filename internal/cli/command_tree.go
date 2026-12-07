// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package cli

import (
	"context"
	"strings"
	"time"

	"github.com/NVIDIA/vmctl/internal/diagnostic"
	"github.com/NVIDIA/vmctl/internal/host"
	urfavecli "github.com/urfave/cli/v3"
)

func (c *CLI) imageCommand() *urfavecli.Command {
	listOptions := []urfavecli.Flag{boolOption("quiet", "print only image IDs", "q"), outputFormatFlag("text")}
	return &urfavecli.Command{
		Name:      "image",
		Aliases:   []string{"images"},
		Usage:     "manage versioned images",
		UsageText: "vm image [--quiet] | vm image <command> [options]",
		Flags:     listOptions,
		Action: commandActionFor(func(ctx context.Context, command *urfavecli.Command) int {
			if command.Args().Present() {
				return c.usageFail(unknownSubcommand("image", command.Args().First(), "build, capture, tag, list, layers, rm, export, import, login, logout, push, pull, inspect, or prune"))
			}
			return c.imagesList(ctx, command.Args().Slice(), command.Bool("quiet"), command.FullName(), command.String("format"))
		}),
		OnUsageError: frameworkUsageError,
		Commands: []*urfavecli.Command{
			commandLeaf("build", "build and tag an image", "<directory>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.buildImage(ctx, command.Args().Slice(), command.String("tag"), command.String("from"), command.StringSlice("arg"), command.Bool("no-cache"), "vm image build")
			}, stringOption("tag", "", "image tag", "t"), stringOption("from", "", "parent image name or hash"), stringSliceOption("arg", "repeatable Packer variable NAME=VALUE"), boolOption("no-cache", "build even when inputs match the current image")),
			commandLeaf("capture", "capture a running machine as an image layer", "<machine>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.imageCapture(ctx, command.Args().Slice(), command.String("tag"))
			}, stringOption("tag", "", "image tag", "t")),
			c.imageTagCommand(),
			commandLeaf("list", "list images", "", func(ctx context.Context, command *urfavecli.Command) int {
				return c.imagesList(ctx, command.Args().Slice(), command.Bool("quiet"), command.FullName(), command.String("format"))
			}, listOptions...),
			leaf("layers", "list an image's layers from root to top", "<name|hash>", c.imageLayers),
			c.imageRemoveCommand("rm"),
			withAliases(commandLeaf("export", "export an image artifact", "<name|hash>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.imageExport(ctx, command.Args().Slice(), command.String("output"), command.Bool("flatten"))
			}, fileOption("output", "", "artifact output path or '-'"), boolOption("flatten", "export one standalone sparse QCOW2 layer")), "save"),
			withAliases(commandLeaf("import", "import an image artifact", "<path|->", func(ctx context.Context, command *urfavecli.Command) int {
				return c.imageImport(ctx, command.Args().Slice(), command.String("tag"), command.Bool("replace"))
			}, stringOption("tag", "", "local image name", "t"), boolOption("replace", "replace the current local tag")), "load"),
			c.imageLoginCommand(),
			c.imageLogoutCommand(),
			c.imagePushCommand(),
			c.imagePullCommand(),
			commandLeaf("inspect", "inspect a local image or remote manifest", "<name|hash|reference>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.imageInspect(ctx, command.Args().Slice(), command.Bool("remote"), command.String("format"))
			}, boolOption("remote", "inspect the registry manifest even if the image is available locally"), outputFormatFlag("json")),
			leaf("prune", "remove unreferenced image versions", "", c.imagesPrune),
		},
	}
}

func (c *CLI) imageTagCommand() *urfavecli.Command {
	return commandLeaf("tag", "create or update an image tag", "<source> <target>", func(ctx context.Context, command *urfavecli.Command) int {
		return c.imageTag(ctx, command.Args().Slice(), command.FullName())
	})
}

func (c *CLI) imageRemoveCommand(name string) *urfavecli.Command {
	return commandLeaf(name, "remove images", "<name|hash> [name|hash...]", func(ctx context.Context, command *urfavecli.Command) int {
		return c.imagesDelete(ctx, command.Args().Slice(), command.Bool("force"), command.FullName())
	}, boolOption("force", "destroy dependent machines and their storage", "f"))
}

func (c *CLI) imageLoginCommand() *urfavecli.Command {
	return commandLeaf("login", "authenticate to an OCI registry and save credentials", "<registry>", func(ctx context.Context, command *urfavecli.Command) int {
		return c.imageLogin(ctx, command.Args().Slice(), command.String("username"), command.Bool("password-stdin"), command.FullName())
	}, stringOption("username", "", "registry username", "u"), boolOption("password-stdin", "read the registry secret from standard input"))
}

func (c *CLI) imageLogoutCommand() *urfavecli.Command {
	return commandLeaf("logout", "remove registry credentials", "<registry>", func(ctx context.Context, command *urfavecli.Command) int {
		return c.imageLogout(ctx, command.Args().Slice(), command.FullName())
	})
}

const imagePushArgs = "<name|hash> [destination]"

func (c *CLI) imagePushCommand() *urfavecli.Command {
	return commandLeaf("push", "push an image to an OCI registry (defaults to its local tag)", imagePushArgs, func(ctx context.Context, command *urfavecli.Command) int {
		return c.imagePush(ctx, command.Args().Slice(), command.Bool("replace"), command.FullName())
	}, boolOption("replace", "replace an existing remote tag"))
}

func (c *CLI) imagePullCommand() *urfavecli.Command {
	return commandLeaf("pull", "pull an image from an OCI registry", "<[registry/]repository[:tag|@digest]>", func(ctx context.Context, command *urfavecli.Command) int {
		return c.imagePull(ctx, command.Args().Slice(), command.String("tag"), command.Bool("replace"), command.FullName())
	}, stringOption("tag", "", "local image name", "t"), boolOption("replace", "replace the current local tag"))
}

func (c *CLI) networkPairCommand() *urfavecli.Command {
	return &urfavecli.Command{
		Name:         "pair",
		Usage:        "pair stack networks across hosts",
		Action:       actionFor(c.networkPair),
		OnUsageError: frameworkUsageError,
		Commands: []*urfavecli.Command{
			commandLeaf("offer", "create a pairing offer", "<network>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkPairOffer(ctx, command.Args().Slice(), pairOfferOptions{
					advertise: command.String("advertise"), listenPort: command.Int("listen-port"),
					mtu: command.Int("mtu"), quiet: command.Bool("quiet"),
				})
			},
				stringOption("advertise", "", "numeric endpoint advertised to the peer"),
				intOption("listen-port", 51820, "local WireGuard UDP listen port"), intOption("mtu", 0, "WireGuard interface MTU (default: network MTU plus encapsulation overhead)"),
				boolOption("quiet", "print only the offer token", "q")),
			commandLeaf("accept", "accept a pairing offer", "<network> <offer-token>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkPairAccept(ctx, command.Args().Slice(), pairAcceptOptions{
					advertise: command.String("advertise"), listenPort: command.Int("listen-port"),
					keepalive: command.Duration("persistent-keepalive"), yes: command.Bool("yes"), quiet: command.Bool("quiet"),
				})
			},
				stringOption("advertise", "", "optional numeric endpoint advertised to the peer"),
				intOption("listen-port", 0, "fixed local WireGuard UDP port"), durationOption("persistent-keepalive", 0, "WireGuard persistent keepalive interval"),
				boolOption("yes", "confirm the displayed fingerprint"), boolOption("quiet", "print only the response token", "q")),
			commandLeaf("complete", "complete a pairing handshake", "<network> <response-token>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkPairComplete(ctx, command.Args().Slice(), command.Bool("yes"))
			}, boolOption("yes", "confirm the displayed fingerprint")),
			leaf("decode", "decode a pairing token", "<token>", c.networkPairDecode),
			commandLeaf("endpoints", "list endpoint candidates", "", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkPairEndpoints(ctx, command.Args().Slice(), command.Int("port"), command.Bool("json"))
			}, intOption("port", 51820, "advertised UDP port"), boolOption("json", "print JSON")),
			outputCommand("list", "list network pairs", "", "text", c.networkPairList),
			outputCommand("inspect", "inspect a network pair", "<pair>", "json", c.networkPairInspect),
			leaf("hint", "show how to repair a network pair", "<pair>", c.networkPairHint),
			leaf("reconcile", "reconcile a network pair", "<pair>", c.networkPairReconcile),
			leaf("cancel", "cancel an incomplete network pair", "<pair>", c.networkPairCancel),
			withAliases(leaf("remove", "remove a network pair", "<pair>", c.networkPairRemove), "rm"),
		},
	}
}

func (c *CLI) networkCommand() *urfavecli.Command {
	return &urfavecli.Command{
		Name:         "network",
		Usage:        "manage flat L2 networks",
		Action:       actionFor(c.network),
		OnUsageError: frameworkUsageError,
		Commands: []*urfavecli.Command{
			commandLeaf("create", "create a network", "<name>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkCreate(ctx, command.Args().Slice(), command.Int("mtu"), command.StringSlice("option"))
			}, intOption("mtu", 1500, "network MTU"), stringSliceOption("option", "repeatable network KEY=VALUE option (forward-lldp=true|false; default: false)")),
			outputCommand("list", "list networks", "", "text", c.networkList),
			commandLeaf("inspect", "inspect a network", "<network>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkInspect(ctx, command.Args().Slice(), command.String("format"))
			}, stringOption("format", "text", "output format: text or json")),
			commandLeaf("export", "export a network to the host", "<network>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkExport(ctx, command.Args().Slice(), command.String("format"))
			}, stringOption("format", "text", "output format: text or json")),
			leaf("unexport", "hide a network export", "<network>", c.networkHide),
			commandLeaf("reconcile", "reconcile network runtime state", "", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkReconcile(ctx, command.Args().Slice(), command.String("machine"))
			}, stringOption("machine", "", "reconcile managed NICs for one machine")),
			withAliases(leaf("destroy", "destroy a network", "<network>", c.networkDestroy), "rm"),
			withAliases(commandLeaf("attach", "attach a network to a machine", "<network> <machine>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkAttach(ctx, command.Args().Slice(), command.String("ip"), command.String("mac"))
			}, stringOption("ip", "", "guest address metadata in CIDR notation"), stringOption("mac", "", "guest MAC address override")), "connect"),
			withAliases(commandLeaf("detach", "bring a machine network link down", "<network> <machine>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkDetach(ctx, command.Args().Slice())
			}, boolOption("force", "accepted for compatibility with existing scripts", "f")), "disconnect"),
			c.networkLinkCommand(),
			c.networkPairCommand(),
		},
	}
}

func (c *CLI) volumeCommand() *urfavecli.Command {
	list := func(name string) *urfavecli.Command {
		return commandLeaf(name, "list persistent block volumes", "", func(ctx context.Context, command *urfavecli.Command) int {
			return c.volumeList(ctx, command.Args().Slice(), command.String("format"))
		}, stringOption("format", "text", "output format: text or json"))
	}
	return &urfavecli.Command{
		Name: "volume", Aliases: []string{"volumes"}, Usage: "manage persistent block volumes",
		Action: actionFor(func(_ context.Context, args []string) int {
			if len(args) == 0 {
				return c.usageFail(requiredInput("volume command", "vm volume", "vm volume <ls|inspect|rm>"))
			}
			return c.usageFail(unknownSubcommand("volume", args[0], "ls, inspect, or rm"))
		}),
		OnUsageError: frameworkUsageError,
		Commands: []*urfavecli.Command{
			list("ls"), list("list"),
			commandLeaf("inspect", "inspect a persistent block volume", "<volume>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.volumeInspect(ctx, command.Args().Slice(), command.String("format"))
			}, stringOption("format", "text", "output format: text or json")),
			leaf("rm", "remove detached persistent block volumes", "<volume> [volume...]", c.volumeRemove),
		},
	}
}

func (c *CLI) networkLinkCommand() *urfavecli.Command {
	return &urfavecli.Command{
		Name: "link", Usage: "connect managed networks to existing L2 interfaces",
		Action: actionFor(c.networkLink), OnUsageError: frameworkUsageError,
		Commands: []*urfavecli.Command{
			commandLeaf("create", "connect a network to an existing interface", "<network>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkLinkCreate(ctx, command.Args().Slice(), command.String("interface"), command.String("format"))
			}, stringOption("interface", "", "existing Ethernet interface"), stringOption("format", "text", "output format: text or json")),
			outputCommand("list", "list managed network links", "", "text", c.networkLinkList),
			commandLeaf("inspect", "inspect a managed network link", "<link|network>", func(ctx context.Context, command *urfavecli.Command) int {
				return c.networkLinkInspect(ctx, command.Args().Slice(), command.String("format"))
			}, stringOption("format", "text", "output format: text or json")),
			leaf("reconcile", "reconcile a managed network link", "<link|network>", c.networkLinkReconcile),
			withAliases(leaf("remove", "remove a managed network link", "<link|network>", c.networkLinkRemove), "rm"),
		},
	}
}

func (c *CLI) stackCommand() *urfavecli.Command {
	stackFile := fileOption("file", "vm.yaml", "stack YAML file", "f")
	stackLeaf := func(name, usage, argsUsage string, options ...urfavecli.Flag) *urfavecli.Command {
		return commandLeaf(name, usage, argsUsage, func(ctx context.Context, command *urfavecli.Command) int {
			args := append([]string{name}, command.Args().Slice()...)
			return c.stack(ctx, args, stackOptions{
				bundleInput:  command.String("bundle"),
				bundleOutput: command.String("output"),
				insecure:     command.Bool("insecure"),
				format:       command.String("format"),
				legacyQEMU:   command.Bool("allow-legacy-qemu-version"),
				file:         command.String("file"), fileSet: command.IsSet("file"), buildImages: command.Bool("build"), force: command.Bool("force"),
				noCache:    command.Bool("no-cache"),
				replace:    command.Bool("replace"),
				pullPolicy: command.String("pull"), pullPolicySet: command.IsSet("pull"),
				removeOrphans: command.Bool("remove-orphans"),
				removeVolumes: command.Bool("volumes"),
				checkHealth:   command.Bool("check"), quiet: command.Bool("quiet"), checkTimeout: command.Duration("timeout"),
				identityPath: command.Bool("path"), identityPublic: command.Bool("public"),
			})
		}, options...)
	}
	return &urfavecli.Command{
		Name:  "stack",
		Usage: "manage a declarative YAML stack",
		Flags: []urfavecli.Flag{stackFile},
		Action: c.localAction(commandActionFor(func(ctx context.Context, command *urfavecli.Command) int {
			return c.stack(ctx, command.Args().Slice(), stackOptions{file: command.String("file"), checkTimeout: 2 * time.Minute})
		})),
		OnUsageError: frameworkUsageError,
		Commands: []*urfavecli.Command{
			c.localActions(stackLeaf("validate", "validate a stack file", "")),
			c.localActions(stackLeaf("config", "print normalized stack configuration", "")),
			c.stackRuntimeActions(stackLeaf("build", "build stack images", "[target...]", boolOption("no-cache", "build even when inputs match current images"))),
			c.stackRuntimeActions(stackLeaf("push", "publish stack images or a frozen bundle", "[vm... | reference]", stringOption("bundle", "", "frozen bundle directory to publish"), boolOption("replace", "replace conflicting remote tags"))),
			c.stackRuntimeActions(stackLeaf("pull", "pull all remote stack assets or a frozen bundle", "[vm... | reference]", stringOption("output", "", "new directory for a frozen bundle"), boolOption("replace", "replace conflicting local image tags"))),
			c.stackRuntimeActions(stackLeaf("up", "create and start a stack", "",
				boolOption("build", "build stack images before creating machines"),
				boolOption("no-cache", "build even when image inputs match"),
				stringOption("pull", "", "VM image pull policy: missing or never (default missing in format 0.7, never in older formats)"),
				boolOption("force", "skip confirmation and force-stop guests requiring network reconciliation"))),
			c.daemonActions(stackLeaf("list", "list known stacks", "", outputFormatFlag("text"))),
			c.daemonActions(stackLeaf("inspect", "inspect a known stack", "<stack>", outputFormatFlag("text"))),
			c.daemonActions(stackLeaf("identity", "print a known stack's guest SSH identity", "<stack>",
				boolOption("path", "print only the private key path"), boolOption("public", "print only the public key"))),
			c.stackRuntimeActions(stackLeaf("ps", "list stack machines", "",
				boolOption("check", "actively check VM health probes"), boolOption("quiet", "print stable name and health fields only", "q"),
				durationOption("timeout", 2*time.Minute, "overall health-check deadline"))),
			c.daemonActions(stackLeaf("freeze", "pause every stack machine and save a checkpoint bundle", "<stack>", stringOption("output", "", "new bundle directory outside the state directory"), boolOption("insecure", "save an unencrypted snapshot without prompting"))),
			c.daemonActions(stackLeaf("repair-checkpoint", "repair metadata lost by a legacy checkpoint restore", "<stack>", stringOption("bundle", "", "original plaintext version-1 checkpoint"))),
			c.daemonActions(stackLeaf("snapshot", "save a stack checkpoint or derive overlays from an existing bundle", "[stack]", stringOption("bundle", "", "existing plaintext checkpoint to convert to base-image overlays"), stringOption("output", "", "new bundle directory outside the state directory"), boolOption("insecure", "save an unencrypted snapshot without prompting"))),
			c.daemonActions(stackLeaf("restore", "restore and resume every machine from a checkpoint bundle", "<bundle-directory>", boolOption("allow-legacy-qemu-version", "accept a mislabeled QEMU version in a legacy device-less checkpoint"))),
			c.stackRuntimeActions(stackLeaf("stop", "stop stack machines", "[machine...]")),
			c.stackRuntimeActions(stackLeaf("down", "destroy a stack", "[stack]",
				boolOption("force", "force immediate termination of running VMs"),
				boolOption("remove-orphans", "also destroy stack-owned resources absent from the file"),
				boolOption("volumes", "also delete persistent block volumes"))),
			c.daemonActions(stackLeaf("rm", "destroy a stack by name", "<stack>",
				boolOption("force", "force immediate termination of running VMs"),
				boolOption("volumes", "also delete persistent block volumes"))),
		},
	}
}

func (c *CLI) hostCommand() *urfavecli.Command {
	return &urfavecli.Command{
		Name:         "host",
		Usage:        "inspect, install, and configure host dependencies",
		Action:       actionFor(c.host),
		OnUsageError: frameworkUsageError,
		Commands: []*urfavecli.Command{
			commandLeaf("qemu-build", "build a QEMU runtime without activating it", "OUTPUT_DIRECTORY", func(ctx context.Context, command *urfavecli.Command) int {
				return c.qemuBuild(ctx, command.Args().Slice())
			}),
			commandLeaf("qemu-use", "validate and activate an installed QEMU runtime", "DIRECTORY BUILD_ID", func(ctx context.Context, command *urfavecli.Command) int {
				return c.qemuUse(ctx, command.Args().Slice())
			}),

			commandLeaf("deps", "inspect or install host dependencies", "", func(ctx context.Context, command *urfavecli.Command) int {
				return c.hostDeps(ctx, command.Args().Slice(), command.Bool("install"), command.Bool("build-tools"), command.Bool("native-devices"), command.Bool("accept-all"))
			}, boolOption("install", "install required runtime packages"), boolOption("build-tools", "include optional image-build system packages"), boolOption("native-devices", "build and install QEMU with the native PCI frontend"), boolOption("accept-all", "accept required repository changes without prompting")),
			commandLeaf("setup", "configure the host for vm", "", func(ctx context.Context, command *urfavecli.Command) int {
				return c.hostSetup(ctx, command.Args().Slice(), host.SetupOptions{
					Apply: command.Bool("apply"), Development: command.Bool("development"),
					SkipDeps: command.Bool("skip-deps"), BuildTools: command.Bool("build-tools"), UserID: command.Int("user-id"), NativeDevices: command.Bool("native-devices"),
					DeviceBuilds: command.Bool("device-builds"), AcceptAll: command.Bool("accept-all"),
				})
			},
				boolOption("apply", "apply the displayed host setup plan"), boolOption("development", "authorize the current executable path without installing it"),
				boolOption("native-devices", "build and install QEMU with the native PCI frontend"),
				boolOption("device-builds", "install the Go toolchain and C compiler that build native devices"),
				boolOption("skip-deps", "skip host dependency installation"), boolOption("build-tools", "install optional image-build system packages"), boolOption("accept-all", "accept required repository changes without prompting"), intOption("user-id", 0, "device ACL user ID when not invoked through sudo")),
		},
	}
}

func machineAttachmentOptions() []urfavecli.Flag {
	return []urfavecli.Flag{
		&urfavecli.StringFlag{
			Name: "name", Usage: "machine name (a unique name is generated when omitted)",
			Action: func(_ context.Context, command *urfavecli.Command, value string) error {
				if strings.TrimSpace(value) == "" {
					return &commandExit{code: 2, cause: &diagnostic.Error{
						Code: diagnostic.CodeInvalidInput, Summary: "machine name is empty",
						Fields: []diagnostic.Field{{Label: "command", Value: command.FullName()}, {Label: "option", Value: "--name"}},
						Hint:   "provide a name or omit '--name' to generate one",
					}}
				}
				return nil
			},
		},
		stringSliceOption("network", "repeatable flat L2 network name"),
		stringSliceOption("ip", "repeatable network:guest address in CIDR notation"),
		stringSliceOption("mac", "repeatable network:guest MAC address override"),
	}
}

func (c *CLI) createCommand() *urfavecli.Command {
	options := append(machineAttachmentOptions(),
		stringOption("image", "", "image tag or ID"),
		stringOption("arch", "", "machine architecture: host, x86_64, or aarch64"),
		intOption("cpus", 0, "virtual CPU override"),
		intOption("memory", 0, "memory override in MiB"),
		boolOption("allow-egress", "add a host-provided egress NIC"),
		fileOption("probes-file", "", "JSON or YAML readiness and health overrides"),
	)
	return commandLeaf("create", "create a machine definition", "", func(ctx context.Context, command *urfavecli.Command) int {
		return c.create(ctx, command.Args().Slice(), createOptions{
			name: command.String("name"), networks: command.StringSlice("network"), ips: command.StringSlice("ip"),
			macs: command.StringSlice("mac"), image: command.String("image"),
			arch: command.String("arch"), cpus: command.Int("cpus"), memory: command.Int("memory"),
			allowEgress: command.Bool("allow-egress"), probesFile: command.String("probes-file"),
		})
	}, options...)
}

func (c *CLI) runCommand() *urfavecli.Command {
	options := append(machineAttachmentOptions(),
		stringSliceOption("publish", "repeatable "+runMapping+" publication", "p"),
		boolOption("allow-egress", "add a host-provided egress NIC"),
		fileOption("probes-file", "", "JSON or YAML readiness and health overrides"),
		boolOption("wait-ready", "wait for guest readiness"),
		durationOption("ready-timeout", 30*time.Minute, "maximum guest readiness wait"),
		boolOption("attach", "attach to the machine serial console after startup"),
		boolOption("detach", "return the machine ID after startup", "d"),
		stringOption("arch", "", "machine architecture: host, x86_64, or aarch64"),
		intOption("cpus", 0, "virtual CPU override"),
		intOption("memory", 0, "memory override in MiB"),
	)
	return commandLeaf("run", "create and start a machine from an image", "<image>", func(ctx context.Context, command *urfavecli.Command) int {
		return c.run(ctx, command.Args().Slice(), runOptions{
			name: command.String("name"), networks: command.StringSlice("network"), ips: command.StringSlice("ip"),
			macs: command.StringSlice("mac"), publications: command.StringSlice("publish"), allowEgress: command.Bool("allow-egress"),
			probesFile: command.String("probes-file"), waitReady: command.Bool("wait-ready"), readyTimeout: command.Duration("ready-timeout"),
			attach: command.Bool("attach"), detach: command.Bool("detach"),
			arch: command.String("arch"), cpus: command.Int("cpus"), memory: command.Int("memory"),
		})
	}, options...)
}

func (c *CLI) publishCommand() *urfavecli.Command {
	return &urfavecli.Command{
		Name: "publish", Usage: "publish a network to the host or forward a machine port", ArgsUsage: publishUsage,
		Action: actionFor(c.publish), OnUsageError: frameworkUsageError,
		Commands: []*urfavecli.Command{outputCommand("list", "list published ports", "[machine]", "text", c.publishList)},
	}
}

func (c *CLI) shellCommand() *urfavecli.Command {
	shellAction := c.passToDaemon(actionFor(c.shell))
	return &urfavecli.Command{
		Name: "shell", Usage: "open a shell or run a command in a machine", ArgsUsage: "<machine> [-- <command> [args...]]",
		SkipFlagParsing: true, OnUsageError: frameworkUsageError,
		Action: func(ctx context.Context, command *urfavecli.Command) error {
			if command.Args().Len() == 1 && (command.Args().First() == "--help" || command.Args().First() == "-h") {
				return urfavecli.ShowSubcommandHelp(command)
			}
			return shellAction(ctx, command)
		},
	}
}

func (c *CLI) machineCommand() *urfavecli.Command {
	commands := append(c.machineCommands("list"),
		c.daemonActions(leaf("console", "attach to a machine serial console", "<machine>", c.machineConsole)),
		c.daemonActions(leaf("detach-config-drive", "detach the configuration drive from a stopped machine", "<machine>", c.detachConfigDrive)),
	)
	return &urfavecli.Command{
		Name: "machine", Usage: "manage virtual machines", OnUsageError: frameworkUsageError,
		Action: func(ctx context.Context, command *urfavecli.Command) error {
			if !command.Args().Present() {
				return urfavecli.ShowSubcommandHelp(command)
			}
			var names []string
			for _, child := range commands {
				names = append(names, child.Name)
			}
			return &commandExit{code: 2, cause: unknownSubcommand("machine", command.Args().First(), strings.Join(names, ", "))}
		},
		Commands: commands,
	}
}

func (c *CLI) copyCommand() *urfavecli.Command {
	copyAction := c.passToDaemon(commandActionFor(func(ctx context.Context, command *urfavecli.Command) int {
		return c.copyFiles(ctx, command.Args().Slice(), command.FullName())
	}))
	return &urfavecli.Command{
		Name: "cp", Usage: "copy files/folders between a machine and the local filesystem", ArgsUsage: "<source> <destination>",
		SkipFlagParsing: true, OnUsageError: frameworkUsageError,
		Action: func(ctx context.Context, command *urfavecli.Command) error {
			if command.Args().Len() == 1 && (command.Args().First() == "--help" || command.Args().First() == "-h") {
				return urfavecli.ShowSubcommandHelp(command)
			}
			return copyAction(ctx, command)
		},
	}
}

func (c *CLI) healthCommand() *urfavecli.Command {
	return commandLeaf("health", "actively check machine health", "<machine> [machine...]", func(ctx context.Context, command *urfavecli.Command) int {
		return c.health(ctx, command.Args().Slice(), healthOptions{
			wait: command.Bool("wait"), timeout: command.Duration("timeout"), quiet: command.Bool("quiet"),
		})
	}, boolOption("wait", "retry until healthy"), durationOption("timeout", 2*time.Minute, "overall health-check deadline"),
		boolOption("quiet", "print stable name and status fields only", "q"))
}

func (c *CLI) lifecycleCommand(name, usage string, options ...urfavecli.Flag) *urfavecli.Command {
	return commandLeaf(name, usage, "<machine> [machine...]", func(ctx context.Context, command *urfavecli.Command) int {
		targets := command.Args().Slice()
		if len(targets) == 0 {
			return c.usageFail(requiredInput("machine", command.FullName(), command.FullName()+" <machine> [machine...]"))
		}
		for _, target := range targets {
			response, err := c.transitionMachine(ctx, name, target, command.String("accelerator"), command.Bool("force"))
			if err != nil {
				return c.fail(err)
			}
			if err := c.writeStdout("%s\n", response.Machine.ID); err != nil {
				return c.fail(err)
			}
		}
		return 0
	}, options...)
}

func acceleratorOption() urfavecli.Flag {
	return stringOption("accelerator", "auto", "QEMU accelerator policy: auto, kvm, or tcg")
}

// Machine commands use fresh flag and command instances for each parent.
func (c *CLI) machineCommands(listName string) []*urfavecli.Command {
	return []*urfavecli.Command{
		c.daemonActions(c.createCommand()),
		c.daemonActions(commandLeaf(listName, "list active machines or show a named machine in any state", "[machine]", func(ctx context.Context, command *urfavecli.Command) int {
			return c.list(ctx, command)
		}, boolOption("all", "include stopped machines", "a"),
			boolOption("quiet", "print only machine IDs", "q"),
			boolOption("no-disk", "skip disk observation for JSON output"),
			stringOption("columns", "", "comma-separated table columns"),
			stringOption("format", "text", "output format: text or json"))),
		c.daemonActions(commandLeaf("clone", "clone a stopped machine", "<machine>", func(ctx context.Context, command *urfavecli.Command) int {
			return c.clone(ctx, command.Args().Slice(), command.String("name"))
		}, stringOption("name", "", "new machine name"))),
		c.daemonActions(commandLeaf("rm", "remove machines", "<machine> [machine...]", func(ctx context.Context, command *urfavecli.Command) int {
			return c.destroy(ctx, command.Args().Slice(), command.Bool("force"), command.FullName())
		}, boolOption("force", "force immediate termination of running machines", "f"))),
		c.daemonActions(c.runCommand()),
		c.daemonActions(c.lifecycleCommand("start", "start a stopped machine", acceleratorOption())),
		c.daemonActions(c.lifecycleCommand("stop", "stop a running machine")),
		c.daemonActions(c.lifecycleCommand("restart", "restart machines", boolOption("force", "force immediate termination before restarting", "f"))),
		c.daemonActions(c.lifecycleCommand("kill", "force-stop a running or frozen machine")),
		c.daemonActions(c.lifecycleCommand("pause", "pause a running machine")),
		c.daemonActions(c.lifecycleCommand("unpause", "resume a paused machine")),
		c.copyCommand(),
		c.shellCommand(),
		c.daemonActions(commandLeaf("logs", "show a machine serial console", "<machine>", func(ctx context.Context, command *urfavecli.Command) int {
			return c.logs(ctx, command.Args().Slice(), command.Bool("follow"))
		}, boolOption("follow", "follow new serial console output", "f"))),
		c.daemonActions(c.healthCommand()),
		c.daemonActions(leaf("machine-type", "select a versioned machine type for a stopped VM", "<machine> <type>", c.setMachineType)),
		c.daemonActions(commandLeaf("wait", "wait for a machine observation or terminal power operation", "<machine>", func(ctx context.Context, cmd *urfavecli.Command) int {
			return c.waitMachine(ctx, cmd.Args().Slice(), cmd.String("observed"), cmd.String("operation"), cmd.Duration("timeout"))
		}, stringOption("observed", "", "wait for a settled machine observation: running, stopped, frozen, or ready"), stringOption("operation", "", "wait for this power operation ID"), durationOption("timeout", 2*time.Minute, "maximum wait"))),
		c.daemonActions(commandLeaf("inspect", "show machine diagnostics", "<machine> [machine...]", func(ctx context.Context, cmd *urfavecli.Command) int {
			return c.inspect(ctx, cmd.Args().Slice(), cmd.String("format"), cmd.Bool("no-wait"))
		}, outputFormatFlag("json"), boolOption("no-wait", "return the saved machine snapshot immediately"))),
	}
}

func (c *CLI) rootCommands() []*urfavecli.Command {
	commands := []*urfavecli.Command{
		c.localProcessActions(commandLeaf("setup", "install, start, or uninstall the user runtime daemon", "", func(ctx context.Context, command *urfavecli.Command) int {
			return c.setupDaemon(ctx, command.Args().Slice(), command.Bool("uninstall"))
		}, boolOption("uninstall", "stop and remove the user runtime daemon service"))),
		c.localProcessActions(commandLeaf("daemon", "run the user runtime daemon", "", func(ctx context.Context, command *urfavecli.Command) int {
			return c.daemon(ctx, command.Args().Slice(), command.Bool("command-only"))
		}, boolOption("command-only", "serve local vm commands without the guest BMC power listener"))),
		c.localActions(c.stateCommand()),
		c.daemonActions(c.publishCommand()),
		c.daemonActions(leaf("unpublish", "withdraw a published network or port", unpublishUsage, c.unpublish)),
		c.machineCommand(),
		c.daemonActions(commandLeaf("build", "build and tag an image", "<directory>", func(ctx context.Context, command *urfavecli.Command) int {
			return c.buildImage(ctx, command.Args().Slice(), command.String("tag"), command.String("from"), command.StringSlice("arg"), command.Bool("no-cache"), "vm build")
		}, stringOption("tag", "", "image tag", "t"), stringOption("from", "", "parent image name or hash"), stringSliceOption("arg", "repeatable Packer variable NAME=VALUE"), boolOption("no-cache", "build even when inputs match the current image"))),
		c.daemonActions(c.imageTagCommand()),
		c.daemonActions(c.imagePullCommand()),
		c.daemonActions(c.imagePushCommand()),
		c.daemonActions(c.imageLoginCommand()),
		c.daemonActions(c.imageLogoutCommand()),
		c.daemonActions(c.imageRemoveCommand("rmi")),
		c.daemonActions(c.imageCommand()),
		c.daemonActions(c.systemCommand()),
		c.daemonActions(c.networkCommand()),
		c.daemonActions(c.volumeCommand()),
		c.daemonActions(c.deviceCommand()),
		c.daemonActions(c.devicePackageCommand("devices")),
		c.daemonActions(c.firmwareCommand()),
		c.stackCommand(),
		c.localActions(leaf("completion", "generate a shell completion script", "<bash|zsh|fish>", c.completion)),
		c.localProcessActions(leaf("doctor", "check host readiness", "", func(ctx context.Context, args []string) int {
			if len(args) != 0 {
				return c.usageFail(unexpectedArguments("vm doctor", args, "vm doctor"))
			}
			return c.doctor(ctx)
		})),
		c.localProcessActions(c.hostCommand()),
		c.localActions(commandLeaf("version", "print build provenance and supported formats", "", func(_ context.Context, command *urfavecli.Command) int {
			if command.Args().Len() != 0 {
				return c.usageFail(unexpectedArguments("vm version", command.Args().Slice(), "vm version [--format text|json]"))
			}
			return c.printVersion(command.String("format"))
		}, stringOption("format", "text", "output format: text or json"))),
		c.localStateActions(&urfavecli.Command{Name: "__complete", Hidden: true, SkipFlagParsing: true, Action: actionFor(c.complete)}),
		c.daemonLocalActions(&urfavecli.Command{Name: "_network-anchor", Hidden: true, SkipFlagParsing: true, Action: actionFor(networkAnchor)}),
		c.daemonLocalProcessActions(&urfavecli.Command{Name: "_vsock-connect", Hidden: true, SkipFlagParsing: true, Action: actionFor(c.vsockConnect)}),
		c.daemonLocalActions(&urfavecli.Command{Name: "_tap-open", Hidden: true, SkipFlagParsing: true, Action: actionFor(c.tapOpen)}),
	}
	return append(commands, c.machineCommands("ps")...)
}
