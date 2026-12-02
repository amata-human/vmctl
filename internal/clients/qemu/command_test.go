// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package qemu

import (
	"errors"
	"strings"
	"testing"

	"github.com/NVIDIA/vmctl/internal/acceleration"
)

func TestCommandBuildsHardwareAndCloudInitContract(t *testing.T) {
	request := StartRequest{
		ID: "id", Name: "arm", Architecture: "aarch64", MachineType: "virt", CPUModel: "max",
		SMBIOSManufacturer: "Nvidia", SMBIOSProduct: "BlueField-3 DPU", SMBIOSSerial: "MT020000010003", NICModel: "e1000", Firmware: "/firmware/aavmf.fd", CPUs: 2, MemoryMiB: 1024,
		WaitForCloudInit: true, NICs: []NIC{{Tap: "vmttest"}},
	}
	runtime := Runtime{PIDFile: "/run/qemu.pid", QMPPath: "/run/qmp.sock", LogPath: "/run/qemu.log", SerialPath: "/run/serial.log", ConsolePath: "/run/console.sock"}
	executable, args, err := commandForHost(request, runtime, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if executable != "qemu-system-aarch64" {
		t.Fatalf("executable = %q", executable)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"virt,accel=tcg", "-cpu max", "-smbios type=1,manufacturer=Nvidia,product=BlueField-3 DPU,serial=MT020000010003", "-smbios type=2,manufacturer=Nvidia,product=BlueField-3 DPU,serial=MT020000010003", "-bios /firmware/aavmf.fd", "e1000,id=nic-device-0,bus=vm-pci-bus-1,addr=0x0.0", "socket,id=serial-console,path=/run/console.sock,server=on,wait=off,logfile=/run/serial.log,logappend=on", "chardev:serial-console"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("QEMU args missing %q: %s", want, joined)
		}
	}
}

func TestCommandAttachesRawVolumesWithStableIdentityAndAccessMode(t *testing.T) {
	request := StartRequest{
		Name: "node", Architecture: "x86_64", CPUs: 2, MemoryMiB: 1024,
		Volumes: []Volume{
			{Path: "/state/volumes/one/disk.raw", Serial: "11111111111111111111"},
			{Path: "/state/volumes/two/disk.raw", Serial: "22222222222222222222", ReadOnly: true},
		},
	}
	_, args, err := commandForHost(request, Runtime{}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-drive file=/state/volumes/one/disk.raw,if=none,id=vm-volume-0,format=raw",
		"virtio-blk-pci,id=vm-volume-device-0,drive=vm-volume-0,serial=11111111111111111111",
		"-drive file=/state/volumes/two/disk.raw,if=none,id=vm-volume-1,format=raw,readonly=on",
		"virtio-blk-pci,id=vm-volume-device-1,drive=vm-volume-1,serial=22222222222222222222",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("QEMU args missing %q: %s", want, joined)
		}
	}
}

func TestCommandRootDiskUsesDedicatedIOThread(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		for _, disk := range []string{"", "/state/machines/node/disk.qcow2"} {
			t.Run(arch+disk, func(t *testing.T) {
				request := StartRequest{Name: "node", Architecture: arch, CPUs: 2, MemoryMiB: 1024, DiskPath: disk}
				_, args, err := commandForHost(request, Runtime{}, arch)
				if err != nil {
					t.Fatal(err)
				}
				objects, attached := 0, 0
				for i := 0; i+1 < len(args); i++ {
					if args[i] == "-object" && args[i+1] == "iothread,id=vm-root-io" {
						objects++
					}
					if args[i] == "-device" && strings.HasPrefix(args[i+1], "virtio-blk-pci,id=vm-root-device,") && strings.Contains(args[i+1], ",iothread=vm-root-io") {
						attached++
					}
				}
				want := 0
				if disk != "" {
					want = 1
				}
				if objects != want || attached != want {
					t.Fatalf("root IOThread objects = %d, attached devices = %d; want %d each: %v", objects, attached, want, args)
				}
			})
		}
	}
}

