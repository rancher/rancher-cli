package token

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// TestARefusalOfAnotherUserShowsAUserIDThatCannotBeRecordedCut asserts the
// three refusals that name the user a server returned, the token created
// from a stored login, the interactive sign-in of a call that stores nothing
// (token reuse off) and the kubectl login (token reuse on), quote a user id
// config.yaml can record whole and show one it cannot as
// config.ShownServerText does: at most 64 bytes, escaped, with the length.
func TestARefusalOfAnotherUserShowsAUserIDThatCannotBeRecordedCut(t *testing.T) {
	long := "user-" + strings.Repeat("\u00e9", 126)
	exact := "user-" + strings.Repeat("a", config.MaxRecordedServerText-len("user-"))
	require.Len(t, long, config.MaxRecordedServerText+1)
	for _, tc := range []struct {
		name, returned, shown string
	}{
		{name: "a user id of 257 bytes", returned: long, shown: config.ShownServerText(long)},
		{name: "a user id with a newline", returned: "user-a\nb", shown: clierr.IDText("user-a\nb") + " (8 bytes)"},
		{name: "a user id with U+2028", returned: "user-b\u2028", shown: config.ShownServerText("user-b\u2028")},
		{name: "a user id of 256 bytes", returned: exact, shown: "'" + exact + "'"},
		{name: "a user id of 8 bytes", returned: "user-bob", shown: "'user-bob'"},
	} {
		check := func(t *testing.T, msg, prefix string) {
			t.Helper()
			assert.True(t, strings.HasPrefix(msg, prefix+tc.shown+", "), msg)
			if !config.RecordableServerText(tc.returned) && len(tc.returned) > 64 {
				assert.NotContains(t, msg, tc.returned, "the whole value is not shown")
			}
		}
		t.Run(tc.name+", the token created from a stored login", func(t *testing.T) {
			x := serverTextFixture(t, false, tc.returned, testrancher.Options{}, nil)
			x.entry("prod", "bob", "", false)
			_, err := x.executeWith(authCall{cluster: "c-test", name: "prod", userID: "user-alice"})
			ce, msg := refusal(t, err)
			assert.Equal(t, clierr.CodeAuth, ce.Code)
			check(t, msg, "the stored login of profile 'prod' belongs to Rancher user ")
			assert.Equal(t, 1, x.revoked(), "the created token is revoked")
		})
		for _, reuse := range []bool{false, true} {
			way := "the interactive sign-in"
			if reuse {
				way = "the kubectl login"
			}
			t.Run(tc.name+", "+way, func(t *testing.T) {
				x := serverTextFixture(t, reuse, tc.returned, testrancher.Options{}, nil)
				_, err := x.executeWith(authCall{cluster: "c-test", userID: "user-alice", signIn: []string{"bob", "pw-bob"}})
				ce, msg := refusal(t, err)
				assert.Equal(t, clierr.CodeAuth, ce.Code)
				check(t, msg, "the sign-in was made as Rancher user ")
				assert.Contains(t, msg, ", and this exec block names user 'user-alice' with --user-id; ")
				assert.GreaterOrEqual(t, x.revoked(), 1)
			})
		}
	}
}
