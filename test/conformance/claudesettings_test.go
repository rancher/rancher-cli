package conformance

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// perCallTools are the tool names whose every call a shared hook must not
// run on: they are the tools an agent uses most, so a hook on all of their
// calls adds work to every call of every agent in every session.
var perCallTools = []string{"Bash", "Read", "Grep", "Glob"}

// perCallEvents are the hook events that run around a tool call and take a
// tool-name matcher. PermissionRequest and PermissionDenied also take one
// but do not run on every call, so they are out of scope.
var perCallEvents = []string{"PreToolUse", "PostToolUse", "PostToolUseFailure"}

// simpleMatcher is the character set of a matcher Claude Code reads as a
// list of exact tool names; any other character makes it a regular
// expression.
var simpleMatcher = regexp.MustCompile(`^[A-Za-z0-9_\- ,|]*$`)

// settingsHookGroup is one entry of an event: a matcher and its handlers.
type settingsHookGroup struct {
	Matcher  string `json:"matcher"`
	Handlers []struct {
		If      string `json:"if"`
		Command string `json:"command"`
	} `json:"hooks"`
}

// matcherSelects reports whether a hook matcher selects the tool, by Claude
// Code's rule: an empty or "*" matcher selects every tool; a matcher made
// only of letters, digits, "_", "-", spaces, "," and "|" is a list of exact
// names separated by "|" or ","; any other matcher is a regular expression
// tested unanchored. A pattern that does not compile is an error.
func matcherSelects(matcher, tool string) (bool, error) {
	if matcher == "" || matcher == "*" {
		return true, nil
	}
	if simpleMatcher.MatchString(matcher) {
		names := strings.FieldsFunc(matcher, func(r rune) bool { return r == '|' || r == ',' })
		for _, name := range names {
			if strings.TrimSpace(name) == tool {
				return true, nil
			}
		}
		return false, nil
	}
	return regexp.MatchString(matcher, tool)
}

// narrowsCalls reports whether an "if" field limits a handler to some calls of
// a tool. An empty "if", a bare tool name ("Bash") and a tool name with a
// wildcard argument ("Bash(*)") name every call and do not narrow.
func narrowsCalls(ifRule string) bool {
	rule := strings.TrimSpace(ifRule)
	if rule == "" {
		return false
	}
	for _, tool := range perCallTools {
		if rule == tool || rule == tool+"(*)" {
			return false
		}
	}
	return true
}

// perCallToolHooks decodes a settings document and returns one description
// for each PreToolUse, PostToolUse and PostToolUseFailure entry whose
// matcher selects Bash, Read, Grep or Glob and that has a handler with no
// "if" field that narrows it. A handler with an "if" runs only for the calls
// the rule names, so it is not a hook on every call; an "if" that is a bare
// tool name or the tool name with "(*)" names every call of that tool and does
// not narrow. Any other non-empty "if" is trusted without parsing the
// permission rule. A document that does not decode, and a matcher that does
// not compile, are errors.
func perCallToolHooks(settings []byte) ([]string, error) {
	var doc struct {
		Hooks map[string][]settingsHookGroup `json:"hooks"`
	}
	if err := json.Unmarshal(settings, &doc); err != nil {
		return nil, fmt.Errorf("decode settings: %w", err)
	}
	var found []string
	for _, event := range perCallEvents {
		for _, group := range doc.Hooks[event] {
			var selected string
			for _, tool := range perCallTools {
				ok, err := matcherSelects(group.Matcher, tool)
				if err != nil {
					return nil, fmt.Errorf("%s matcher %q: %w", event, group.Matcher, err)
				}
				if ok {
					selected = tool
					break
				}
			}
			if selected == "" {
				continue
			}
			for _, handler := range group.Handlers {
				if !narrowsCalls(handler.If) {
					found = append(found, fmt.Sprintf("%s matcher %q selects %s; command %q", event, group.Matcher, selected, handler.Command))
					break
				}
			}
		}
	}
	return found, nil
}

// TestTrackedSettingsHaveNoPerCallToolHook asserts that the tracked
// .claude/settings.json carries no hook that runs before or after every Bash,
// Read, Grep or Glob call. The tracked settings reach every agent in every
// session, subagents included, so such a hook runs for all of them on each call.
// The scan covers the tracked file only: .claude/settings.local.json is per
// machine and untracked, and a test that reads it would pass or fail by
// machine.
func TestTrackedSettingsHaveNoPerCallToolHook(t *testing.T) {
	data, err := os.ReadFile(".claude/settings.json")
	require.NoError(t, err)
	found, err := perCallToolHooks(data)
	require.NoError(t, err)
	for _, hook := range found {
		t.Errorf("%s: a shared hook on every call of a common tool runs for every agent; use SessionStart for a note shown once", hook)
	}
}