func TestCommandSelectsAccelerationForHostAndGuestArchitectures(t *testing.T) {
	tests := []struct {
		name             string
		hostArchitecture string
		request          StartRequest
		kvmAvailable     bool
		wantExecutable   string
		wantMachine      string
		wantCPU          string
	}{
		{name: "host defaults to native amd64", hostArchitecture: "amd64", request: StartRequest{}, kvmAvailable: true, wantExecutable: "qemu-system-x86_64", wantMachine: "q35,accel=kvm", wantCPU: "host"},
		{name: "host defaults to native arm64", hostArchitecture: "arm64", request: StartRequest{Architecture: "host"}, kvmAvailable: true, wantExecutable: "qemu-system-aarch64", wantMachine: "virt,accel=kvm", wantCPU: "host"},
		{name: "native amd64 without KVM uses portable CPU", hostArchitecture: "amd64", request: StartRequest{Architecture: "x86_64"}, wantExecutable: "qemu-system-x86_64", wantMachine: "q35,accel=tcg", wantCPU: "qemu64"},
		{name: "emulated arm64", hostArchitecture: "amd64", request: StartRequest{Architecture: "aarch64"}, kvmAvailable: true, wantExecutable: "qemu-system-aarch64", wantMachine: "virt,accel=tcg", wantCPU: "cortex-a72"},
		{name: "nested arm64", hostArchitecture: "arm64", request: StartRequest{Architecture: "arm64", MachineType: "virt,virtualization=on", CPUModel: "host,sve=off", Accelerator: acceleration.KVM}, kvmAvailable: true, wantExecutable: "qemu-system-aarch64", wantMachine: "virt,virtualization=on,accel=kvm", wantCPU: "host,sve=off"},
		{name: "native arm64", hostArchitecture: "arm64", request: StartRequest{Architecture: "arm64"}, kvmAvailable: true, wantExecutable: "qemu-system-aarch64", wantMachine: "virt,accel=kvm", wantCPU: "host"},
		{name: "forced TCG on native host", hostArchitecture: "amd64", request: StartRequest{Architecture: "amd64", Accelerator: acceleration.TCG}, kvmAvailable: true, wantExecutable: "qemu-system-x86_64", wantMachine: "q35,accel=tcg", wantCPU: "qemu64"},
		{name: "required KVM on native host", hostArchitecture: "amd64", request: StartRequest{Architecture: "amd64", Accelerator: acceleration.KVM}, kvmAvailable: true, wantExecutable: "qemu-system-x86_64", wantMachine: "q35,accel=kvm", wantCPU: "host"},
		{name: "explicit acceleration", hostArchitecture: "arm64", request: StartRequest{Architecture: "arm64", MachineType: "virt,accel=tcg"}, kvmAvailable: true, wantExecutable: "qemu-system-aarch64", wantMachine: "virt,accel=tcg", wantCPU: "cortex-a72"},
		{name: "explicit KVM is not replaced", hostArchitecture: "amd64", request: StartRequest{Architecture: "x86_64", MachineType: "q35,accel=kvm"}, wantExecutable: "qemu-system-x86_64", wantMachine: "q35,accel=kvm", wantCPU: "host"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := test.request
			request.Name, request.CPUs, request.MemoryMiB = "node", 1, 512
			executable, args, err := commandForHostKVM(request, Runtime{}, test.hostArchitecture, test.kvmAvailable)
			if err != nil {
				t.Fatal(err)
			}
			if executable != test.wantExecutable {
				t.Fatalf("QEMU executable = %q, want %q", executable, test.wantExecutable)
			}
			joined := strings.Join(args, " ")
			for _, want := range []string{"-machine " + test.wantMachine, "-cpu " + test.wantCPU} {
				if !strings.Contains(joined, want) {
					t.Fatalf("QEMU args missing %q: %s", want, joined)
				}
			}
			if strings.Count(joined, "accel=") != 1 {
				t.Fatalf("QEMU args contain duplicate acceleration: %s", joined)
			}
		})
	}
}

