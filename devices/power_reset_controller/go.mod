module github.com/NVIDIA/vmctl/devices/power_reset_controller

go 1.26.10

require github.com/NVIDIA/vmctl v0.0.0

// Checkout builds and tests use this repository; vm builds use its embedded SDK.
replace github.com/NVIDIA/vmctl => ../..
