package config

import (
	"errors"
	"strconv"
	"unicode/utf8"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// MaxRecordedServerText is the most bytes of one server text config.yaml
// records: a user id, an auth config or a login name.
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

// ErrServerTextNotRecordable marks a login refused because the server
// returned a user id or an auth config RecordableServerText refuses: the same
// login is refused again.
var ErrServerTextNotRecordable = errors.New("the server returned a text config.yaml cannot record")

// WithRecordableServerText is in with RecordableServerText applied to the
// server text auth login records: a login name that fails it is dropped, and
// the login records none; a user id or an auth config that fails it is a
// VALIDATION error, and nothing may be stored.
func (in PersistLoginInput) WithRecordableServerText() (PersistLoginInput, error) {
	if !RecordableServerText(in.TokenLoginName) {
		in.TokenLoginName = ""
	}
	for _, f := range []struct{ field, value string }{
		{"user id", in.TokenUserID},
		{"auth config", in.TokenAuthConfig},
	} {
		if RecordableServerText(f.value) {
			continue
		}
		return in, clierr.New(clierr.CodeValidation,
			"the server returned a "+f.field+" that config.yaml cannot record: "+clierr.IDText(cutAtRune(f.value, shownServerTextBytes))+
				" ("+strconv.Itoa(len(f.value))+" bytes"+cutNote(f.value)+"); nothing was stored").
			WithHint("the " + f.field + " is longer than " + strconv.Itoa(MaxRecordedServerText) +
				" bytes or has a character that cannot be shown; report it to the administrator of the Rancher server").
			WithCause(ErrServerTextNotRecordable)
	}
	return in, nil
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
