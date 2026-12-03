package token

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/zalando/go-keyring"

	"github.com/rancher/rancher-cli/internal/config"
)

// TestShimNeverIdentifiesAnEntryByItsSlotName asserts the legacy token
// command's cache-slot label identifies no entry, even where an entry has the
// label for its name: the credential lookup for a call that recorded no entry
// finds the same none and never refuses with a change of config.yaml.
func TestShimNeverIdentifiesAnEntryByItsSlotName(t *testing.T) {
	keyring.MockInit()
	slot := config.LegacyCachePrefix + "alice"
	cfg := withEntries(&config.Config{}, map[string]config.Server{slot: {URL: "https://r.ex"}})
	got := lookupStoredLogin(cfg, config.NewFileStore(t.TempDir()), "https://r.ex", slot, "", true,
		entryChoice{known: true, name: ""}, userCheck{})
	assert.Empty(t, got.Identified)
	assert.False(t, got.identifiedErr)
	if got.Err != nil {
		assert.NotContains(t, got.Err.Error(), "config.yaml changed")
	}
}
