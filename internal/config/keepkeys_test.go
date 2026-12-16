package config

import (
	"bytes"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	yamlv3 "gopkg.in/yaml.v3"

	"github.com/rancher/rancher-cli/internal/yamlwrite"
)

// keepLines is the lines joined with a newline after each: every fixture of
// these tests ends its lines with a newline only, so that no case reads a
// platform's line ends.
func keepLines(lines ...string) string { return strings.Join(lines, "\n") + "\n" }

// keepDirectory is a config directory whose config.yaml is body.
func keepDirectory(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(FilePath(dir), []byte(body), 0o600))
	return dir
}

// keepRewrite loads the config of dir, runs change on it, writes it and
// returns the file as a map of its decoded top-level keys.
func keepRewrite(t *testing.T, dir string, change func(c *Config)) map[string]any {
	t.Helper()
	c, err := Load(FilePath(dir))
	require.NoError(t, err)
	if change != nil {
		change(c)
	}
	require.NoError(t, c.Write())
	return keepDecoded(t, dir)
}

// keepDecoded is config.yaml of dir decoded into a map.
func keepDecoded(t *testing.T, dir string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(FilePath(dir))
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, yamlv3.Unmarshal(b, &got))
	return got
}

// TestWriteKeepsTheTopLevelKeysThisBuildDoesNotKnow asserts that a config
// loaded from a file with keys this build has no field for writes each of
// them back with its value, whatever the value is made of, and writes a key
// it knows from its field.
func TestWriteKeepsTheTopLevelKeysThisBuildDoesNotKnow(t *testing.T) {
	t.Parallel()
	dir := keepDirectory(t, keepLines(
		"version: 2",
		"tokenReuse: true",
		"laterSetting: {a: [1, \"x\"]}",
		"quoted: \"true\"",
		"empty: null",
		"big: 9007199254740993",
		"intKey: {1: x}",
		"anchored: &m {k: v}",
		"aliased: *m",
	))
	got := keepRewrite(t, dir, func(c *Config) { c.TokenReuse = false })
	assert.Equal(t, map[string]any{"a": []any{1, "x"}}, got["laterSetting"])
	assert.Equal(t, "true", got["quoted"], "a quoted string stays a string")
	value, present := got["empty"]
	assert.True(t, present, "a key with a null value is kept")
	assert.Nil(t, value)
	assert.Equal(t, 9007199254740993, got["big"], "an integer beyond 2^53 is exact")
	assert.Equal(t, map[string]any{"1": "x"}, got["intKey"], "an integer mapping key is written as text")
	assert.Equal(t, map[string]any{"k": "v"}, got["anchored"])
	assert.Equal(t, map[string]any{"k": "v"}, got["aliased"], "an alias is written as its value")
	assert.NotContains(t, got, "tokenReuse", "a setting that is off is left out")
	assert.EqualValues(t, ConfigVersion, got["version"])
}

// TestWriteKeepsEachValueInItsPlainForm asserts the form each kind of value
// has after a write: a timestamp is a quoted RFC 3339 string, a float with no
// fraction and a number in hexadecimal are plain integers, and a string with
// DEL and U+0085 is written escaped and reads back unchanged.
func TestWriteKeepsEachValueInItsPlainForm(t *testing.T) {
	t.Parallel()
	dir := keepDirectory(t, keepLines(
		"version: 2",
		"when: 2001-12-14",
		"one: 1.0",
		"hex: 0x1F",
		`refused: "a\x7fb\u0085c"`,
	))
	got := keepRewrite(t, dir, nil)
	assert.Equal(t, "2001-12-14T00:00:00Z", got["when"])
	assert.Equal(t, 1, got["one"])
	assert.Equal(t, 31, got["hex"])
	assert.Equal(t, "a\x7fb\u0085c", got["refused"])
	raw, err := os.ReadFile(FilePath(dir))
	require.NoError(t, err)
	assert.False(t, bytes.Contains(raw, []byte("\x7f")), "DEL is written as an escape")
	assert.False(t, bytes.Contains(raw, []byte("\u0085")), "U+0085 is written as an escape")
}

