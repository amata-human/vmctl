module github.com/NVIDIA/vmctl/pkg/device/native/testdata/pci-vpd

go 1.26.10

require github.com/NVIDIA/vmctl v0.0.0

// Checkout builds and tests use this repository; vm builds use its embedded SDK.
replace github.com/NVIDIA/vmctl => ../../../../..
