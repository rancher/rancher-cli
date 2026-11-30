package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestACachedTokenBelongsToTheProfileOfItsEntryOrUser asserts the check that
// keeps only the cached records of one profile: a record made from the
// entry's own credential by a call that identified it, or a token created for
// the user the entry records, is kept. A record of another entry whose token
// belongs to another user is never kept, a profile with no recorded user keeps
// only its own records, and a record that identifies other entries is kept by
// its token's user alone.
func TestACachedTokenBelongsToTheProfileOfItsEntryOrUser(t *testing.T) {
	t.Parallel()
	own := func(entry string) CachedCredEntry {
		return CachedCredEntry{record: cachedCred{Kind: recordOwnCredential, Identified: entry}}
	}
	byUser := func(user string) CachedCredEntry {
		return CachedCredEntry{TokenUserID: user, record: cachedCred{Kind: recordIdentified}}
	}
	for _, tc := range []struct {
		name    string
		entry   CachedCredEntry
		profile string
		user    string
		want    bool
	}{
		{"its own credential", own("bob"), "bob", "user-bob", true},
		{"its own credential, no recorded user", own("bob"), "bob", "", true},
		{"the credential of another entry", own("alice"), "bob", "user-bob", false},
		{"a token of the recorded user", byUser("user-bob"), "bob", "user-bob", true},
		{"a token of another user", byUser("user-alice"), "bob", "user-bob", false},
		{"a token with no user, a profile with none", byUser(""), "bob", "", false},
		{"a token of a user, a profile with none", byUser("user-alice"), "bob", "", false},
	} {
		assert.Equal(t, tc.want, tc.entry.BelongsToProfile(tc.profile, tc.user), tc.name)
	}
}
