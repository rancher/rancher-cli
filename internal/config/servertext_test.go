package config

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestRecordableServerTextIsBoundedAndPrintable asserts the test every
// server text auth login records passes: at most 256 bytes, valid UTF-8 and
// no rune the output filter removes.
func TestRecordableServerTextIsBoundedAndPrintable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		v    string
		want bool
	}{
		{"empty", "", true},
		{"256 bytes", strings.Repeat("a", 256), true},
		{"257 bytes", strings.Repeat("a", 257), false},
		{"256 bytes of two-byte runes", strings.Repeat("\u00e9", 128), true},
		{"invalid UTF-8", "user-\xff", false},
		{"a newline", "alice\nbob", false},
		{"a format character", "ali\u200bce", false},
		{"a line separator", "alice\u2028", false},
		{"a direction override", "\u202ealice", false},
		{"the start of the remedy marker", "alice\u2063", false},
		{"a space", "alice smith", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, RecordableServerText(tc.v))
		})
	}
}

// TestWithRecordableServerTextDropsALoginNameAndRefusesAnID asserts a login
// name that fails the test is dropped with no error, and a user id or an
// auth config that fails it is VALIDATION, with ErrServerTextNotRecordable
// as its cause.
func TestWithRecordableServerTextDropsALoginNameAndRefusesAnID(t *testing.T) {
	t.Parallel()
	ok := PersistLoginInput{TokenUserID: "user-a", TokenAuthConfig: "local", TokenLoginName: "alice"}
	got, err := ok.WithRecordableServerText()
	require.NoError(t, err)
	assert.Equal(t, ok, got)

	dropped := ok
	dropped.TokenLoginName = strings.Repeat("a", 257)
	got, err = dropped.WithRecordableServerText()
	require.NoError(t, err)
	assert.Empty(t, got.TokenLoginName)

	for _, in := range []PersistLoginInput{
		{TokenUserID: "user-\n"},
		{TokenUserID: "user-a", TokenAuthConfig: strings.Repeat("c", 257)},
	} {
		_, err := in.WithRecordableServerText()
		ce, isCE := errors.AsType[*clierr.Error](err)
		require.True(t, isCE, "got %v", err)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.ErrorIs(t, err, ErrServerTextNotRecordable)
	}
}

// TestCutAtRuneKeepsWholeCharacters asserts the shown part of a refused
// value is at most 64 bytes and never ends inside a rune.
func TestCutAtRuneKeepsWholeCharacters(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "abc", cutAtRune("abc", 64))
	assert.Equal(t, strings.Repeat("\u00e9", 32), cutAtRune(strings.Repeat("\u00e9", 40), 64))
	assert.Equal(t, "a"+strings.Repeat("\u00e9", 31), cutAtRune("a"+strings.Repeat("\u00e9", 40), 64))
	assert.Equal(t, strings.Repeat("\xff", 64), cutAtRune(strings.Repeat("\xff", 70), 64))
}

// TestTheLoginWritesTheLoginNameByTheRulesOfEachPath asserts the record a
// login writes: auth login sets the login name beside the user id and clears
// it when the input has none; the plugin login keeps a recorded name for the
// same id and sets none.
func TestTheLoginWritesTheLoginNameByTheRulesOfEachPath(t *testing.T) {
	t.Parallel()
	now := time.Now()
	named := &Server{URL: "https://r.example", User: User{Kind: UserKindUser, ID: "user-a", Name: "old"}}
	assert.Equal(t, "new", newEntry(PersistLoginInput{TokenUserID: "user-a", TokenLoginName: "new"}, named, now).User.Name)
	assert.Empty(t, newEntry(PersistLoginInput{TokenUserID: "user-a"}, named, now).User.Name)
	assert.Equal(t, "alice", newEntry(PersistLoginInput{TokenUserID: "user-b", TokenLoginName: "alice"}, nil, now).User.Name)
	assert.Empty(t, newEntry(PersistLoginInput{TokenLoginName: "alice"}, nil, now).User.Name, "no name without a user id")
	plugin := PersistLoginInput{TokenUserID: "user-a", TokenLoginName: "new", Provenance: clierr.ProvenanceExecLogin}
	assert.Equal(t, "old", newEntry(plugin, named, now).User.Name, "the plugin login keeps the record as it was")
	assert.Empty(t, newEntry(plugin, nil, now).User.Name, "the plugin login records no name")
}
