package configcmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
)

// hiddenName is a value with a zero width space, a control sequence and a
// right-to-left override: the character filter removes all three. A value that
// must stay on one line has no newline.
const hiddenName = "n\u200bx\x1b[2Jy\u202ez"

// hiddenLines is hiddenName followed by a line break and a second line, for a
// value that is stored with no check and can have a line break.
const hiddenLines = hiddenName + "\nforged line"

// exactValueRows are the values config status prints from a config with a
// hidden character in every text a person or a server can put there, each with
// the path of its field in the json and yaml.
func exactValueRows() []struct{ path, want string } {
	rows := []struct{ path, want string }{
		{"defaultProfile", hiddenName},
		{"profiles.0.name", hiddenName},
		{"profiles.1.name", "out"},
		{"profiles.1.loggedOutAt", hiddenLines},
		{"pluginLogins.0.name", execLoginName},
	}
	for _, prefix := range []string{"profiles.0", "pluginLogins.0"} {
		for _, path := range []string{
			"tokenUserId", "tokenAuthConfig", "credentialExpiresAt",
			"currentToken.ref.name", "currentToken.userId", "currentToken.expiresAt",
			"supersededTokens.0.ref.name", "supersededTokens.0.userId", "supersededTokens.0.expiresAt",
			"supersededTokens.0.supersededAt", "supersededTokens.0.lastAttempt.error",
		} {
			rows = append(rows, struct{ path, want string }{prefix + "." + path, hiddenLines})
		}
		rows = append(rows,
			struct{ path, want string }{prefix + ".url", hiddenEntryURL},
			struct{ path, want string }{prefix + ".supersededTokens.0.server", hiddenServerURL})
	}
	return rows
}

// hiddenEntryURL is the URL of an entry: a zero width space in the host, which
// the form of the URL that output shows keeps.
const hiddenEntryURL = "https://rancher-entry\u200b.invalid"

// hiddenServerURL is the server a superseded record names: a zero width space
// in the host, which the form of the URL that output shows keeps.
const hiddenServerURL = "https://rancher\u200b.invalid"

// execLoginName is the name of the kubectl login of the hidden config.
const execLoginName = config.ExecLoginPrefix + hiddenName

// hiddenServer is an entry with hidden characters in its URL, owner, auth
// config, expiry and token names, and in a superseded record that failed to revoke.
func hiddenServer(provenance clierr.Provenance) config.Server {
	ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: hiddenLines}
	return config.Server{
		URL: hiddenEntryURL, Provenance: provenance, User: config.UserByID(hiddenLines),
		AuthConfig: hiddenLines, CredentialExpiresAt: hiddenLines, TokenRef: ref,
		SupersededTokens: []config.SupersededToken{{
			Ref: *ref, UserID: hiddenLines, ExpiresAt: hiddenLines, SupersededAt: hiddenLines, Server: hiddenServerURL,
			LastAttempt: &clierr.RevokeOutcome{Result: clierr.ResultFailed, Error: hiddenLines},
		}},
	}
}

// writeHiddenConfig writes a config directory with the default profile, a
// profile that is logged out and a kubectl login, each with hidden characters
// in the texts config status prints.
func writeHiddenConfig(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "d\u200be")
	require.NoError(t, os.Mkdir(dir, 0o700))
	cfg := &config.Config{
		DefaultProfile: hiddenName,
		Profiles: map[string]config.Server{
			hiddenName: hiddenServer(clierr.ProvenanceDerived),
			"out":      {URL: "https://other.invalid", LoggedOutAt: hiddenLines},
		},
		PluginLogins: map[string]config.Server{execLoginName: hiddenServer(clierr.ProvenanceExecLogin)},
	}
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
	return dir
}

// runConfigStatus runs config status through the runtime in format and
// returns what it wrote to stdout and to stderr.
func runConfigStatus(t *testing.T, dir, format string) (string, string) {
	t.Helper()
	var out, errBuf bytes.Buffer
	_, ce := runtime.Run(t.Context(), NewConfigInfo(dir), cmdtest.Input{}, runtime.IO{Out: &out, Err: &errBuf, Format: format}, safety.Binding{})
	require.Nil(t, ce)
	return out.String(), errBuf.String()
}

