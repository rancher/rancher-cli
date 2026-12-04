package auth

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/rancher/rancher-cli/internal/config"
)

// TestTheUserLineShowsWhatTheProfileRecords asserts the user text of auth
// status and the USER cell of auth list-profiles for each part of the user a
// profile can record: the login name with the user id, the id alone, the
// login name alone (a hand edit; no empty parentheses), and nothing; and
// that the status under RANCHER_CLI_TOKEN, which reads no record, says so.
func TestTheUserLineShowsWhatTheProfileRecords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		user       *config.UserReport
		line, cell string
	}{
		{"a login name and a user id", &config.UserReport{Kind: config.UserKindUser, ID: "u-1", Name: new("carol")}, "carol (u-1)", "carol (u-1)"},
		{"a user id alone", &config.UserReport{Kind: config.UserKindUser, ID: "u-1"}, "u-1 (no login name recorded)", "u-1 (no login name recorded)"},
		{"a login name alone", &config.UserReport{Kind: config.UserKindUser, Name: new("carol")}, "carol", "carol"},
		{"no user", nil, "none", "none recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, "recorded user: "+tc.line, userLine(tc.user, false).Marked())
			assert.Equal(t, tc.cell, listUser(tc.user).Marked())
		})
	}
	assert.Equal(t, "recorded user: not read (RANCHER_CLI_TOKEN is set)", userLine(nil, true).Marked())
}
