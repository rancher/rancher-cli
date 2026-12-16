package config

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// FuzzConfigLoad fuzzes Load against arbitrary file bytes. One worker-private
// temp file is created once, outside f.Fuzz, and overwritten on every
// iteration - no per-iteration TempDir or cleanup accumulation. Setup I/O
// failures fail distinctly (t.Fatal), never as parser findings. Never call
// t.Parallel() here - it panics inside f.Fuzz.
func FuzzConfigLoad(f *testing.F) {
	path := FilePath(f.TempDir())

	f.Add("")
	f.Add("version: 2\ndefaultProfile: prod\nprofiles:\n  prod:\n    url: https://example.com\n    user: {kind: user, id: u-1}\npluginLogins:\n  exec-login-example.com:\n    url: https://example.com\n    provenance: execLogin\n    signedInWithSkipVerify: true\n")
	f.Add("currentServer: prod\nservers:\n  prod:\n    url: https://example.com\n")
	f.Add("version: 3\nprofiles: [not, a, map]\n")
	f.Add("version: 2.0\n")
	f.Add("version: \"2\"\n")
	f.Add("not: valid: yaml: [")
	f.Add("version: 2\nprofiles: []\n")
	f.Add("version: 2\nreadOnly: true\n")
	f.Add("readOnly: true\n")
	f.Add("version: 2\nlaterSetting: {a: [1, \"x\"]}\nquoted: \"true\"\nempty: null\nbig: 9007199254740993\nintKey: {1: x}\nanchored: &m {k: v}\naliased: *m\n")
	f.Add("version: 2\n<<: {mergedLater: 1}\nbase: &b {k: v}\n\"<<\": 1\n")
	f.Add("version: 2\n1: x\ntrue: y\ntwice: 1\nTWICE: 2\nbadKey: {true: x}\n")
	f.Add("version: 2\nnegZero: -0.0\nhuge: 123456789012345678901234567890\nbinary: !!binary /w==\nfloats: [1.0, 1e3, 0x1F]\n")
	f.Add("- a list\n")
	f.Add("\x00\x01\x02")
	f.Add("version: 2\ndefaultProfile: \"" + strings.Repeat("a", 4096) + "\"\n")

	f.Fuzz(func(t *testing.T, data string) {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatalf("setup: writing fuzzed config: %v", err)
		}

		cfg, err := Load(path) // (a): no panic
		require.NotNil(t, cfg, "Load must return a non-nil Config alongside an error")

		dv, verr := ReadDocumentVersion([]byte(data))
		if verr == nil && !dv.Null && !dv.NotMapping && (!dv.Present || dv.NotInteger || dv.Version != ConfigVersion) {
			// A file of another version, or whose version is not an
			// integer, is refused before its body is read: never loaded,
			// never written back.
			require.Error(t, err, "a file of another version must be refused")
		}
		if err != nil {
			return
		}

		// (b) "safe to re-save": Write succeeds and a reload of the
		// rewritten file succeeds, is usable and is of this version.
		require.NoError(t, cfg.Write())
		reloaded, err := Load(path)
		require.NoError(t, err)
		require.NotNil(t, reloaded)
		assert.NotNil(t, reloaded.Profiles)
		assert.NotNil(t, reloaded.PluginLogins)
		assert.EqualValues(t, ConfigVersion, reloaded.Version)
		// The file written from the first load has the keys that load kept,
		// no more and no fewer, and a second write changes no value: a value
		// may change once, on the first write (-0.0 is written as 0), and
		// never again.
		assert.Equal(t, slices.Sorted(maps.Keys(cfg.unknownKeys)), slices.Sorted(maps.Keys(reloaded.unknownKeys)))
		require.NoError(t, reloaded.Write())
		again, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, reloaded.unknownKeys, again.unknownKeys)
	})
}