// TestPerCallToolHookMatcher asserts the scan reports the hooks that run on
// every call of Bash, Read, Grep or Glob and passes the others, with
// Claude Code's matcher rules: a list of exact names, otherwise an unanchored
// regular expression.
func TestPerCallToolHookMatcher(t *testing.T) {
	entryIfs := func(event string, matcher *string, ifRules ...string) string {
		var handlers []map[string]any
		for _, ifRule := range ifRules {
			handler := map[string]any{"type": "command", "command": "true"}
			if ifRule != "" {
				handler["if"] = ifRule
			}
			handlers = append(handlers, handler)
		}
		group := map[string]any{"hooks": handlers}
		if matcher != nil {
			group["matcher"] = *matcher
		}
		out, err := json.Marshal(map[string]any{"hooks": map[string]any{event: []any{group}}})
		require.NoError(t, err)
		return string(out)
	}
	entry := func(event string, matcher *string, ifRule string) string {
		return entryIfs(event, matcher, ifRule)
	}

	reported := []struct {
		name string
		doc  string
		want int
	}{
		{"old two entries", `{"hooks":{"PreToolUse":[` +
			`{"matcher":"Bash|Grep","hooks":[{"type":"command","command":"a"}]},` +
			`{"matcher":"Read|Glob","hooks":[{"type":"command","command":"b"}]}]}}`, 2},
		{"empty matcher", entry("PreToolUse", new(""), ""), 1},
		{"absent matcher", entry("PreToolUse", nil, ""), 1},
		{"star", entry("PreToolUse", new("*"), ""), 1},
		{"Bash", entry("PreToolUse", new("Bash"), ""), 1},
		{"comma list", entry("PreToolUse", new("Bash,Read"), ""), 1},
		{"comma and spaces", entry("PreToolUse", new("Edit, Glob"), ""), 1},
		{"dot star", entry("PreToolUse", new(".*"), ""), 1},
		{"anchored group", entry("PreToolUse", new("^(Read|Edit)$"), ""), 1},
		{"unanchored Read", entry("PreToolUse", new("Rea."), ""), 1},
		{"unanchored Glob", entry("PreToolUse", new("Gl.b"), ""), 1},
		{"unanchored prefix of Read", entry("PreToolUse", new("Re."), ""), 1},
		{"unanchored inside Glob", entry("PreToolUse", new("l.b"), ""), 1},
		{"PostToolUse Bash", entry("PostToolUse", new("Bash"), ""), 1},
		{"PostToolUseFailure Read", entry("PostToolUseFailure", new("Read"), ""), 1},
		{"narrowed first handler and bare second", entryIfs("PreToolUse", new("Bash"), "Bash(git push *)", ""), 1},
		{"bare tool name as if", entry("PreToolUse", new("Bash"), "Bash"), 1},
		{"wildcard argument as if", entry("PreToolUse", new("Bash"), "Bash(*)"), 1},
		{"Read as if on Read", entry("PreToolUse", new("Read"), "Read"), 1},
		{"Glob wildcard as if on Glob", entry("PreToolUse", new("Glob"), "Glob(*)"), 1},
	}
	for _, row := range reported {
		t.Run("reports "+row.name, func(t *testing.T) {
			found, err := perCallToolHooks([]byte(row.doc))
			require.NoError(t, err)
			require.Len(t, found, row.want, "%v", found)
		})
	}

	passed := []struct {
		name string
		doc  string
	}{
		{"Edit or Write", entry("PreToolUse", new("Edit|Write"), "")},
		{"MCP tool", entry("PreToolUse", new("mcp__c5dc__post_decision"), "")},
		{"Monitor", entry("PreToolUse", new("Monitor"), "")},
		{"NotRead", entry("PreToolUse", new("NotRead"), "")},
		{"Reads", entry("PreToolUse", new("Reads"), "")},
		{"Edit prefix", entry("PreToolUse", new("Edit.*"), "")},
		{"SessionStart no matcher", entry("SessionStart", nil, "")},
		{"SessionStart star", entry("SessionStart", new("*"), "")},
		{"SessionStart Bash", entry("SessionStart", new("Bash"), "")},
		{"narrowed by if", entry("PreToolUse", new("Bash"), "Bash(git push *)")},
		{"both handlers narrowed", entryIfs("PreToolUse", new("Bash"), "Bash(git push *)", "Bash(rm *)")},
		{"PermissionRequest Bash", entry("PermissionRequest", new("Bash"), "")},
		{"no hooks key", `{"permissions":{}}`},
		{"CRLF line endings", "{\r\n  \"hooks\": {\r\n    \"SessionStart\": [\r\n      {\r\n        \"hooks\": []\r\n      }\r\n    ]\r\n  }\r\n}\r\n"},
	}
	for _, row := range passed {
		t.Run("passes "+row.name, func(t *testing.T) {
			found, err := perCallToolHooks([]byte(row.doc))
			require.NoError(t, err)
			require.Empty(t, found)
		})
	}

	failed := []struct {
		name string
		doc  string
		text string
	}{
		{"lookahead pattern", entry("PreToolUse", new("Bash(?=x)"), ""), "matcher"},
		{"malformed JSON", `{"hooks":`, "decode settings"},
	}
	for _, row := range failed {
		t.Run("errors "+row.name, func(t *testing.T) {
			found, err := perCallToolHooks([]byte(row.doc))
			require.ErrorContains(t, err, row.text)
			require.Empty(t, found)
		})
	}
}
