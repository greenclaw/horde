// Package workflows embeds the two review workflows, plan-review-gate and dev-review-gate: horde install copies them from
// the binary. It sits beside them because go:embed cannot reach a parent directory.
package workflows

import "embed"

// Files holds the workflow files, one <name>.js each.
//
//go:embed *.js
var Files embed.FS
