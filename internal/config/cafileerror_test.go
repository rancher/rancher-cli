package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestResolveCAUnreadableFileHasNoPath asserts the error of a CA file that
// cannot be read is a *CAFileError that gives the reason the operating system
// gives and has no part of the path in any printing of it, and that errors.Is
// still finds the reason.
func TestResolveCAUnreadableFileHasNoPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	const canary = "s3cretpath9"
	require.NoError(t, os.Mkdir(filepath.Join(dir, canary+"dir"), 0o700))
	for name, path := range map[string]string{
		"a missing file": filepath.Join(dir, canary),
		"a directory":    filepath.Join(dir, canary+"dir"),
		"a bare word":    canary,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := ResolveCA(path)
			cafe, ok := errors.AsType[*CAFileError](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, "the CA file cannot be read: "+testfs.ReadReason(t, path), cafe.Error())
			assert.NotContains(t, fmt.Sprintf("%v %+v %#v %s", err, err, err, err), canary)
			pe, ok := errors.AsType[*fs.PathError](err)
			require.True(t, ok)
			assert.Empty(t, pe.Path)
		})
	}
	_, err := ResolveCA(filepath.Join(dir, canary))
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

// TestResolveCAFromNamesWhereTheCAIsFrom asserts the refusal of a CA file that
// cannot be read names the variable, the flag, or the profile or kubectl login
// that saves the path, gives the reason the operating system gives and has no
// part of the path; and that a CA file that can be read, an inline PEM and no
// CA are not refused.
func TestResolveCAFromNamesWhereTheCAIsFrom(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "s3cretpath9")
	reason := testfs.ReadReason(t, missing)
	for _, tc := range []struct {
		name string
		from CASource
		want string
	}{
		{"the variable", CASource{Kind: CASourceVariable}, "RANCHER_CLI_CACERT cannot be read: " + reason},
		{"a profile", CASource{Kind: CASourceEntry, Entry: "prod"}, "the CA of profile 'prod' cannot be read: " + reason},
		{"a kubectl login", CASource{Kind: CASourceEntry, Entry: ExecLoginPrefix + "host-8443"}, "the CA of kubectl login '" + ExecLoginPrefix + "host-8443' cannot be read: " + reason},
		{"the flag", CASource{Kind: CASourceFlag}, "--cacert cannot be read: " + reason},
		{"the flag of a login", CASource{Kind: CASourceLoginFlag}, "--cacert cannot be read: " + reason},
		{"the flag of the legacy token command", CASource{Kind: CASourceFlag, Shim: true}, "--cacerts cannot be read: " + reason},
		{"no source", CASource{}, "the CA file cannot be read: " + reason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ResolveCAFrom(missing, tc.from)
			require.Error(t, err)
			_, typed := errors.AsType[*clierr.Error](err)
			assert.False(t, typed, "the error stays one that callers map as they did")
			require.EqualError(t, err, tc.want)
			assert.NotContains(t, fmt.Sprintf("%v %+v %#v", err, err, err), "s3cretpath9")
		})
	}
	const pem = "-----BEGIN CERTIFICATE-----\nabc\n-----END CERTIFICATE-----\n"
	for _, selector := range []string{"", pem} {
		got, err := ResolveCAFrom(selector, CASource{Kind: CASourceVariable})
		require.NoError(t, err)
		assert.Equal(t, selector, got)
	}
}

// TestEffectiveResolveCAUsesTheSourceOfTheCA asserts the CA of a connection
// that cannot be read is refused with the text that says where the connection
// took it from.
func TestEffectiveResolveCAUsesTheSourceOfTheCA(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "s3cretpath9")
	eff := Effective{CA: missing, CASource: CASource{Kind: CASourceVariable}}
	_, err := eff.ResolveCA()
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "%v", err)
	assert.Equal(t, clierr.CodeValidation, ce.Code)
	assert.Equal(t, "RANCHER_CLI_CACERT cannot be read: "+testfs.ReadReason(t, missing)+
		"; unset it, or set it to the path of a file with the server's CA certificate", ce.Message)

	got, err := Effective{}.ResolveCA()
	require.NoError(t, err)
	assert.Empty(t, got)
}
