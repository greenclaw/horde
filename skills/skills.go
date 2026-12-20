// Package skills embeds the delegate skill, so a horde built without a clone (go install) can install it. It sits beside
// the skill because go:embed cannot reach a parent directory.
package skills

import "embed"

// Files holds the directory delegate (names starting with . or _ left out, as go:embed does).
//
//go:embed delegate
var Files embed.FS
