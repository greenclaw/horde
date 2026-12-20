package horde

import (
	"fmt"
	"io"
	"strings"

	"github.com/greenclaw/horde/internal/report"
)

// unquotedGlob is the first word of a shell command holding *, ? or [ outside single and double quotes, not escaped
// with a backslash and not inside $(...), $((...)), `...` or a $ expansion ($?, $*, ${x:-*}); | ; & ( ) split words.
// A command with [[ or case is skipped: zsh does not expand the patterns there. The bare test words [ and ] are not globs.
func unquotedGlob(cmd string) string {
	if strings.Contains(cmd, "[[") || strings.HasPrefix(strings.TrimSpace(cmd), "case ") {
		return ""
	}
	var word strings.Builder
	var glob, started bool
	var quote, subQuote byte // quote: around a word; subQuote: inside $(...) or backticks
	depth, brace, tick := 0, 0, false
	first := ""
	end := func() {
		if started && glob && first == "" {
			if w := word.String(); w != "[" && w != "]" {
				first = w
			}
		}
		word.Reset()
		glob, started = false, false
	}
	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case subQuote != 0:
			if c == subQuote {
				subQuote = 0
			} else if c == '\\' && subQuote == '"' {
				i++
			}
		case depth > 0 || tick:
			switch {
			case c == '\'' || c == '"':
				subQuote = c
			case c == '\\':
				i++
			case c == '`' && tick:
				tick = false
			case c == '(' && depth > 0:
				depth++
			case c == ')' && depth > 0:
				depth--
			}
		case brace > 0:
			if c == '}' {
				brace--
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
		case c == '`':
			started, tick = true, true
		case c == '$' && i+1 < len(cmd):
			started = true
			switch n := cmd[i+1]; {
			case n == '(':
				depth = 1
			case n == '{':
				brace = 1
			}
			i++ // the char after $ ($? $* $# $1) is no pattern
		case c == ' ' || c == '\t' || c == '|' || c == ';' || c == '&' || c == '(' || c == ')':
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
