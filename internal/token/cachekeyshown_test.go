package token

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
)

// TestTheMaskedServerOfACacheItemIsDecidedWhenItIsPlanned asserts that the
// server a cache item shows is the one decided when the item was planned,
// before the delete changes the entry: after the entry's URL changes before
// the report (the profile removed and logged in again at another URL), the
// item still shows the server as unusable, and its revoke decision (the
// reason) is not read from that URL.
func TestTheMaskedServerOfACacheItemIsDecidedWhenItIsPlanned(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{Profiles: map[string]config.Server{"x": {URL: "https://admin:1234/pwzq7@x"}}}
	d := &Deletion{req: LocalDelete{Command: DeleteForLogout, Targets: []string{"x"}}, cfg: cfg, view: cfg, removed: map[string]bool{}}
	it := d.planCacheRecord(cfg, config.CachedRecord{Key: "x@https://admin:1234/c-1", Name: "x", Server: "https://admin:1234", Cluster: "c-1"})
	d.items = append(d.items, it)
	assert.Equal(t, reasonUnproven, it.reason, "a record with no token is classified before its entry is found")
	assert.Equal(t, "<unusable URL>", d.shownServer(it))

	setEntry(cfg, "x", config.Server{URL: "https://usable.example"})
	assert.Equal(t, "<unusable URL>", d.shownServer(it), "the entry changed; the planned decision stays")
	assert.Equal(t, []string{"x@<unusable URL>/c-1"}, d.shownKeys([]string{"x@https://admin:1234/c-1"}))
}

// TestAKeyConflictNamesTheRecordNameShellQuoted asserts a record name that
// starts with a dash is written after "--" in the repair.
func TestAKeyConflictNamesTheRecordNameShellQuoted(t *testing.T) {
	t.Parallel()
	msg := clierr.ExpandRemedies(maskedKeyConflict(maskedMatch{n: 2, name: "-dash"}).Message, "")
	assert.Contains(t, msg, "to remove the 2 cached credentials named '-dash', run: rancher auth delete-token -- '-dash'")
}
