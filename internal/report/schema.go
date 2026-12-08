package report

import (
	"fmt"
	"slices"
	"strings"
)

const skeletonHint = `run "horde report new" for the skeleton`

var (
	statusValues = []string{"success", "partial_success", "blocked", "failed"}
	stageValues  = []string{"done", "skipped", "n/a"}
	kindValues   = []string{"command", "behaviour"}
	resultValues = []string{"pass", "fail", "skipped"}
)

// fillHint names the allowed values where an executor reads first.
func fillHint() string {
	return fmt.Sprintf("fill: status one of %s; stages[].status one of %s; done_when[].result one of %s",
		strings.Join(statusValues, "|"), strings.Join(stageValues, "|"), strings.Join(resultValues, "|"))
}

// schemaProblems is rule 1: report.json against the version 1 schema, one problem per violation.
func schemaProblems(r map[string]any) []string {
	var p []string
	add := func(format string, a ...any) { p = append(p, fmt.Sprintf(format, a...)) }
	oneOf := func(path string, v any, allowed []string) {
		s, _ := v.(string)
		if !slices.Contains(allowed, s) {
			got := fmt.Sprintf("%q", s)
			if _, ok := v.(string); !ok {
				got = typeName(v)
			}
			add("%s: expected one of %s, got %s", path, strings.Join(allowed, ", "), got)
		}
	}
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
	} else {
		oneOf("status", r["status"], statusValues)
	}
	if s, ok := str("summary", r["summary"], r["summary"] != nil); ok && strings.TrimSpace(s) == "" {
		add("summary: must not be empty")
	}

	stages, isArr := r["stages"].([]any)
	if !isArr {
		add("stages: expected an array of {name,status,evidence}, got %s; %s", typeName(r["stages"]), skeletonHint)
	}
	for i, it := range stages {
		path := fmt.Sprintf("stages[%d]", i)
		m, ok := it.(map[string]any)
		if !ok {
			add("%s: expected an object {name,status,evidence}, got %s", path, typeName(it))
			continue
		}
		if s, ok := m["name"].(string); !ok || s == "" {
			add("%s.name: expected a non-empty string", path)
		}
		oneOf(path+".status", m["status"], stageValues)
		if e, has := m["evidence"]; has {
			str(path+".evidence", e, true)
		}
		if st := m["status"]; st == "skipped" || st == "n/a" {
			if s, _ := m["reason"].(string); strings.TrimSpace(s) == "" {
				add("%s.reason: required (a non-empty string) when status is %v", path, st)
			}
		}
	}

	dw, isArr := r["done_when"].([]any)
	if !isArr {
		add("done_when: expected an array of {check,kind,result,evidence}, got %s; %s", typeName(r["done_when"]), skeletonHint)
	}
	for i, it := range dw {
		path := fmt.Sprintf("done_when[%d]", i)
		m, ok := it.(map[string]any)
		if !ok {
			add("%s: expected an object {check,kind,result,evidence}, got %s", path, typeName(it))
			continue
		}
		if s, ok := m["check"].(string); !ok || s == "" {
			add("%s.check: expected a non-empty string", path)
		}
		oneOf(path+".kind", m["kind"], kindValues)
		oneOf(path+".result", m["result"], resultValues)
		ev, has := m["evidence"]
		if has {
			str(path+".evidence", ev, true)
		}
		if s, _ := ev.(string); m["kind"] == "behaviour" && strings.TrimSpace(s) == "" {
			add("%s.evidence: required (non-empty) for a behaviour check; say what you observed", path)
		}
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
