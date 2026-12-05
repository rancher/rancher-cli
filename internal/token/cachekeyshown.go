package token

import (
	"slices"

	"github.com/rancher/rancher-cli/internal/config"
)

// maskedMatch is what a key selects only in the masked form: how many
// records, and the one record name they all have when there is one and that
// name selects exactly those records.
type maskedMatch struct {
	n int
	// name is the shared record name, set only when every matched record has
	// it and no other record has it.
	name string
}

// maskedOnlyMatches is which cached records the key name selects only in the
// masked form list-tokens shows, when the stored form of name (or a record
// name) selects none: records that differ only in the server they name show
// one key, and such a key cannot say which it means. Both cache files are
// searched. The result is empty when a stored key or a name matches, or when
// the cache lock cannot be taken; a file that cannot be read is not searched.
func maskedOnlyMatches(store config.CredStore, cfg *config.Config, name string) maskedMatch {
	var m maskedMatch
	var matched []string
	named := map[string]int{}
	err := store.HoldCachedCreds(func(recs []config.CachedRecord, _ []*config.CacheReadError) error {
		for _, r := range recs {
			if r.Name == name || r.Key == name {
				m, matched = maskedMatch{}, nil
				return nil
			}
			named[r.Name]++
			if config.MaskedCacheKey(cfg, r.Server, r.Key) == name {
				matched = append(matched, r.Name)
			}
		}
		return nil
	})
	if err != nil || len(matched) == 0 {
		return maskedMatch{}
	}
	m.n = len(matched)
	if names := slices.Compact(slices.Sorted(slices.Values(matched))); len(names) == 1 && named[names[0]] == m.n {
		m.name = names[0]
	}
	return m
}
