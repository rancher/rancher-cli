package token

import (
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTheNextLoginOfTheEntryARecordIsOnRetiresItOrLeavesItThere asserts that
// a token recorded on an entry waits for that entry's next login. A login
// the CLI created, as the same owner, retires the token with one DELETE and
// drops its record; a pasted login sends nothing and the token stays
// recorded on the entry, with its warning.
func TestTheNextLoginOfTheEntryARecordIsOnRetiresItOrLeavesItThere(t *testing.T) {
	x := newRevFixture(t, testrancher.Options{})
	x.entry("exec-login-dev", config.Server{User: config.UserByID("user-alice")})
	devs := x.token("alice")
	x.edit(func(cfg *config.Config) {
		s := cfg.Entry("exec-login-dev")
		s.SupersededTokens = []config.SupersededToken{{Ref: *devs.Ref, UserID: "user-alice", SupersededAt: "2026-10-01T00:00:00Z",
			Server: config.CanonicalServerIdentity(x.url)}}
		setEntry(cfg, "exec-login-dev", s)
	})

	pasted := RetireSuperseded(t.Context(), config.ReadStrict, x.dir, "exec-login-dev", x.url, UserSupplied("pasted:secret"), x.load().Entry("exec-login-dev").SupersededTokens)
	assert.Len(t, pasted.Kept, 1, "a pasted login leaves the token recorded")
	assert.NotEmpty(t, pasted.Warnings)
	assert.True(t, x.alive(devs), "a pasted login sends nothing")

	fresh := x.token("alice")
	before := len(x.f.DeleteRequests())
	rep := RetireSuperseded(t.Context(), config.ReadStrict, x.dir, "exec-login-dev", x.url, fresh, x.load().Entry("exec-login-dev").SupersededTokens)
	assert.Len(t, rep.Retired, 1)
	assert.Len(t, x.f.DeleteRequests(), before+1, "one DELETE of the token")
	assert.False(t, x.alive(devs), "the login the CLI created retired it")
	assert.Empty(t, x.load().Entry("exec-login-dev").SupersededTokens, "its record is dropped")
}

// TestAKeptRecordMovedTwiceIsOneItemOfTheRevokePlan asserts that a record
// moved to its kept key twice, by two writes that replace the same token's
// record, leaves one record, so logout --all plans one item and sends one
// DELETE of the token.
func TestAKeptRecordMovedTwiceIsOneItemOfTheRevokePlan(t *testing.T) {
	x := newRevFixture(t, testrancher.Options{})
	x.login("exec-login-y", "alice")
	x.entry("exec-login-x", config.Server{User: config.UserByID("user-alice")})
	ct := x.token("alice")
	const key = "server@c-1"
	write := func(token LoginCredential, named bool) {
		x.cache(key, token, x.serverWide(), named)
	}
	setX := func(path string) {
		x.edit(func(cfg *config.Config) {
			e := cfg.Entry("exec-login-x")
			e.URL = x.url + path
			setEntry(cfg, "exec-login-x", e)
		})
	}
	for range 2 {
		setX("")
		write(ct, true)
		setX("/p@x")
		write(x.token("alice"), true)
	}
	var kept int
	for _, k := range x.cacheKeys() {
		if strings.HasPrefix(k, config.KeptTokenKeyPrefix) {
			kept++
		}
	}
	require.Equal(t, 1, kept, "one record of the token is kept: %v", x.cacheKeys())

	before := len(x.f.DeleteRequests())
	_, rep, err := x.run(x.req(DeleteForLogoutAll))
	require.NoError(t, err)
	assert.Contains(t, revokedNames(rep), ct.Ref.Name)
	var sent int
	for _, name := range deletedNames(x.f, before) {
		if name == ct.Ref.Name {
			sent++
		}
	}
	assert.Equal(t, 1, sent, "one DELETE of the token")
}
