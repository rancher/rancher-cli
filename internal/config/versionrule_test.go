package config

import (
	"errors"
	"os"
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestAFileWithNoVersionIsOlderThanEveryVersion asserts that a file or record
// of the config directory with no version is read as an earlier version's,
// never as the current one: config.yaml and an identity record are refused
// with CONFIG_VERSION whose details carry a null foundVersion, and a cached
// credential record is a miss.
func TestAFileWithNoVersionIsOlderThanEveryVersion(t *testing.T) {
	t.Parallel()
	t.Run("config.yaml", func(t *testing.T) {
		t.Parallel()
		path := FilePath(t.TempDir())
		require.NoError(t, os.WriteFile(path, []byte("defaultProfile: prod\nprofiles:\n  prod:\n    url: https://r.ex\n"), 0o600))
		_, err := Load(path)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, "%T %v", err, err)
		assert.Equal(t, clierr.CodeConfigVersion, ce.Code)
		d := configVersionFields(t, ce)
		assert.Contains(t, d, "foundVersion")
		assert.Nil(t, d["foundVersion"])
		assert.Contains(t, ce.Message, "has no version: an earlier release of the CLI wrote it")
	})
	t.Run("an identity record", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		_, data := recordWithVersion(t, "prod", "tok", "")
		path := placeRecord(t, dir, "prod", data)
		_, err := readIdentityRecord(dir, "prod")
		assertIdentityVersionRefusal(t, err, dir, path, "prod", nil)
	})
	t.Run("a cached credential record", func(t *testing.T) {
		t.Parallel()
		cfg := recordConfig()
		a := &CacheAnchor{Dir: "/d", Cfg: cfg}
		rec := CacheBindingFor("/d", cfg, "prod").record("tok", time.Time{}, "prod", "https://r.ex", "c")
		require.True(t, a.valid(rec), "the control record is served")
		rec.Version = 0
		assert.False(t, a.valid(rec), "a record with no version is a miss")
	})
}

// TestTheSingleValueFilesKeepTheirForm asserts the two files of the config
// directory that hold one plain value and no version: the binding stamp is
// one line of 32 lower-case hex characters that its reader accepts, and the
// credential store pin is one line naming the store, for each store the
// reader accepts. A second line in either would make every build read the
// file as damaged or absent.
func TestTheSingleValueFilesKeepTheirForm(t *testing.T) {
	t.Parallel()
	t.Run("the binding stamp", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		stamp, err := newBindingStamp()
		require.NoError(t, err)
		require.NoError(t, writeBindingStamp(dir, stamp))
		raw, err := os.ReadFile(BindingStampPath(dir))
		require.NoError(t, err)
		assert.Regexp(t, regexp.MustCompile(`\A[0-9a-f]{32}\n\z`), string(raw))
		assert.Equal(t, stamp+"\n", string(raw))
		got, ok := readBindingStamp(dir)
		assert.True(t, ok)
		assert.Equal(t, stamp, got)
	})
	for _, backend := range []string{"keychain", "file"} {
		t.Run("the pin of the "+backend+" store", func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			require.NoError(t, WritePin(dir, backend))
			raw, err := os.ReadFile(PinPath(dir))
			require.NoError(t, err)
			assert.Equal(t, backend+"\n", string(raw))
			assert.Equal(t, backend, ReadPin(dir))
		})
	}
}

// TestTheHelperRecordsKeepTheirFields asserts the fields of the credential
// helper records file, the one struct written to the config directory with
// no version: each record names a helper, an entry name and a server URL,
// which mean the same in every version. A field added to either type fails
// here; the field then needs a version on the file.
func TestTheHelperRecordsKeepTheirFields(t *testing.T) {
	t.Parallel()
	keys := func(typ reflect.Type) []string {
		var out []string
		for f := range typ.Fields() {
			out = append(out, f.Name+" "+f.Tag.Get("json"))
		}
		return out
	}
	assert.Equal(t, []string{"Helper helper", "Name name", "CanonicalURL canonicalURL"}, keys(reflect.TypeFor[HelperRecord]()))
	assert.Equal(t, []string{"Entries entries", "dirty "}, keys(reflect.TypeFor[helperRecords]()))
}
