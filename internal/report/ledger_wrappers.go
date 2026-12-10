package report

import (
	"path/filepath"
	"strings"
)

// unquoteLiteralDir strips a single pair of matching outer quotes when the literal contains no embedded quotes or escapes.
func unquoteLiteralDir(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		inner := raw[1 : len(raw)-1]
		if strings.ContainsRune(inner, '\'') {
			return "", false
		}
		return inner, true
	}
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		inner := raw[1 : len(raw)-1]
		if strings.ContainsAny(inner, `"\\`) {
			return "", false
		}
		return inner, true
	}
	if strings.ContainsAny(raw, " \t\r\n'\"\\") {
		return "", false
	}
	return raw, true
}

func isAbsLiteralDir(raw string) bool {
	u, ok := unquoteLiteralDir(raw)
	return ok && filepath.IsAbs(u)
}

// directoryInTree accepts a literal relative directory (optionally single- or double-quoted) that cannot escape the
// command's cwd, or an absolute directory that resolves into the recorded tree. Shell expansions and unresolvable
// absolute paths are not proof.
func directoryInTree(dir, tree string) bool {
	if tree == "" {
		return false
	}
	unquoted, ok := unquoteLiteralDir(dir)
	if !ok || strings.TrimSpace(unquoted) == "" || strings.ContainsAny(unquoted, "\t\r\n$`~\\*?[{}") {
		return false
	}
	if strings.Contains("/"+unquoted+"/", "/../") {
		return false
	}
	// ponytail: the ledger has no cwd, so relative symlinks can escape and CDPATH can redirect cd; record cwd to close this.
	clean := filepath.Clean(unquoted)
	if !filepath.IsAbs(clean) {
		return true
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return false
	}
	root := TreeRoot(resolved)
	return root != "" && sameTree(root, tree)
}

func validWrappedDir(raw, targetTree string, isCD, waiveTree, allowRel bool) bool {
	unquoted, ok := unquoteLiteralDir(raw)
	if !ok || strings.TrimSpace(unquoted) == "" || strings.ContainsAny(unquoted, "\t\r\n$`~\\*?[{}") {
		return false
	}
	if isCD && (strings.HasPrefix(unquoted, "-") || strings.HasPrefix(unquoted, "+")) {
		return false
	}
	if waiveTree {
		return !strings.Contains("/"+unquoted+"/", "/../")
	}
	if !allowRel && !isAbsLiteralDir(raw) {
		return false
	}
	return directoryInTree(raw, targetTree)
}