// fieldAt is the value at path in the decoded data: names are keys of an
// object and numbers are indexes of a list.
func fieldAt(t *testing.T, data any, path string) any {
	t.Helper()
	for part := range strings.SplitSeq(path, ".") {
		switch node := data.(type) {
		case map[string]any:
			next, ok := node[part]
			require.True(t, ok, "%s has no key %s", path, part)
			data = next
		case []any:
			i, err := strconv.Atoi(part)
			require.NoError(t, err, "%s: %s is not an index", path, part)
			require.Less(t, i, len(node), "%s: index %d is out of range", path, i)
			data = node[i]
		default:
			require.Failf(t, "path ends early", "%s: %s is a %T", path, part, data)
		}
	}
	return data
}

// assertNoRemovalMark asserts that no string of the decoded data has
// clierr.RemovalMark, which only a filtered text has.
func assertNoRemovalMark(t *testing.T, data any) {
	t.Helper()
	switch node := data.(type) {
	case string:
		assert.False(t, clierr.HasRemovalMark(node), "a value has the mark of a filter: %q", node)
	case map[string]any:
		for k, v := range node {
			assertNoRemovalMark(t, k)
			assertNoRemovalMark(t, v)
		}
	case []any:
		for _, v := range node {
			assertNoRemovalMark(t, v)
		}
	}
}

// TestConfigStatusJSONAndYAMLCarryTheExactValues asserts that -o json and
// -o yaml of config status carry each value exactly as stored, with its hidden
// characters, and write nothing on stderr. It asserts that the text prints
// each value without those characters and writes the line that says -o json
// shows the exact values on stderr. It asserts that no sentence of REFERENCE.md
// that names config status says its -o json or -o yaml removes or filters
// characters.
func TestConfigStatusJSONAndYAMLCarryTheExactValues(t *testing.T) {
	t.Setenv(config.EnvCredentialStore, "file")
	dir := writeHiddenConfig(t)

	for format, decode := range map[string]func([]byte, any) error{
		"json": json.Unmarshal,
		"yaml": func(b []byte, v any) error { return yaml.Unmarshal(b, v) },
	} {
		t.Run(format, func(t *testing.T) {
			out, errText := runConfigStatus(t, dir, format)
			assert.Empty(t, errText, "no line on stderr under %s", format)
			var env struct {
				Data map[string]any `json:"data"`
			}
			require.NoError(t, decode([]byte(out), &env))
			for _, row := range exactValueRows() {
				assert.Equal(t, row.want, fieldAt(t, env.Data, row.path), row.path)
			}
			assert.Equal(t, filepath.Join(dir, "config.yaml"), fieldAt(t, env.Data, "path"), "path")
			assertNoRemovalMark(t, env.Data)
		})
	}

	t.Run("text", func(t *testing.T) {
		out, errText := runConfigStatus(t, dir, "")
		assert.Equal(t, output.PrintableLines(out), out, "the text has no character the filter removes")
		assert.Contains(t, out, "defaultProfile: "+output.PrintableLines(hiddenName)+"\n")
		assert.Contains(t, out, "path: "+output.PrintableLines(filepath.Join(dir, "config.yaml"))+"\n")
		assert.Equal(t, "# warning: this output had characters a terminal cannot show; -o json shows the exact values\n", errText)
	})

	t.Run("reference", func(t *testing.T) {
		reference, err := os.ReadFile(filepath.Join("..", "..", "..", "REFERENCE.md"))
		require.NoError(t, err)
		text := strings.Join(strings.Fields(string(reference)), " ")
		assert.Contains(t, text, "`# warning: this output had characters a terminal cannot show; -o json shows the exact values` for a command that works only on this machine")
		assert.Empty(t, configStatusFilterClaims(string(reference)), "REFERENCE.md must not say that config status -o json removes characters")
	})
}

