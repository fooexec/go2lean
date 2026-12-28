// Package leanassets contains the trusted Lean runtime shipped with leanhunter.
// Embedding the sources keeps installed binaries independent of a checkout;
// Lake's build products are generated in the user's content-addressed cache.
package leanassets

import "embed"

// Core contains only the core library, not generated models or example proofs.
//
//go:embed lakefile.toml lean-toolchain lake-manifest.json LeanHunter.lean LeanHunter/*.lean LeanHunter/SSA/*.lean LeanHunter/Dialect/*.lean LeanHunter/Proof/*.lean
var Core embed.FS
