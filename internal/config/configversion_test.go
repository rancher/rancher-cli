package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestReadDocumentVersionReadsTheVersionAlone asserts what the version read
// finds in each kind of document: a null document, a document that is not a
// mapping, a mapping with no version, an integer in every spelling YAML has
// for one, and every value that is not an integer that fits an int64,
// whatever the rest of the document holds.
func TestReadDocumentVersionReadsTheVersionAlone(t *testing.T) {
	t.Parallel()
	integer := func(v int64) DocumentVersion { return DocumentVersion{Present: true, Version: v} }
	notInteger := DocumentVersion{Present: true, NotInteger: true}
	for _, tc := range []struct {
		name string
		in   string
		want DocumentVersion
	}{
		{"no bytes", "", DocumentVersion{Null: true}},
		{"blanks only", "  \n \n", DocumentVersion{Null: true}},
		{"a comment only", "# nothing yet\n", DocumentVersion{Null: true}},
		{"a document marker only", "---\n", DocumentVersion{Null: true}},
		{"null", "null\n", DocumentVersion{Null: true}},
		{"a tilde", "~\n", DocumentVersion{Null: true}},
		{"a list document", "- a\n- b\n", DocumentVersion{NotMapping: true}},
		{"a scalar document", "just text\n", DocumentVersion{NotMapping: true}},
		{"a mapping with no version", "readOnly: true\n", DocumentVersion{}},
		{"version 2", "version: 2\n", integer(2)},
		{"version 2 with CRLF line ends", "version: 2\r\nreadOnly: true\r\n", integer(2)},
		{"version 2 in hexadecimal", "version: 0x2\n", integer(2)},
		{"version 2 with a leading zero", "version: 02\n", integer(2)},
		{"version 010 is octal 8", "version: 010\n", integer(8)},
		{"version 1", "version: 1\n", integer(1)},
		{"version 3 with a body this build cannot decode", "version: 3\nprofiles: [not, a, mapping]\n", integer(3)},
		{"a version with no value", "version:\n", notInteger},
		{"a quoted version", "version: \"2\"\n", notInteger},
		{"a float version", "version: 2.0\n", notInteger},
		{"08, a float in YAML", "version: 08\n", notInteger},
		{"a boolean version", "version: true\n", notInteger},
		{"a list version", "version: [2]\n", notInteger},
		{"a mapping version", "version: {major: 2}\n", notInteger},
		{"a version too large for an int64", "version: 9223372036854775808\n", notInteger},
		{"a repeated version key", "version: 2\nversion: 2\n", notInteger},
		{"a version an alias supplies", "base: &v 2\nversion: *v\n", notInteger},
		{"a version a merge key supplies", "base: &b {version: 2}\n<<: *b\n", notInteger},
		{"a version a merge key supplies beside one of its own", "base: &b {version: 3}\n<<: *b\nversion: 2\n", notInteger},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ReadDocumentVersion([]byte(tc.in))
			require.NoError(t, err)
			got.Keys, got.entries = nil, nil
			assert.Equal(t, tc.want, got)
		})
	}

	for _, in := range []string{"not: valid: yaml: [", "\t\n"} {
		_, err := ReadDocumentVersion([]byte(in))
		require.Error(t, err, "%q: a YAML syntax error is the read's error", in)
	}
}