func TestCommandRejectsUnsatisfiedAccelerationPolicy(t *testing.T) {
	tests := []struct {
		name    string
		request StartRequest
		host    string
		want    error
	}{
		{
			name: "machine type conflict", host: "amd64", want: ErrAccelerationConflict,
			request: StartRequest{Architecture: "amd64", MachineType: "q35,accel=kvm", Accelerator: acceleration.TCG},
		},
		{
			name: "cross architecture KVM", host: "amd64", want: ErrKVMUnavailable,
			request: StartRequest{Architecture: "aarch64", Accelerator: acceleration.KVM},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, _, err := commandForHostKVM(test.request, Runtime{}, test.host, true)
			if !errors.Is(err, test.want) {
				t.Fatalf("command error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestCommandUsesStrictIndexedNetworkBootForARM(t *testing.T) {
	request := StartRequest{
		Name: "dpu", Architecture: "aarch64", CPUs: 4, MemoryMiB: 4096,
		DiskPath: "/images/dpu.qcow2", BootOnceNetwork: true,
		NICs: []NIC{{Tap: "vmtdpu"}},
	}
	_, args, err := commandForHost(request, Runtime{}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-drive file=/images/dpu.qcow2,if=none,id=vm-root-disk,format=qcow2",
		"virtio-blk-pci,id=vm-root-device,drive=vm-root-disk,bootindex=2",
		"virtio-net-pci,id=nic-device-0,bus=vm-pci-bus-2,addr=0x0.0,multifunction=on,netdev=l2,bootindex=1",
		"-boot strict=on",
		"-S",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("ARM QEMU args missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "once=n,order=cn") {
		t.Fatalf("ARM QEMU args contain unsupported legacy boot device list: %s", joined)
	}
}

func TestCommandUsesStrictIndexedNetworkBootForX86(t *testing.T) {
	request := StartRequest{
		Name: "host", Architecture: "x86_64", CPUs: 4, MemoryMiB: 4096,
		DiskPath: "/images/host.qcow2", BootOnceNetwork: true,
		NICs: []NIC{{Slot: 0, DeviceID: "nic-device-0", NetdevID: "nic-netdev-0", Tap: "vmthost"}},
	}
	_, args, err := commandForHost(request, Runtime{}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"-drive file=/images/host.qcow2,if=none,id=vm-root-disk,format=qcow2",
		"virtio-blk-pci,id=vm-root-device,drive=vm-root-disk,bootindex=2",
		"virtio-net-pci,id=nic-device-0,bus=vm-pci-bus-2,addr=0x0.0,multifunction=on,netdev=nic-netdev-0,bootindex=1",
		"-boot strict=on",
		"-S",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("x86 QEMU args missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "once=n,order=cn") {
		t.Fatalf("x86 QEMU args contain legacy boot device list: %s", joined)
	}
}

func TestCommandUsesStrictDiskOnlyBootForARM(t *testing.T) {
	request := StartRequest{
		Name: "dpu", Architecture: "aarch64", CPUs: 4, MemoryMiB: 4096,
		DiskPath: "/images/dpu.qcow2", NICs: []NIC{{Tap: "vmtdpu"}},
	}
	_, args, err := commandForHost(request, Runtime{}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"virtio-blk-pci,id=vm-root-device,drive=vm-root-disk,bootindex=1",
		"-boot strict=on",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("ARM QEMU args missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "bootindex=2") || strings.Contains(joined, "netdev=l2,bootindex=") || strings.Contains(joined, " -S") {
		t.Fatalf("disk-only ARM QEMU args prioritize the network: %s", joined)
	}
}

func TestCommandUsesStrictDiskOnlyBootForX86(t *testing.T) {
	request := StartRequest{
		Name: "host", Architecture: "x86_64", CPUs: 4, MemoryMiB: 4096,
		DiskPath: "/images/host.qcow2",
		NICs:     []NIC{{Slot: 0, DeviceID: "nic-device-0", NetdevID: "nic-netdev-0", Tap: "vmthost"}},
	}
	_, args, err := commandForHost(request, Runtime{}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"virtio-blk-pci,id=vm-root-device,drive=vm-root-disk,bootindex=1",
		"-boot strict=on",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("x86 QEMU args missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "bootindex=2") || strings.Contains(joined, "netdev=nic-netdev-0,bootindex=") || strings.Contains(joined, " -S") {
		t.Fatalf("disk-only x86 QEMU args prioritize the network: %s", joined)
	}
}

func TestCommandUsesEgressForIndexedNetworkBootOnARM(t *testing.T) {
	request := StartRequest{
		Name: "dpu", Architecture: "aarch64", CPUs: 4, MemoryMiB: 4096,
		DiskPath: "/images/dpu.qcow2", BootOnceNetwork: true, AllowEgress: true,
	}
	_, args, err := commandForHost(request, Runtime{}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "virtio-net-pci,bus=vm-pci-bus-2,addr=0x0.0,multifunction=on,netdev=egress,id="+oneShotNetworkBootDeviceID+",bootindex=1") {
		t.Fatalf("ARM QEMU args do not prioritize the only network device: %s", joined)
	}
	if !strings.Contains(joined, " -S") {
		t.Fatalf("ARM QEMU does not start paused while one-shot network boot is configured: %s", joined)
	}
}

func TestCommandRejectsUnsupportedArchitecture(t *testing.T) {
	_, _, err := command(StartRequest{Architecture: "mips"}, Runtime{})
	if err == nil || !strings.Contains(err.Error(), "unsupported QEMU architecture") {
		t.Fatalf("command error = %v", err)
	}
}

func TestCommandEmitsSharedHardwareTopology(t *testing.T) {
	_, args, err := command(StartRequest{Name: "node", Architecture: "x86_64", NICs: []NIC{{Slot: 2, DeviceID: "nic-device-2", NetdevID: "nic-netdev-2", Tap: "tap-data"}}}, Runtime{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(args, " "), "id=nic-device-2,bus=vm-pci-bus-1,addr=0x0.0,multifunction=on,netdev=nic-netdev-2") {
		t.Fatal("NIC did not use its assigned position")
	}
	assertNoPCICollisions(t, args)
}

func TestCommandMemoryMerge(t *testing.T) {
	machineArgument := func(t *testing.T, request StartRequest) string {
		t.Helper()
		_, args, err := commandForHost(request, Runtime{}, request.Architecture)
		if err != nil {
			t.Fatal(err)
		}
		for index, arg := range args {
			if arg == "-machine" && index+1 < len(args) {
				return args[index+1]
			}
		}
		t.Fatalf("no -machine argument: %v", args)
		return ""
	}
	for _, test := range []struct {
		name    string
		request StartRequest
		want    string
	}{
		{"default", StartRequest{Architecture: "arm64", MachineType: "virt,virtualization=on,gic-version=3"}, "virt,virtualization=on,gic-version=3,accel=tcg"},
		{"disabled", StartRequest{Architecture: "arm64", MachineType: "virt,virtualization=on,gic-version=3", MemoryMergeDisabled: true}, "virt,virtualization=on,gic-version=3,accel=tcg,mem-merge=off"},
		{"disabled q35", StartRequest{Architecture: "amd64", MachineType: "q35", MemoryMergeDisabled: true}, "q35,accel=tcg,mem-merge=off"},
		{"machine type property only", StartRequest{Architecture: "arm64", MachineType: "virt,mem-merge=off"}, "virt,mem-merge=off,accel=tcg"},
		{"disabled with HugeTLB", StartRequest{Architecture: "arm64", MachineType: "virt", MemoryMiB: 2048, HugetlbBacked: true, MemoryMergeDisabled: true}, "virt,accel=tcg,memory-backend=vm-ram,mem-merge=off"},
	} {
		t.Run(test.name, func(t *testing.T) {
			test.request.Name, test.request.CPUs = "node", 2
			if test.request.MemoryMiB == 0 {
				test.request.MemoryMiB = 1024
			}
			test.request.Accelerator = acceleration.TCG
			if got := machineArgument(t, test.request); got != test.want {
				t.Fatalf("-machine = %q, want %q", got, test.want)
			}
		})
	}
	for _, property := range []string{"mem-merge=off", "mem-merge=on"} {
		_, _, err := commandForHost(StartRequest{Architecture: "arm64", MachineType: "virt," + property, MemoryMergeDisabled: true}, Runtime{}, "arm64")
		want := "memory_merge conflicts with the machine type mem-merge property\n  hint: remove mem-merge from machine_type when memory_merge is set"
		if err == nil || err.Error() != want {
			t.Fatalf("property=%s error=%v, want %q", property, err, want)
		}
	}
}

func TestCommandHugeTLBBacking(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		for _, enabled := range []bool{false, true} {
			_, args, err := commandForHost(StartRequest{Name: "node", Architecture: arch, CPUs: 2, MemoryMiB: 327680, HugetlbBacked: enabled}, Runtime{}, arch)
			if err != nil {
				t.Fatal(err)
			}
			joined := strings.Join(args, " ")
			for _, setting := range []string{"memory-backend=vm-ram", "-object memory-backend-memfd,id=vm-ram,size=327680M,hugetlb=on,prealloc=on"} {
				if strings.Contains(joined, setting) != enabled {
					t.Fatalf("arch=%s enabled=%t: %s", arch, enabled, joined)
				}
			}
		}
	}
	_, _, err := commandForHost(StartRequest{Architecture: "arm64", MachineType: "virt,memory-backend=custom", HugetlbBacked: true}, Runtime{}, "arm64")
	want := "HugeTLB backing conflicts with the machine memory backend\n  hint: remove memory-backend from machine_type when hugetlb_backed is true"
	if err == nil || err.Error() != want {
		t.Fatalf("error=%v, want %q", err, want)
	}
}

// Keep root disks compatible with hosts where io_uring is unavailable.
func TestCommandRootDiskUsesDefaultAIO(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		t.Run(arch, func(t *testing.T) {
			_, args, err := commandForHost(StartRequest{Name: "node", Architecture: arch, CPUs: 2, MemoryMiB: 1024, DiskPath: "/root.qcow2"}, Runtime{}, arch)
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "-drive" && strings.HasPrefix(args[i+1], "file=/root.qcow2,") {
					found = true
					if strings.Contains(args[i+1], ",aio=") || !strings.Contains(args[i+1], ",cache=none") {
						t.Fatalf("root disk must retain direct I/O without forcing an AIO backend: %s", args[i+1])
					}
				}
			}
			if !found {
				t.Fatal("root disk was not configured")
			}
		})
	}
}

func TestEgressUsesReconnectablePasstSocket(t *testing.T) {
	request := StartRequest{Architecture: "x86_64", CPUs: 1, MemoryMiB: 512, AllowEgress: true, PortForwards: []PortForward{{Protocol: "tcp", ListenAddress: "127.0.0.1", HostPort: 8080, GuestPort: 80}}}
	_, args, err := commandForHost(request, Runtime{QMPPath: "/run/user/1000/vm/id/generation/qmp.sock"}, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	want := "stream,id=egress,server=off,addr.type=unix,addr.path=/run/user/1000/vm/id/generation/egress.sock,reconnect-ms=1000"
	if !strings.Contains(joined, want) {
		t.Fatalf("missing passt backend: %s", joined)
	}
	if strings.Contains(joined, "user,id=egress") || strings.Contains(joined, "hostfwd=") {
		t.Fatalf("SLIRP remains active: %s", joined)
	}
}

func TestCommandNetbootProtocolsHTTPDisablesFirmwarePXE(t *testing.T) {
	pxeOff := "-fw_cfg name=opt/org.tianocore/IPv4PXESupport,string=no -fw_cfg name=opt/org.tianocore/IPv6PXESupport,string=no"
	for _, arch := range []string{"amd64", "arm64"} {
		for _, protocols := range [][]string{nil, {"http"}} {
			request := StartRequest{Name: "dpu", Architecture: arch, CPUs: 2, MemoryMiB: 1024, Firmware: "/firmware/edk2.fd", NetbootProtocols: protocols}
			_, args, err := commandForHost(request, Runtime{}, arch)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(strings.Join(args, " "), pxeOff); got != (protocols != nil) {
				t.Fatalf("arch=%s protocols=%v: PXE disabled=%t: %v", arch, protocols, got, args)
			}
		}
	}
	_, _, err := commandForHost(StartRequest{Name: "dpu", Architecture: "arm64", NetbootProtocols: []string{"http"}}, Runtime{}, "arm64")
	want := "HTTP-only network boot needs UEFI firmware\n  machine: dpu\n  netboot protocols: http\n  hint: set firmware to an EDK2 (OVMF or AAVMF) image, or remove netboot"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
	// EDK2 has no runtime switch for UEFI HTTP boot, so PXE alone cannot be launched.
	_, _, err = commandForHost(StartRequest{Name: "dpu", Architecture: "arm64", Firmware: "/firmware/edk2.fd", NetbootProtocols: []string{"pxe"}}, Runtime{}, "arm64")
	if err == nil || !strings.HasPrefix(err.Error(), "netboot protocols are unsupported") {
		t.Fatalf("error = %v", err)
	}
}