// TestWriteDropsAKeyWhoseValueCannotBeKept asserts that a value a write
// cannot keep drops its key alone: a mapping key that is a boolean or a float,
// a mapping key given twice, two mapping keys with the same text once written,
// an integer beyond 64 bits and a !!binary value. The load and the write
// succeed and every other unknown key is kept.
func TestWriteDropsAKeyWhoseValueCannotBeKept(t *testing.T) {
	t.Parallel()
	dropped := map[string]string{
		"badKey":      "{true: x}",
		"fracKey":     "{1.5: x}",
		"floatKey":    "{1.0: x}",
		"exponentKey": "{1e3: x}",
		"twiceKey":    "{a: 1, a: 2}",
		"mixedKey":    "{\"1\": a, 1: b}",
		"hugeInt":     "123456789012345678901234567890",
		"hugeNeg":     "-9223372036854775809",
		"hugeUint":    "18446744073709551616",
		"nestedHuge":  "[1, {a: 123456789012345678901234567890}]",
		"binary":      "!!binary /w==",
		"binaryText":  "!!binary aGVsbG8=",
		"nestedBin":   "{a: !!binary aGVsbG8=}",
	}
	lines := []string{"version: 2", "other: kept", "maxInt: 18446744073709551615", "minInt: -9223372036854775808", "floatText: 1.5e30"}
	for name, value := range dropped {
		lines = append(lines, name+": "+value)
	}
	dir := keepDirectory(t, keepLines(lines...))
	got := keepRewrite(t, dir, nil)
	assert.Equal(t, "kept", got["other"])
	assert.Equal(t, uint64(18446744073709551615), got["maxInt"], "the largest unsigned 64-bit integer is exact")
	assert.Equal(t, -9223372036854775808, got["minInt"], "the smallest signed 64-bit integer is exact")
	assert.InDelta(t, 1.5e30, got["floatText"], 1e20)
	for name := range dropped {
		assert.NotContains(t, got, name)
	}
}

// TestWriteKeepsAValueWhoseFormChanges asserts the three values a write keeps
// in another form: a timestamp mapping key is written as RFC 3339 text, an
// integer written with underscores as a plain integer, and a negative zero as
// 0.
func TestWriteKeepsAValueWhoseFormChanges(t *testing.T) {
	t.Parallel()
	dir := keepDirectory(t, keepLines(
		"version: 2",
		"dateKey: {2001-12-14: a}",
		"million: 1_000_000",
		"negZero: -0.0",
	))
	got := keepRewrite(t, dir, nil)
	assert.Equal(t, map[string]any{"2001-12-14T00:00:00Z": "a"}, got["dateKey"])
	assert.Equal(t, 1000000, got["million"])
	assert.Equal(t, 0, got["negZero"])
}

// TestWriteKeepsTheKeysOfAFileWithCRLFLineEnds asserts that a config.yaml
// with CRLF line ends, as a text editor on Windows writes it, loads, keeps its
// unknown keys with their values (a block scalar included) and is written
// back with LF line ends.
func TestWriteKeepsTheKeysOfAFileWithCRLFLineEnds(t *testing.T) {
	t.Parallel()
	dir := keepDirectory(t, strings.Join([]string{
		"version: 2",
		"tokenReuse: true",
		"laterSetting: {a: [1, \"x\"]}",
		"note: |",
		"  line one",
		"  line two",
		"after: kept",
		"",
	}, "\r\n"))
	got := keepRewrite(t, dir, func(c *Config) { c.TokenReuse = false })
	assert.Equal(t, map[string]any{"a": []any{1, "x"}}, got["laterSetting"])
	assert.Equal(t, "line one\nline two\n", got["note"])
	assert.Equal(t, "kept", got["after"])
	assert.NotContains(t, got, "tokenReuse")
	raw, err := os.ReadFile(FilePath(dir))
	require.NoError(t, err)
	assert.False(t, bytes.Contains(raw, []byte("\r")), "the file is written with LF line ends")
}

