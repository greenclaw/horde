package report

import (
	"fmt"
	"strings"
)

func commonPrefixLen(a, b []string) int {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	return i
}

func singleLineToken(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return s
}

// tokenDiff summarises extra tokens in got and missing tokens from want using LCS after trimming common ends.
func tokenDiff(want, got []string) string {
	p := commonPrefixLen(want, got)
	wTail, gTail := want[p:], got[p:]
	s := 0
	for s < len(wTail) && s < len(gTail) && wTail[len(wTail)-1-s] == gTail[len(gTail)-1-s] {
		s++
	}
	wMid := wTail[:len(wTail)-s]
	gMid := gTail[:len(gTail)-s]

	m, n := len(wMid), len(gMid)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if wMid[i] == gMid[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}
	var missing, extra []string
	i, j := 0, 0
	for i < m && j < n {
		switch {
		case wMid[i] == gMid[j]:
			i++
			j++
		case dp[i+1][j] >= dp[i][j+1]:
			missing = append(missing, singleLineToken(wMid[i]))
			i++
		default:
			extra = append(extra, singleLineToken(gMid[j]))
			j++
		}
	}
	for ; i < m; i++ {
		missing = append(missing, singleLineToken(wMid[i]))
	}
	for ; j < n; j++ {
		extra = append(extra, singleLineToken(gMid[j]))
	}
	var parts []string
	if len(extra) > 0 {
		parts = append(parts, "extra: "+strings.Join(extra, " "))
	}
	if len(missing) > 0 {
		parts = append(parts, "missing: "+strings.Join(missing, " "))
	}
	if len(parts) == 0 {
		return ""
	}
	return "(" + strings.Join(parts, "; ") + ")"
}

// bareCommand: a segment without its subshell "(" and ")" and its go|make|git -C <dir> form, whatever the directory.
func bareCommand(text string) string {
	cmd, _ := stripClosingParen(text)
	cmd = strings.TrimSpace(strings.TrimPrefix(cmd, "("))
	if unwrapped, isFlag, _ := unwrapFlagDir(cmd, "", true, true); isFlag {
		return unwrapped
	}
	return cmd
}

// wrapperNote: " (recorded only as <row>, whose directory is not proven to be this tree)" for a check that ran
// only behind a directory change or subshell nesting the tree rules do not prove; "" without one.
func wrapperNote(row string) string {
	if row == "" {
		return ""
	}
	return fmt.Sprintf(" (recorded only as %q, whose directory is not proven to be this tree)", singleLineToken(row))
}

// compoundNote: the push alias ran in this tree, but beside commands other than a cd or pushd before it.
func compoundNote(row string) string {
	return fmt.Sprintf("ran in this tree only as part of %q, which runs other commands besides the push; run the push alone (a cd into this tree before it is fine)", singleLineToken(row))
}
