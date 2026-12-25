package report

import (
	"fmt"
	"slices"
	"strings"
)

var statusValues = []string{"success", "partial_success", "blocked", "failed"}

// fillHint names the allowed values, and what success claims, where an executor reads first. Code cannot check the claim.
func fillHint() string {
	return "fill: status one of " + strings.Join(statusValues, "|") + "; success means that every Done-when line holds on the last commit " +
		"and every stage of the executor is done; otherwise the status is partial_success and deviations names what does not hold or was not run"
}

// schemaProblems is report.json against the schema, one problem per violation.
func schemaProblems(r map[string]any) []string {
	var p []string
	add := func(format string, a ...any) { p = append(p, fmt.Sprintf(format, a...)) }
	str := func(path string, v any, present bool) (string, bool) {
		s, ok := v.(string)
		if !present {
			add("%s: required (a string)", path)
		} else if !ok {
			add("%s: expected a string, got %s", path, typeName(v))
		}
		return s, ok
	}

	if _, ok := r["task_id"]; !ok {
		add("task_id: required (a string)")
	} else {
		str("task_id", r["task_id"], true)
	}
	if _, ok := r["status"]; !ok {
		add("status: required, one of %s", strings.Join(statusValues, ", "))
	} else if s, isString := r["status"].(string); !slices.Contains(statusValues, s) {
		got := fmt.Sprintf("%q", s)
		if !isString {
			got = typeName(r["status"])
		}
		add("status: expected one of %s, got %s", strings.Join(statusValues, ", "), got)
	}
	if s, ok := str("summary", r["summary"], r["summary"] != nil); ok && strings.TrimSpace(s) == "" {
		add("summary: must not be empty")
	}

	for _, k := range stringArrays {
		v, has := r[k]
		if !has {
			add("%s: required (an array of strings, may be empty)", k)
			continue
		}
		arr, ok := v.([]any)
		if !ok {
			add("%s: expected an array of strings, got %s", k, typeName(v))
			continue
		}
		for i, e := range arr {
			if _, ok := e.(string); !ok {
				add("%s[%d]: expected a string, got %s", k, i, typeName(e))
			}
		}
	}
	return p
}