// TestParseConfigJudgesTheVersionBeforeTheBody asserts ParseConfig's answer
// for each kind of file: the empty config for a null document, today's
// decode error for a file that is not YAML or not a mapping, a
// *VersionError for no version, another integer version (a body it cannot
// decode included) and a version that is not an integer, and the decoded
// config for version 2.
func TestParseConfigJudgesTheVersionBeforeTheBody(t *testing.T) {
	t.Parallel()
	ptr := func(v int64) *int64 { return &v }
	for _, tc := range []struct {
		name string
		in   string
		want *VersionError
	}{
		{"no version", "readOnly: true\n", &VersionError{}},
		{"an earlier version's file", "currentServer: prod\nservers:\n  prod:\n    url: https://r.ex\n", &VersionError{ListsServers: true}},
		{"version 1", "version: 1\n", &VersionError{Found: ptr(1)}},
		{"version 3 with a body this build cannot decode", "version: 3\nprofiles: [not, a, mapping]\n", &VersionError{Found: ptr(3)}},
		{"version 010", "version: 010\n", &VersionError{Found: ptr(8)}},
		{"a version with no value", "version:\n", &VersionError{NotInteger: true}},
		{"a quoted version", "version: \"2\"\n", &VersionError{NotInteger: true}},
		{"a float version", "version: 2.0\n", &VersionError{NotInteger: true}},
		{"a list version", "version: [2]\n", &VersionError{NotInteger: true}},
		{"a mapping version", "version: {major: 2}\n", &VersionError{NotInteger: true}},
		{"08", "version: 08\n", &VersionError{NotInteger: true}},
		{"a repeated version key", "version: 2\nversion: 2\n", &VersionError{NotInteger: true}},
		{"a version too large for an int64", "version: 9223372036854775808\n", &VersionError{NotInteger: true}},
		{"a quoted version in a file that lists servers", "version: \"2\"\nservers: {}\n", &VersionError{NotInteger: true, ListsServers: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseConfig([]byte(tc.in))
			ve, ok := errors.AsType[*VersionError](err)
			require.True(t, ok, "a *VersionError, got %v", err)
			assert.Equal(t, tc.want, ve)
		})
	}

	for _, in := range []string{"", "  \n", "# comment\n", "---\n", "null\n", "~\n"} {
		c, err := ParseConfig([]byte(in))
		require.NoError(t, err, "%q decodes to null: the empty config", in)
		assert.Empty(t, c.Profiles)
		assert.Empty(t, c.PluginLogins)
	}

	for _, in := range []string{"not: valid: yaml: [", "- a list\n", "just text\n"} {
		_, err := ParseConfig([]byte(in))
		require.Error(t, err, "%q", in)
		_, isVersion := errors.AsType[*VersionError](err)
		assert.False(t, isVersion, "%q is not YAML, or not a mapping: never judged by its version", in)
	}

	_, err := ParseConfig([]byte("version: 2\nprofiles: [not, a, mapping]\n"))
	require.Error(t, err, "a version 2 file whose body does not decode")
	_, isVersion := errors.AsType[*VersionError](err)
	assert.False(t, isVersion, "a version 2 body that does not decode keeps the decode error, never a version refusal")

	c, err := ParseConfig([]byte("version: 0x2\ndefaultProfile: prod\ntelemetry: on\nprofiles:\n  prod:\n    url: https://r.ex\n    user: {kind: user, id: u-1, name: alice}\n" +
		"pluginLogins:\n  exec-login-r.ex:\n    url: https://r.ex\n    provenance: execLogin\n"))
	require.NoError(t, err)
	assert.EqualValues(t, ConfigVersion, c.Version)
	assert.Equal(t, "prod", c.DefaultProfile)
	require.NotNil(t, c.Telemetry)
	assert.Equal(t, "true", *c.Telemetry, "the body decode reads each value as the type of its field: telemetry: on is the text true")
	assert.Equal(t, User{Kind: UserKindUser, ID: "u-1", Name: "alice"}, c.Profiles["prod"].User, "a login name a later build wrote is kept")
	assert.Equal(t, clierr.ProvenanceExecLogin, c.PluginLogins["exec-login-r.ex"].Provenance)

	c, err = ParseConfig([]byte("version: 0o2\nreadOnly: true\n"))
	require.NoError(t, err, "a spelling of 2 the body decoder reads otherwise changes nothing")
	assert.EqualValues(t, ConfigVersion, c.Version)
	assert.True(t, c.ReadOnly)
}