// TestWriteKeepsOnlyTheKeysItCanReadBack asserts which top-level keys a
// write drops: a merge key, both of two keys spelled alike apart from case,
// a key that is not a string, and an unknown key inside a profile.
func TestWriteKeepsOnlyTheKeysItCanReadBack(t *testing.T) {
	t.Parallel()
	dir := keepDirectory(t, keepLines(
		"version: 2",
		"<<: {mergedLater: 1}",
		"twice: 1",
		"TWICE: 2",
		"1: x",
		"true: y",
		"kept: yes please",
		"profiles:",
		"  prod:",
		"    url: https://prod.example.com",
		"    laterProfileSetting: 1",
	))
	got := keepRewrite(t, dir, nil)
	assert.Equal(t, "yes please", got["kept"])
	for _, name := range []string{"mergedLater", "<<", "twice", "TWICE", "1", "true"} {
		assert.NotContains(t, got, name)
	}
	profile, ok := got["profiles"].(map[string]any)["prod"].(map[string]any)
	require.True(t, ok, "%v", got["profiles"])
	assert.Equal(t, "https://prod.example.com", profile["url"])
	assert.NotContains(t, profile, "laterProfileSetting")
}

// TestWriteKeepsAMergeKeyInAValueAsTheKeysItMerges asserts that a merge key
// (<< without quotes) inside the value of an unknown key is written as the keys
// it merges, as an alias is written as its value, and that the key is kept.
func TestWriteKeepsAMergeKeyInAValueAsTheKeysItMerges(t *testing.T) {
	t.Parallel()
	dir := keepDirectory(t, keepLines(
		"version: 2",
		"mergeValue: {<<: {a: 1}, b: 2}",
		"base: &base {k: v}",
		"derived: {<<: *base, x: 1}",
	))
	got := keepRewrite(t, dir, nil)
	assert.Equal(t, map[string]any{"a": 1, "b": 2}, got["mergeValue"])
	assert.Equal(t, map[string]any{"k": "v", "x": 1}, got["derived"])
	assert.Equal(t, map[string]any{"k": "v"}, got["base"])
}

// TestWriteDropsAKeyNamedMergeKeyAtAnyDepth asserts that a key named "<<" in
// quotes is not kept, at the top level or inside a value, and that a top-level
// key whose value has a mapping key named "<<" in quotes anywhere is not kept
// either: the YAML writer writes such a key as a merge key, which the next load
// would merge into its mapping or refuse. Every other unknown key is kept and
// the written file loads again.
func TestWriteDropsAKeyNamedMergeKeyAtAnyDepth(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		lines   []string
		missing []string
	}{
		{"a top-level key with a scalar value", []string{"\"<<\": 7"}, []string{"<<"}},
		{"a top-level key with a mapping value", []string{"\"<<\": {a: 1}"}, []string{"<<", "a"}},
		{"a key inside a mapping value", []string{"laterSetting: {\"<<\": {a: 1}}"}, []string{"laterSetting", "a"}},
		{"a key inside a list of mappings", []string{"laterSetting: [{b: 1}, {\"<<\": 2}]"}, []string{"laterSetting"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := keepDirectory(t, keepLines(append([]string{"version: 2", "other: kept"}, tc.lines...)...))
			got := keepRewrite(t, dir, nil)
			assert.Equal(t, "kept", got["other"])
			for _, name := range tc.missing {
				assert.NotContains(t, got, name)
			}
			again, err := Load(FilePath(dir))
			require.NoError(t, err)
			assert.Len(t, again.unknownKeys, 1)
			assert.Contains(t, again.unknownKeys, "other")
		})
	}
}

// TestWriteKeepsNoKnownKeyInAnotherSpelling asserts that a key this build
// knows, read in a spelling that differs from its name in case, is written
// from its field and never kept as written: after the setting is turned off
// the file has neither spelling.
func TestWriteKeepsNoKnownKeyInAnotherSpelling(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		line   string
		change func(c *Config)
		read   func(c *Config) bool
	}{
		{"TokenReuse: true", func(c *Config) { c.TokenReuse = false }, func(c *Config) bool { return c.TokenReuse }},
		{"READONLY: true", func(c *Config) { c.ReadOnly = false }, func(c *Config) bool { return c.ReadOnly }},
	} {
		t.Run(tc.line, func(t *testing.T) {
			t.Parallel()
			dir := keepDirectory(t, keepLines("version: 2", tc.line, "laterSetting: kept"))
			c, err := Load(FilePath(dir))
			require.NoError(t, err)
			require.True(t, tc.read(c), "the spelling loads into the field")
			got := keepRewrite(t, dir, tc.change)
			for name := range got {
				assert.False(t, strings.EqualFold(name, "tokenReuse") || strings.EqualFold(name, "readOnly"), "%s is left out", name)
			}
			assert.Equal(t, "kept", got["laterSetting"])
			c, err = Load(FilePath(dir))
			require.NoError(t, err)
			assert.False(t, tc.read(c))
		})
	}
}