// TestProjectFieldsRefusesAFilteredValue asserts that a field that has a
// clierr.Filtered panics in the projection: a value a character filter changed
// cannot reach -o json or -o yaml, which carry the exact values.
func TestProjectFieldsRefusesAFilteredValue(t *testing.T) {
	t.Parallel()
	fields := []field{{clierr.Plain("section"), []field{{clierr.Plain("name"), output.FilterValue("a\u200bb")}}}}
	require.PanicsWithValue(t, "configcmd: the field name has a filtered value, which -o json and -o yaml must not carry", func() { projectFields(fields) })
}

var (
	// structuredFormatWord matches json or yaml as a word, not the yaml of a
	// file name.
	structuredFormatWord = regexp.MustCompile(`(^|[^.\w-])(json|yaml)\b`)
	// removalWord matches the listed words that say a character is taken out. A
	// word joined to another by a hyphen does not match: remove-namespace, the
	// name of a command, is not a hit.
	removalWord = regexp.MustCompile(`(^|[^\w-])(remove|removes|removed|drops|dropped|omits|omitted|sanitized|without|filtered|filters|left out|leaves out|stripped|strips|replaced)($|[^\w-])`)
)

// configStatusFilterClaims are the sentences of a REFERENCE.md text that name
// config status, mention json or yaml and have a word of removalWord. A blank
// line, a table row or a list item ends a sentence, and so does a period
// followed by a space. It reads one sentence at a time: a sentence that does
// not name config status is not a claim about it, and a true sentence that
// has a listed word is one.
func configStatusFilterClaims(reference string) []string {
	var claims []string
	var block []string
	flush := func() {
		text := strings.Join(strings.Fields(strings.Join(block, " ")), " ")
		block = block[:0]
		for sentence := range strings.SplitSeq(text, ". ") {
			lower := strings.ToLower(sentence)
			if strings.Contains(lower, "config status") && structuredFormatWord.MatchString(lower) && removalWord.MatchString(lower) {
				claims = append(claims, sentence)
			}
		}
	}
	for line := range strings.Lines(reference) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "|") || strings.HasPrefix(trimmed, "- ") {
			flush()
		}
		block = append(block, trimmed)
		if strings.HasPrefix(trimmed, "|") {
			flush()
		}
	}
	flush()
	return claims
}

// TestConfigStatusFilterClaimsFindsAReworkedException asserts that the check
// of REFERENCE.md finds an exception for config status in each wording it
// lists and passes the sentences that say the opposite. It also shows the two
// limits of the check: a claim in the sentence after the one that names config
// status passes, and a true sentence with a listed word fails.
func TestConfigStatusFilterClaimsFindsAReworkedException(t *testing.T) {
	t.Parallel()
	for _, claim := range []string{
		"For `config status`, `-o json` carries the same values with those characters removed.",
		"The json of config status has the characters removed.\n",
		"A line.\n\nconfig status -o yaml\nleaves out the characters a terminal cannot show.",
		"| `config status` | the `-o json` values are filtered |",
		"- `config status -o json` strips them",
		"For `config status`, `-o json` will remove those characters.",
		"`config status -o json` drops the characters a terminal cannot show.",
		"`config status -o json` omits them.",
		"`config status -o yaml` is sanitized the same way.",
		"`config status -o json` shows the values without those characters.",
	} {
		assert.NotEmpty(t, configStatusFilterClaims(claim), claim)
	}
	for _, fine := range []string{
		"For `config status`, `-o json` carries the exact values.",
		"`config status` prints a line on stderr when its text had a character removed.",
		"`-o json` and `-o yaml` print no such line.",
		"The characters are removed from every text format. Separately, config status -o json is exact.",
		"`config status -o json` and `project remove-namespace` print the same ids.",
		"`config status` reads config.yaml without writing it.",
	} {
		assert.Empty(t, configStatusFilterClaims(fine), fine)
	}
	for _, passes := range []string{
		"`config status` is different. Its `-o json` has the characters removed.",
		"In `config status`, a value is cut. `-o json` has the cut values.",
	} {
		assert.Empty(t, configStatusFilterClaims(passes), "the check reads one sentence at a time: %s", passes)
	}
	for _, fails := range []string{
		"`config status -o json` shows the exact values and nothing is filtered.",
	} {
		assert.NotEmpty(t, configStatusFilterClaims(fails), "a true sentence with a listed word fails: %s", fails)
	}
}