// TestVersionErrorTextNamesTheVersionAlone asserts that the text of a
// VersionError, the form a caller that wraps it with %w prints, names the
// version the file holds and gives no step: no removal, no deletion and no
// logout, which only In gives with the path of the file.
func TestVersionErrorTextNamesTheVersionAlone(t *testing.T) {
	t.Parallel()
	one, three := int64(1), int64(3)
	for _, tc := range []struct {
		ve   *VersionError
		want string
	}{
		{&VersionError{}, "config.yaml has no version"},
		{&VersionError{ListsServers: true}, "config.yaml has no version"},
		{&VersionError{Found: &one}, "config.yaml is version 1"},
		{&VersionError{Found: &three}, "config.yaml is version 3"},
		{&VersionError{NotInteger: true}, "config.yaml: version is not an integer"},
	} {
		assert.Equal(t, tc.want, tc.ve.Error())
		for _, word := range []string{"remove", "delete", "logout", "directory"} {
			assert.NotContains(t, tc.ve.Error(), word)
		}
	}
}

// configVersionFields decodes the details of a CONFIG_VERSION error as an
// agent reads them: through JSON.
func configVersionFields(t *testing.T, ce *clierr.Error) map[string]any {
	t.Helper()
	raw, err := json.Marshal(ce)
	require.NoError(t, err)
	var env struct {
		Details map[string]any `json:"details"`
	}
	require.NoError(t, json.Unmarshal(raw, &env))
	return env.Details
}

