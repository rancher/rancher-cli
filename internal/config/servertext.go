package config

import (
	"errors"
	"strconv"
	"unicode/utf8"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// MaxRecordedServerText is the most bytes of one server text config.yaml
// records: a user id, an auth config, a login name, the name of the token a
// login stores or its expiry.
const MaxRecordedServerText = 256

// shownServerTextBytes is the most bytes of a refused server text an error
// shows.
const shownServerTextBytes = 64

// RecordableServerText reports whether v, a text the server returned, may be
// recorded in config.yaml: at most MaxRecordedServerText bytes, and shown by
// the output filter as it is (clierr.NotPrintable reports false). Every
// command loads the file, and a value that fails this test would reach every
// later output that names it.
func RecordableServerText(v string) bool {
	return len(v) <= MaxRecordedServerText && !clierr.NotPrintable(v)
}

// ErrServerTextNotRecordable marks a login, or a token of the exec plugin,
// refused because the server returned a user id, an auth config, a token name
// or a token expiry RecordableServerText refuses: the same login is refused
// again.
var ErrServerTextNotRecordable = errors.New("the server returned a text config.yaml cannot record")

// RecordableServerTextError is nil when RecordableServerText passes value,
// and otherwise the VALIDATION refusal of a login that would record it.
// value is the text the server returned for field ("user id", "auth config",
// "token name" or "token expiry"). The message names the field, with "a" or
// "an" before it, and shows the value as ShownServerText does. The hint says
// to report it to the administrator of the Rancher server. The cause is
// ErrServerTextNotRecordable.
func RecordableServerTextError(field, value string) error {
	if RecordableServerText(value) {
		return nil
	}
	return clierr.New(clierr.CodeValidation,
		"the server returned "+withArticle(field)+" that config.yaml cannot record: "+ShownServerText(value)+"; nothing was stored").
		WithHint("the " + field + " is longer than " + strconv.Itoa(MaxRecordedServerText) +
			" bytes or has a character that cannot be shown; report it to the administrator of the Rancher server").
		WithCause(ErrServerTextNotRecordable)
}

// withArticle is field, one of those RecordableServerTextError takes, with "a"
// or "an" before it.
func withArticle(field string) string {
	if field == "auth config" {
		return "an " + field
	}
	return "a " + field
}

// ShownServerText is value as an error shows a server text that
// RecordableServerText refuses: at most its first 64 bytes, cut at a whole
// character and escaped, then its length in bytes in parentheses, and how
// many bytes are shown when it is cut.
func ShownServerText(value string) string {
	return clierr.IDText(cutAtRune(value, shownServerTextBytes)) +
		" (" + strconv.Itoa(len(value)) + " bytes" + cutNote(value) + ")"
}

// WithRecordableServerText is in with RecordableServerText applied to the
// server text a login records: a login name that fails it is dropped, and
// the login records none; a user id, an auth config, the name of the token
// or its expiry that fails it is the VALIDATION error of
// RecordableServerTextError, and nothing may be stored. An empty expiry, a
// token with none, passes, as does any format of a time.
func (in PersistLoginInput) WithRecordableServerText() (PersistLoginInput, error) {
	if !RecordableServerText(in.TokenLoginName) {
		in.TokenLoginName = ""
	}
	if err := RecordableServerTextError("user id", in.TokenUserID); err != nil {
		return in, err
	}
	if err := RecordableServerTextError("auth config", in.TokenAuthConfig); err != nil {
		return in, err
	}
	if in.TokenRef != nil {
		if err := RecordableServerTextError("token name", in.TokenRef.Name); err != nil {
			return in, err
		}
	}
	return in, RecordableServerTextError("token expiry", in.ExpiresAt)
}

// cutAtRune is at most n bytes of v, cut before a rune that would not fit
// whole; an invalid byte counts as one rune of one byte.
func cutAtRune(v string, n int) string {
	if len(v) <= n {
		return v
	}
	end := 0
	for end < len(v) {
		_, size := utf8.DecodeRuneInString(v[end:])
		if end+size > n {
			break
		}
		end += size
	}
	return v[:end]
}

// cutNote says the shown value is the start of v when cutAtRune cut it.
func cutNote(v string) string {
	if len(v) <= shownServerTextBytes {
		return ""
	}
	return ", the first " + strconv.Itoa(len(cutAtRune(v, shownServerTextBytes))) + " bytes shown"
}