// TestIsKnownConfigKeyFollowsTheStruct asserts that a name is known when it
// is the JSON name of a field of Config in any spelling that differs only in
// case, and for no other text: the cases come from the struct.
func TestIsKnownConfigKeyFollowsTheStruct(t *testing.T) {
	t.Parallel()
	known := 0
	for f := range reflect.TypeFor[Config]().Fields() {
		tag, tagged := f.Tag.Lookup("json")
		name, _, _ := strings.Cut(tag, ",")
		if !f.IsExported() || !tagged || name == "-" {
			assert.False(t, isKnownConfigKey(f.Name), "%s has no JSON name", f.Name)
			continue
		}
		known++
		assert.True(t, isKnownConfigKey(name), name)
		assert.True(t, isKnownConfigKey(strings.ToUpper(name)), name)
		assert.True(t, isKnownConfigKey(strings.ToLower(name)), name)
		if !strings.EqualFold(name, f.Name) {
			assert.False(t, isKnownConfigKey(f.Name), "the Go name %s is no key", f.Name)
		}
	}
	assert.Positive(t, known)
	assert.Len(t, knownConfigKeys(), known)
	for _, name := range []string{"laterSetting", "servers", "currentServer", ""} {
		assert.False(t, isKnownConfigKey(name), "%q", name)
	}
}

// TestAWriteWithNoKeptKeyIsTheOutputOfTheFields asserts that a config with
// every field set and no kept key writes the same bytes as the YAML of its
// fields alone.
func TestAWriteWithNoKeptKeyIsTheOutputOfTheFields(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	telemetry := "false"
	c := &Config{
		DefaultProfile:         "prod",
		Profiles:               map[string]Server{"prod": {URL: "https://prod.example.com"}},
		PluginLogins:           map[string]Server{},
		CredentialStore:        "file",
		ReadOnly:               true,
		TokenReuse:             true,
		Telemetry:              &telemetry,
		Completion:             CompletionConfig{},
		CredentialTransitionID: "0123456789abcdef0123456789abcdef",
	}
	c.SetPath(FilePath(dir))
	require.NoError(t, c.Write())
	require.NotEmpty(t, c.BindingStamp)
	written, err := os.ReadFile(FilePath(dir))
	require.NoError(t, err)
	want, err := yamlwrite.Marshal(configFields(*c))
	require.NoError(t, err)
	assert.Equal(t, string(want), string(written))
}

// TestAWriteAfterTheReloadKeepsTheKeysOfTheReloadedFile asserts that when
// config.yaml changes during the credential read and the run loads it again,
// a write of the config keeps the unknown key of the file as it is now.
func TestAWriteAfterTheReloadKeepsTheKeysOfTheReloadedFile(t *testing.T) {
	for _, s := range storedStampStores[:4] {
		t.Run(s.name, func(t *testing.T) {
			dir, cfg, st := storedStampDirectory(t, s.policy, s.open)
			require.Empty(t, cfg.unknownKeys)
			recreateProd(t, dir, st)
			f, err := os.OpenFile(FilePath(dir), os.O_APPEND|os.O_WRONLY, 0o600)
			require.NoError(t, err)
			_, err = f.WriteString("laterSetting: reloaded" + "\n")
			require.NoError(t, err)
			require.NoError(t, f.Close())

			_, err = cfg.EffectiveFor(st, Selection{})
			require.NoError(t, err)
			require.Equal(t, "u-mallory", cfg.Profiles["prod"].User.ID, "the caller's config is the file as it is now")
			require.NoError(t, cfg.Write())
			assert.Equal(t, "reloaded", keepDecoded(t, dir)["laterSetting"])
		})
	}
}