// TestLoadRefusesAFileOfAnotherVersion asserts Load's refusals: an earlier
// version's file and a newer version's file are CONFIG_VERSION, exit 15,
// with the file, the version found (null and present for none) and the
// version this build writes in the details, and the remedy of their
// direction: the steps that start the directory again for an earlier
// version's file, the newer build and never a removal or a logout for a
// newer one. A version that is not an integer is VALIDATION in the form of
// a parse error, naming the file, and never says to remove anything or to
// log out.
func TestLoadRefusesAFileOfAnotherVersion(t *testing.T) {
	t.Parallel()
	load := func(t *testing.T, body string) (string, *clierr.Error) {
		t.Helper()
		path := FilePath(t.TempDir())
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		_, err := Load(path)
		require.Error(t, err)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "Load builds the typed error itself, got %T", err)
		return path, ce
	}

	t.Run("an earlier version's file", func(t *testing.T) {
		t.Parallel()
		path, ce := load(t, "currentServer: prod\nservers:\n  prod:\n    url: https://r.ex\n")
		assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
		assert.Equal(t, 15, ce.ExitCode())
		d := configVersionFields(t, ce)
		assert.Equal(t, filepath.Join(filepath.Dir(path), "config.yaml"), d["file"])
		assert.Contains(t, d, "foundVersion", "present when the file has none")
		assert.Nil(t, d["foundVersion"])
		assert.InDelta(t, ConfigVersion, d["expectedVersion"], 0)
		msg := clierr.ExpandRemedies(ce.Message, "")
		assert.Contains(t, msg, path+" has no version: an earlier release of the CLI wrote it")
		assert.Contains(t, msg, "rancher auth logout --all", "the earlier version logs out first")
		assert.Contains(t, msg, "then remove the directory")
		assert.Contains(t, msg, "set the settings the old file had again: readOnly, telemetry, completion, the credential store and token reuse")
	})

	t.Run("version 1", func(t *testing.T) {
		t.Parallel()
		_, ce := load(t, "version: 1\n")
		assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
		assert.InDelta(t, 1, configVersionFields(t, ce)["foundVersion"], 0)
		assert.Contains(t, clierr.ExpandRemedies(ce.Message, ""), "an earlier release of the CLI wrote it")
	})

	t.Run("a newer version's file whose body this build cannot decode", func(t *testing.T) {
		t.Parallel()
		path, ce := load(t, "version: 3\nprofiles: [not, a, mapping]\n")
		assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
		assert.Equal(t, 15, ce.ExitCode())
		d := configVersionFields(t, ce)
		assert.Equal(t, path, d["file"])
		assert.InDelta(t, 3, d["foundVersion"], 0)
		assert.InDelta(t, ConfigVersion, d["expectedVersion"], 0)
		msg := clierr.ExpandRemedies(ce.Message, "")
		assert.Contains(t, msg, "is version 3: a newer release of the CLI wrote it")
		assert.Contains(t, msg, "run the newer release that wrote it")
		for _, word := range []string{"remove", "delete", "logout"} {
			assert.NotContains(t, msg, word, "a newer version's file is never removed or logged out of")
			assert.NotContains(t, ce.Hint, word)
		}
	})

	for _, body := range []string{"version:\n", "version: \"2\"\n", "version: 2.0\n", "version: [2]\n", "version: {major: 2}\n"} {
		t.Run("a version that is not an integer: "+strings.TrimSpace(body), func(t *testing.T) {
			t.Parallel()
			path, ce := load(t, body)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.True(t, strings.HasPrefix(ce.Message, "parsing "+path+": "), ce.Message)
			assert.Contains(t, ce.Message, "set version: 2")
			assert.Nil(t, ce.Details)
			for _, word := range []string{"remove", "delete", "logout"} {
				assert.NotContains(t, ce.Message, word)
				assert.NotContains(t, ce.Hint, word)
			}
			assert.NotContains(t, ce.Message, "servers:", "only a file that lists servers names the earlier version")
		})
	}

	t.Run("a version that is not an integer in a file that lists servers", func(t *testing.T) {
		t.Parallel()
		_, ce := load(t, "version: \"2\"\nservers: {}\n")
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.Contains(t, ce.Message, "if the file still has the key servers, an earlier release wrote it: follow the upgrade steps in the release notes")
	})

	t.Run("a version 2 file whose body does not decode keeps the parse error", func(t *testing.T) {
		t.Parallel()
		path := FilePath(t.TempDir())
		require.NoError(t, os.WriteFile(path, []byte("version: 2\nprofiles: [not, a, mapping]\n"), 0o600))
		_, err := Load(path)
		require.ErrorContains(t, err, "parsing "+path+": ")
		_, isClierr := errors.AsType[*clierr.Error](err)
		assert.False(t, isClierr, "never CONFIG_VERSION or VALIDATION")
	})

	t.Run("a file that is not YAML keeps the parse error", func(t *testing.T) {
		t.Parallel()
		path := FilePath(t.TempDir())
		require.NoError(t, os.WriteFile(path, []byte("not: valid: yaml: ["), 0o600))
		_, err := Load(path)
		require.ErrorContains(t, err, "parsing "+path+": ")
		_, isClierr := errors.AsType[*clierr.Error](err)
		assert.False(t, isClierr, "never CONFIG_VERSION")
	})
}

// TestANullDocumentIsABareDirectoryAndTheFirstWriteWritesVersion2 asserts a
// config.yaml that decodes to null loads as the empty config, as a missing
// file does, and that the first write of it, and of a config built in
// memory, writes version 2.
func TestANullDocumentIsABareDirectoryAndTheFirstWriteWritesVersion2(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"", "   \n", "# nothing\n", "null\n"} {
		dir := t.TempDir()
		path := FilePath(dir)
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		c, err := Load(path)
		require.NoError(t, err, "%q", body)
		assert.Empty(t, c.Profiles)
		c.SetEntry("prod", Server{URL: "https://r.ex"})
		require.NoError(t, c.Write())
		dv, err := ReadDocumentVersion(mustRead(t, path))
		require.NoError(t, err)
		assert.Equal(t, DocumentVersion{Present: true, Version: ConfigVersion}, DocumentVersion{Present: dv.Present, Version: dv.Version})
	}

	path := FilePath(t.TempDir())
	c := &Config{}
	c.SetPath(path)
	require.NoError(t, c.Write())
	back, err := Load(path)
	require.NoError(t, err, "a config built in memory is written at this version")
	assert.EqualValues(t, ConfigVersion, back.Version)
}

// mustRead reads path.
func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}
