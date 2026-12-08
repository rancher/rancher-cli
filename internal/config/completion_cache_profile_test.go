package config

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
)

// TestACachedRecordIsTheProfilesOwnOrCreatedForItsUser asserts the two checks
// that decide which cached records are used for a profile. IsOwnCredentialOf:
// a record made from the entry's own credential by a call whose --name
// identified that entry is the profile's own. CreatedForProfileUser: a token
// the exec plugin created (the record has a token reference) for the user the
// profile records, through the auth config of the call's --auth-provider that
// the profile also records, is created for the profile's user. The own
// credential of another entry is neither. A record whose token belongs to
// another user is not created for the profile's user. A profile with no
// recorded user has only its own records. A record is created for the
// profile's user only when its auth config is not empty and equals the
// profile's; a profile with no recorded auth config has no such record.
func TestACachedRecordIsTheProfilesOwnOrCreatedForItsUser(t *testing.T) {
	t.Parallel()
	ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-x"}
	own := func(entry string) CachedCredEntry {
		return CachedCredEntry{record: cachedCred{Kind: recordOwnCredential, Identified: entry}}
	}
	byUser := func(user, authConfig string, tokenRef *clierr.TokenRef) CachedCredEntry {
		return CachedCredEntry{TokenUserID: user, record: cachedCred{Kind: recordIdentified, AuthConfig: authConfig, TokenRef: tokenRef}}
	}
	for _, tc := range []struct {
		name        string
		entry       CachedCredEntry
		profile     string
		user        string
		authConfig  string
		wantOwn     bool
		wantCreated bool
	}{
		{"its own credential", own("bob"), "bob", "user-bob", "okta", true, false},
		{"its own credential, no recorded user", own("bob"), "bob", "", "", true, false},
		{"the credential of another entry", own("alice"), "bob", "user-bob", "okta", false, false},
		{"a token of the recorded user", byUser("user-bob", "okta", ref), "bob", "user-bob", "okta", false, true},
		{"a token of another user", byUser("user-alice", "okta", ref), "bob", "user-bob", "okta", false, false},
		{"a token with no user, a profile with none", byUser("", "okta", ref), "bob", "", "okta", false, false},
		{"a token of a user, a profile with no user", byUser("user-alice", "okta", ref), "bob", "", "okta", false, false},
		{"the recorded user, another auth config", byUser("user-bob", "okta", ref), "bob", "user-bob", "keycloak", false, false},
		{"an auth config, a profile with none", byUser("user-bob", "okta", ref), "bob", "user-bob", "", false, false},
		{"no auth config, a profile with one", byUser("user-bob", "", ref), "bob", "user-bob", "okta", false, false},
		{"no auth config, a profile with none", byUser("user-bob", "", ref), "bob", "user-bob", "", false, false},
		{"a token of the recorded user with no token reference", byUser("user-bob", "okta", nil), "bob", "user-bob", "okta", false, false},
	} {
		assert.Equal(t, tc.wantOwn, tc.entry.IsOwnCredentialOf(tc.profile), tc.name)
		assert.Equal(t, tc.wantCreated, tc.entry.CreatedForProfileUser(tc.user, tc.authConfig), tc.name)
	}
}
