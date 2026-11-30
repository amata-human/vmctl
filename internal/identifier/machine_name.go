// SPDX-FileCopyrightText: Copyright (c) 2026 NVIDIA CORPORATION & AFFILIATES. All rights reserved.
// SPDX-License-Identifier: MIT

package identifier

import (
	"crypto/sha256"
	"strconv"
)

// AvailableMachineName selects two words from a random machine ID and adds a
// numeric suffix if the name is taken. The ID keeps the initial choice stable
// from preflight to registration without reserving the name early.
func AvailableMachineName(id string, machines []Candidate) string {
	adjectives := [...]string{
		"agile", "alert", "bold", "bright", "brisk", "calm", "careful", "clever",
		"cool", "curious", "daring", "deft", "eager", "fair", "gentle", "happy",
		"keen", "kind", "lively", "lucky", "merry", "nimble", "patient", "playful",
		"proud", "quick", "quiet", "sharp", "steady", "swift", "warm", "witty",
	}
	names := [...]string{
		"archimedes", "babbage", "banach", "bell", "bohr", "boole", "carson", "curie",
		"darwin", "dirac", "euler", "faraday", "fermat", "fourier", "franklin", "gauss",
		"hamilton", "hopper", "hypatia", "johnson", "kepler", "laplace", "liskov", "lovelace",
		"maxwell", "newton", "noether", "ohm", "pascal", "raman", "tesla", "turing",
	}
	digest := sha256.Sum256([]byte(id))
	base := adjectives[int(digest[0])%len(adjectives)] + "_" + names[int(digest[1])%len(names)]
	taken := make(map[string]bool, len(machines))
	for _, machine := range machines {
		taken[machine.Name] = true
	}
	candidate := base
	for suffix := 2; taken[candidate]; suffix++ {
		candidate = base + strconv.Itoa(suffix)
	}
	return candidate
}
