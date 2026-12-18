package horde

import (
	"fmt"
	"io"
	"strings"

	"horde/internal/report"
)

// unquotedGlob is the first word of a shell command holding *, ? or [ outside single and double quotes, not escaped
// with a backslash and not inside $(...); the bare test words [, ], [[ and ]] are not globs.
func unquotedGlob(cmd string) string {
	var word strings.Builder
	var glob, started bool
	var quote byte
	depth := 0 // inside $( ... )
	first := ""
	end := func() {
		if started && glob && first == "" {
			if w := word.String(); w != "[" && w != "]" && w != "[[" && w != "]]" {
				first = w
			}
		}
		word.Reset()
		glob, started = false, false
	}
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case depth > 0:
			if c == '(' {
				depth++
			} else if c == ')' {
				depth--
			}
		case quote != 0:
			word.WriteByte(c)
			if c == quote {
				quote = 0
			} else if c == '\\' && quote == '"' && i+1 < len(cmd) {
				i++
				word.WriteByte(cmd[i])
			}
		case c == '\\' && i+1 < len(cmd):
			started = true
			word.WriteByte(c)
			i++
			word.WriteByte(cmd[i])
		case c == '\'' || c == '"':
			started, quote = true, c
			word.WriteByte(c)
		case c == '$' && i+1 < len(cmd) && cmd[i+1] == '(':
			started, depth = true, 1
			i++
		case c == ' ' || c == '\t':
			end()
		default:
			started = true
			word.WriteByte(c)
			if c == '*' || c == '?' || c == '[' {
				glob = true
			}
		}
	}
	end()
	return first
}

// reportGlobs prints one line per Done-when command with an unquoted glob: zsh stops on a pattern that matches
// nothing ("no matches found") before the program runs, and the ledger matches the text as written, so the executor
// cannot repair it. A warning only: a glob that matches files is legal.
func reportGlobs(prefix string, info report.BriefInfo, out io.Writer) {
	for _, c := range info.DoneCommands() {
		if w := unquotedGlob(c); w != "" {
			fmt.Fprintf(out, "%s: warning: Done-when command %q has an unquoted glob %s: zsh stops with \"no matches found\" when nothing matches; quote it\n", prefix, c, w)
		}
	}
}
