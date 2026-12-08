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
// name that fails the test is dropped with no error, and a user id, an auth
// config, a token name or a token expiry that fails it is VALIDATION, with
// ErrServerTextNotRecordable as its cause. A token with no expiry and any
// format of a time pass.
func TestWithRecordableServerTextDropsALoginNameAndRefusesAnID(t *testing.T) {
	t.Parallel()
	ok := PersistLoginInput{TokenUserID: "user-a", TokenAuthConfig: "local", TokenLoginName: "alice",
		TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: strings.Repeat("t", 256)}, ExpiresAt: "2030-01-01T00:00:00Z"}
	got, err := ok.WithRecordableServerText()
	require.NoError(t, err)
	assert.Equal(t, ok, got)

	for _, expiry := range []string{"", "tomorrow", "1893456000000", strings.Repeat("9", 256)} {
		in := ok
		in.ExpiresAt = expiry
		_, err := in.WithRecordableServerText()
		require.NoError(t, err, "an expiry of %q is recorded", expiry)
	}
	_, err = PersistLoginInput{TokenUserID: "user-a"}.WithRecordableServerText()
	require.NoError(t, err, "a login of a token with no name and no expiry")

	dropped := ok
	dropped.TokenLoginName = strings.Repeat("a", 257)
	got, err = dropped.WithRecordableServerText()
	require.NoError(t, err)
	assert.Empty(t, got.TokenLoginName)

	for _, in := range []PersistLoginInput{
		{TokenUserID: "user-\n"},
		{TokenUserID: "user-a", TokenAuthConfig: strings.Repeat("c", 257)},
		{TokenUserID: "user-a", TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: strings.Repeat("t", 257)}},
		{TokenUserID: "user-a", TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindV3, Name: "token-\u200b"}},
		{TokenUserID: "user-a", ExpiresAt: strings.Repeat("9", 257)},
		{TokenUserID: "user-a", ExpiresAt: "2030-01-01T00:00:00Z\n"},
	} {
		_, err := in.WithRecordableServerText()
		ce, isCE := errors.AsType[*clierr.Error](err)
		require.True(t, isCE, "got %v", err)
		assert.Equal(t, clierr.CodeValidation, ce.Code)
		assert.ErrorIs(t, err, ErrServerTextNotRecordable)
	}
}

// TestRecordableServerTextErrorShowsTheStartOfTheValue asserts the refusal
// of a value RecordableServerText fails: VALIDATION, the field named, at most
// the first 64 bytes shown, cut at a whole character and escaped, the length,
// the hint and ErrServerTextNotRecordable as its cause; a value that passes
// gives nil, and WithRecordableServerText gives the same refusal.
func TestRecordableServerTextErrorShowsTheStartOfTheValue(t *testing.T) {
	t.Parallel()
	require.NoError(t, RecordableServerTextError("user id", strings.Repeat("a", MaxRecordedServerText)))
	long := "user-" + strings.Repeat("\u00e9", 200)
	for _, tc := range []struct{ name, field, value, message string }{
		{"a user id of 405 bytes", "user id", long,
			"the server returned a user id that config.yaml cannot record: user-" + strings.Repeat("\u00e9", 29) + " (405 bytes, the first 63 bytes shown); nothing was stored"},
		{"an auth config with a newline", "auth config", "corp\nldap",
			"the server returned an auth config that config.yaml cannot record: " + clierr.IDText("corp\nldap") + " (9 bytes); nothing was stored"},
		{"a token name of 300 bytes", "token name", strings.Repeat("t", 300),
			"the server returned a token name that config.yaml cannot record: " + strings.Repeat("t", 64) + " (300 bytes, the first 64 bytes shown); nothing was stored"},
		{"a token expiry with a newline", "token expiry", "2030-01-01\n",
			"the server returned a token expiry that config.yaml cannot record: " + clierr.IDText("2030-01-01\n") + " (11 bytes); nothing was stored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := RecordableServerTextError(tc.field, tc.value)
			ce, isCE := errors.AsType[*clierr.Error](err)
			require.True(t, isCE, "got %v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, tc.message, ce.Message)
			assert.Equal(t, "the "+tc.field+" is longer than 256 bytes or has a character that cannot be shown; report it to the administrator of the Rancher server", ce.Hint)
			require.ErrorIs(t, err, ErrServerTextNotRecordable)
		})
	}
	_, err := PersistLoginInput{TokenUserID: long}.WithRecordableServerText()
	assert.Equal(t, RecordableServerTextError("user id", long), err)
	_, err = PersistLoginInput{TokenUserID: "user-a", TokenRef: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: long}}.WithRecordableServerText()
	assert.Equal(t, RecordableServerTextError("token name", long), err)
	_, err = PersistLoginInput{TokenUserID: "user-a", ExpiresAt: long}.WithRecordableServerText()
	assert.Equal(t, RecordableServerTextError("token expiry", long), err)
}

// TestShownServerTextCutsAndEscapesTheValue asserts the text an error shows
// for a refused value: a short value whole with its length, a long one cut at
// a whole character with the length of the cut, and an unprintable character
// escaped.
func TestShownServerTextCutsAndEscapesTheValue(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "corp (4 bytes)", ShownServerText("corp"))
	assert.Equal(t, clierr.IDText("a\nb")+" (3 bytes)", ShownServerText("a\nb"))
	long := "user-" + strings.Repeat("\u00e9", 200)
	assert.Equal(t, "user-"+strings.Repeat("\u00e9", 29)+" (405 bytes, the first 63 bytes shown)", ShownServerText(long))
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
