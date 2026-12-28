// Package leanassets contains the trusted Lean runtime shipped with countersign.
// Embedding the sources keeps installed binaries independent of a checkout;
// Lake's build products are generated in the user's content-addressed cache.
package leanassets

import "embed"

// Core contains only the core library, not generated models or example proofs.
//
//go:embed lakefile.toml lean-toolchain lake-manifest.json Countersign.lean Countersign/*.lean Countersign/SSA/*.lean Countersign/Dialect/*.lean Countersign/Proof/*.lean
var Core embed.FS