// splitTrailingClose finds the last unquoted ')' in w that closes a surrounding subshell (more ')' than '(' seen in w).
func splitTrailingClose(w string) (before, after string, ok bool) {
	var quote rune
	openCount, closeCount := 0, 0
	pos := -1
	for i := 0; i < len(w); i++ {
		c := rune(w[i])
		switch {
		case quote != 0:
			if c == '\\' && quote == '"' && i+1 < len(w) {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '\\' && i+1 < len(w):
			i++
		case c == '\'' || c == '"':
			quote = c
		case c == '(':
			openCount++
		case c == ')':
			closeCount++
			if closeCount > openCount {
				pos = i
			}
		}
	}
	if pos < 0 {
		return "", "", false
	}
	return w[:pos], w[pos+1:], true
}

// stripClosingParen strips a trailing subshell ')' (and any redirect attached to it) from a normalised command.
func stripClosingParen(s string) (string, bool) {
	words := shellWords(s)
	if len(words) == 0 {
		return s, false
	}
	if words[len(words)-1] == ")" {
		return strings.Join(words[:len(words)-1], " "), true
	}
	if before, after, ok := splitTrailingClose(words[len(words)-1]); ok {
		m := redirectRe.FindStringSubmatch(after)
		if after == "" || (m != nil && m[2] != "") {
			if before == "" {
				words = words[:len(words)-1]
			} else {
				words[len(words)-1] = before
			}
			return strings.Join(words, " "), true
		}
	}
	if len(words) >= 2 {
		if before, after, ok := splitTrailingClose(words[len(words)-2]); ok {
			if m := redirectRe.FindStringSubmatch(after); m != nil && m[2] == "" {
				if before == "" {
					words = words[:len(words)-2]
				} else {
					words[len(words)-2] = before
					words = words[:len(words)-1]
				}
				return strings.Join(words, " "), true
			}
		}
	}
	return s, false
}

// unwrapFlagDir reads "go|make|git -C <dir> <rest>" as "<program> <rest>" run in dir; only -C as the first word after
// the program (git -c k=v -C, a second -C, --git-dir and --work-tree are not unwrapped).
func unwrapFlagDir(s, targetTree string, waiveTree, allowRel bool) (cmd string, wrapped bool, valid bool) {
	words := shellWords(s)
	if len(words) >= 3 && (words[0] == "go" || words[0] == "make" || words[0] == "git") && words[1] == "-C" {
		u, _ := unquoteLiteralDir(words[2])
		valid = !strings.HasPrefix(u, "-") && validWrappedDir(words[2], targetTree, false, waiveTree, allowRel)
		cmd = words[0]
		if len(words) > 3 {
			cmd += " " + strings.Join(words[3:], " ")
		}
		return cmd, true, valid
	}
	return "", false, false
}

// parseDirChange recognises cd, pushd, popd, and their builtin/command or brace-group prefixes.
func parseDirChange(text string) (dir string, ok bool) {
	t := strings.TrimSpace(text)
	if strings.HasPrefix(t, "{") {
		t = strings.TrimSpace(strings.TrimPrefix(t, "{"))
		t = strings.TrimSpace(strings.TrimSuffix(t, "}"))
	}
	words := shellWords(t)
	for len(words) > 0 && (words[0] == "builtin" || words[0] == "command") {
		words = words[1:]
		for len(words) > 0 && strings.HasPrefix(words[0], "-") {
			words = words[1:]
		}
	}
	if len(words) == 0 {
		return "", false
	}
	switch words[0] {
	case "cd", "pushd":
		return strings.TrimSpace(strings.Join(words[1:], " ")), true
	case "popd":
		return "", true
	default:
		return "", false
	}
}

func parseSubshellCD(text string) (dir string, ok bool) {
	rest, hasParen := strings.CutPrefix(text, "(")
	if !hasParen {
		return "", false
	}
	return parseDirChange(rest)
}

type segEval struct {
	inTree  bool
	cmd     string
	wrapped bool
	// literal and literalInTree: a go|make|git -C row as written and how it was judged before the unwrap.
	literal       string
	literalInTree bool
}

// asWritten: a check written in the -C form itself matches a row that holds it as written, judged without the unwrap.
func (ev segEval) asWritten(want string) segEval {
	if ev.literal != "" && ev.literal == want {
		ev.cmd, ev.inTree, ev.wrapped = want, ev.literalInTree, false
	}
	return ev
}

type subFrame struct {
	cdChecked       bool
	cdOK            bool
	cdGroup         int
	outerInTree     bool
	outerRelAllowed bool
}

// evalSegments tracks subshell scopes and preceding directory changes (cd/pushd/popd) to determine which segments
// run in checkTree and to unwrap directory wrappers ((cd <dir> && <check>), go -C <dir>, make -C <dir>, git -C <dir>). Rows from
// another tree (or with an empty rowTree) start out-of-tree for relative dirs and only enter checkTree through an
// absolute directory wrapper resolving into checkTree.
func evalSegments(segs []segment, rowTree, checkTree string, waiveTree bool) []segEval {
	res := make([]segEval, len(segs))
	targetTree := checkTree
	if targetTree == "" {
		targetTree = rowTree
	}
	otherTree := rowTree != "" && checkTree != "" && !sameTree(rowTree, checkTree)
	outerBadCD := otherTree
	outerKnownInTree := !otherTree && rowTree != ""
	outerRecoveredGroup := -1
	var stack []subFrame

	updateOuterDir := func(dir string, group int, piped bool) {
		if piped {
			allowRel := (outerKnownInTree && !outerBadCD) || outerRecoveredGroup == group
			if !validWrappedDir(dir, targetTree, true, waiveTree, allowRel) || (outerBadCD && outerRecoveredGroup != group) {
				outerBadCD = true
				outerRecoveredGroup = -1
			}
			return
		}
		switch {
		case !outerBadCD:
			if !validWrappedDir(dir, targetTree, true, waiveTree, outerKnownInTree) {
				outerBadCD = true
				outerRecoveredGroup = -1
			}
		case outerRecoveredGroup == group:
			if !validWrappedDir(dir, targetTree, true, waiveTree, true) {
				outerRecoveredGroup = -1
			}
		default:
			if isAbsLiteralDir(dir) && validWrappedDir(dir, targetTree, true, waiveTree, false) {
				outerRecoveredGroup = group
			} else {
				outerRecoveredGroup = -1
			}
		}
	}

	for i, s := range segs {
		outerOK := !outerBadCD || outerRecoveredGroup == s.group
		curRelAllowed := (outerKnownInTree && !outerBadCD) || outerRecoveredGroup == s.group
		var inTree bool
		switch len(stack) {
		case 0:
			inTree = outerOK
		case 1:
			f := stack[0]
			if f.cdChecked {
				inTree = f.cdOK && f.cdGroup == s.group
			} else {
				inTree = f.outerInTree
			}
		default:
			inTree = false
		}

		if !s.piped {
			cur := s.text
			wrapped := false
			var literal string
			var literalInTree bool
			if inTree && len(stack) > 0 {
				if trimmed, closed := stripClosingParen(cur); closed {
					cur = trimmed
					wrapped = true
				} else if stack[len(stack)-1].cdChecked {
					wrapped = true
				}
			}
			if inTree || len(stack) == 0 {
				flagRelAllowed := inTree && curRelAllowed
				if inTree && len(stack) > 0 {
					f := stack[len(stack)-1]
					if f.cdChecked {
						flagRelAllowed = true
					} else {
						flagRelAllowed = f.outerRelAllowed
					}
				}
				if unwrapped, isFlag, flagOK := unwrapFlagDir(cur, targetTree, waiveTree, flagRelAllowed); isFlag {
					literal, literalInTree = cur, inTree
					if !flagOK {
						inTree = false
					} else {
						inTree = true
						cur = unwrapped
						wrapped = true
					}
				}
			}
			res[i] = segEval{inTree: inTree, cmd: cur, wrapped: wrapped, literal: literal, literalInTree: literalInTree}
		} else {
			res[i] = segEval{inTree: inTree, cmd: s.text}
		}

		// Update subshell stack and outer directory state for subsequent segments.
		if !s.piped {
			switch dir, isSubCD := parseSubshellCD(s.text); {
			case isSubCD:
				if _, closed := stripClosingParen(dir); !closed {
					stack = append(stack, subFrame{
						cdChecked:       true,
						cdOK:            validWrappedDir(dir, targetTree, true, waiveTree, curRelAllowed),
						cdGroup:         s.group,
						outerInTree:     outerOK,
						outerRelAllowed: curRelAllowed,
					})
				}
			case strings.HasPrefix(s.text, "("):
				if _, closed := stripClosingParen(s.text); !closed {
					stack = append(stack, subFrame{
						outerInTree:     outerOK,
						outerRelAllowed: curRelAllowed,
					})
				}
			default:
				if dir, isCD := parseDirChange(s.text); isCD {
					cleanDir, closed := stripClosingParen(dir)
					if closed && len(stack) > 0 {
						stack = stack[:len(stack)-1]
					} else if len(stack) == 0 {
						updateOuterDir(dir, s.group, false)
					} else {
						top := &stack[len(stack)-1]
						if !top.cdChecked {
							top.cdChecked = true
							top.cdGroup = s.group
							top.cdOK = validWrappedDir(cleanDir, targetTree, true, waiveTree, top.outerRelAllowed)
						} else {
							subRel := top.cdOK && top.cdGroup == s.group
							if !subRel || !validWrappedDir(cleanDir, targetTree, true, waiveTree, true) {
								top.cdOK = false
							}
						}
					}
				} else if _, closed := stripClosingParen(s.text); closed && len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
		} else if len(s.stages) > 0 {
			first := s.stages[0]
			pushed := false
			if _, isSubCD := parseSubshellCD(first); isSubCD {
				stack = append(stack, subFrame{
					cdChecked:       true,
					cdOK:            false,
					cdGroup:         s.group,
					outerInTree:     outerOK,
					outerRelAllowed: curRelAllowed,
				})
				pushed = true
			} else if strings.HasPrefix(first, "(") {
				if _, closed := stripClosingParen(first); !closed {
					stack = append(stack, subFrame{
						outerInTree:     outerOK,
						outerRelAllowed: curRelAllowed,
					})
					pushed = true
				}
			}
			for idx, st := range s.stages {
				if idx == 0 && pushed {
					continue
				}
				if len(stack) == 0 {
					if dir, isCD := parseDirChange(st); isCD {
						updateOuterDir(dir, s.group, true)
					}
				}
			}
			lastStage := s.stages[len(s.stages)-1]
			if _, closed := stripClosingParen(lastStage); closed && len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		}
	}
	return res
}

// directoryWrapperMatches recognises (cd <dir> && <check>), go -C <dir> <rest>, make -C <dir> <rest> and git -C <dir> <rest>.
func directoryWrapperMatches(segs []segment, i int, want, tree string) bool {
	evals := evalSegments(segs, tree, tree, false)
	if i < 0 || i >= len(evals) {
		return false
	}
	return evals[i].inTree && evals[i].wrapped && evals[i].cmd == want
}
