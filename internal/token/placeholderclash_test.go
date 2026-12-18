package token

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newProfileUses lists the texts that show a message writing <name> for a
// profile the reader creates under a name of their choice; existingProfileUses
// lists the texts that show it writing <name> for a profile that already
// exists. A message with a text of the first list fails, with or without one
// of the second: the profile the reader creates is <new-name>, and <name>
// always means an existing profile. A login that creates a profile gives its
// server with --url; auth login <name> --default logs in again to a profile
// that exists.
var (
	newProfileUses      = []string{"<name> stands for a name of your choice", "auth login <name> --url"}
	existingProfileUses = []string{
		"--profile <name>",
		"auth logout <name>",
		"auth set-default-profile <name>",
		"auth delete-profile <name>",
		"auth set-server-ca <name>",
	}
)

// placeholderClash is what is wrong when a message writes <name> for a profile
// the reader creates, alone or with one that exists, "" when it does not.
func placeholderClash(message string) string {
	var created, existing string
	for _, use := range newProfileUses {
		if strings.Contains(message, use) {
			created = use
		}
	}
	for _, use := range existingProfileUses {
		if strings.Contains(message, use) {
			existing = use
		}
	}
	switch {
	case created == "":
		return ""
	case existing == "":
		return "<name> stands for a new profile in " + created + "; say <new-name>"
	}
	return "<name> stands for a new profile in " + created + " and for an existing profile in " + existing
}

// requireOnePlaceholderPerProfile asserts message writes <name> only for a
// profile that exists: the profile a login in the message creates is <new-name>.
func requireOnePlaceholderPerProfile(t *testing.T, message string) {
	t.Helper()
	require.Empty(t, placeholderClash(message), "message %q", message)
}

// TestPlaceholderClashFindsOneNameForTwoProfiles asserts the check refuses a
// message that writes <name> for a profile the reader creates, alone or with
// one that exists, and accepts the same message with <new-name> for the first.
func TestPlaceholderClashFindsOneNameForTwoProfiles(t *testing.T) {
	t.Parallel()
	const login = "pipe an API token to: rancher auth login <name> --url 'https://other.example.com' --token-stdin"
	const regenerate = "with: rancher --profile <name> kubeconfig --cluster 'c-1'"
	for _, tc := range []struct {
		name, message string
		clash         bool
	}{
		{"a login and a regeneration that share <name>", "<name> stands for a name of your choice; " + login + "; to use https://r.example.com, regenerate it from a profile at that server " + regenerate, true},
		{"a login that shares <name> with a logout", "<name> stands for a name of your choice; " + login + "; or for each other kubectl login run: rancher auth logout <name>", true},
		{"a login that shares <name> with a new default profile", "<name> stands for a name of your choice; " + login + "; or make a profile the default with: rancher auth set-default-profile <name>", true},
		{"a login that shares <name> with a profile delete", "<name> stands for a name of your choice; " + login + "; or remove a profile with: rancher auth delete-profile <name>", true},
		{"a login that shares <name> with a change of a server's CA", "<name> stands for a name of your choice; " + login + "; or change the CA of a server with: rancher auth set-server-ca <name> --cacert <file>", true},
		{"a login with --url that shares <name> with a logout, with no explanation of <name>", login + "; or for each other kubectl login run: rancher auth logout <name>", true},
		{"a login of a listed profile that makes it the default, with --profile", "no default profile; the profiles are prod and staging; name one with --profile <name> or set RANCHER_CLI_PROFILE to <name>; or make it the default with: rancher auth set-default-profile <name>; or: rancher auth login <name> --default", false},
		{"a login alone with the explanation of <name>", "<name> stands for a name of your choice; " + login, true},
		{"a login alone with no explanation of <name>", login, true},
		{"a login alone with <new-name>", "<new-name> stands for a name of your choice; " + strings.ReplaceAll(login, "<name>", "<new-name>"), false},
		{"a login with <new-name> and a regeneration with <name>", "<new-name> stands for a name of your choice; " + strings.ReplaceAll(login, "<name>", "<new-name>") + "; to use https://r.example.com, regenerate it from a profile at that server " + regenerate, false},
		{"a regeneration alone", "regenerate it from a profile at that server " + regenerate, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.clash {
				assert.NotEmpty(t, placeholderClash(tc.message))
			} else {
				assert.Empty(t, placeholderClash(tc.message))
			}
		})
	}
}
