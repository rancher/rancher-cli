package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestMaskedCacheServerAndKey asserts a cache record's server and key show as
// stored, except that a server which is the identity of the URL of an entry
// that holds an @ after the host shows as unusable in both, the key the way a
// deleted key does.
func TestMaskedCacheServerAndKey(t *testing.T) {
	t.Parallel()
	cfg := &Config{Profiles: map[string]Server{
		"plain":  {URL: "https://hostzq7"},
		"userid": {URL: "https://u:pwzq7@other.example"},
		"misred": {URL: "https://admin:1234/pwzq7@x"},
		"y":      {URL: "https://admin:1234"},
	}}
	for _, tc := range []struct{ name, server, key, wantServer, wantKey string }{
		{"a plain server", "https://hostzq7", "x@https://hostzq7/c-1", "https://hostzq7", "x@https://hostzq7/c-1"},
		{"a server of an entry with userinfo", "https://other.example", "x@https://other.example/c-1", "https://other.example", "x@https://other.example/c-1"},
		{"the host read from an entry URL", "https://admin:1234", "x@https://admin:1234/c-1", "<unusable URL>", "x@<unusable URL>/c-1"},
		{"a key with a user id", "https://admin:1234", "user-id:u-abc12/x@https://admin:1234/c-1", "<unusable URL>", "user-id:u-abc12/x@<unusable URL>/c-1"},
		{"another server", "https://elsewhere.example", "x@https://elsewhere.example/c-1", "https://elsewhere.example", "x@https://elsewhere.example/c-1"},
		{"a usable entry at the same identity", "https://admin:1234", "y@https://admin:1234/c-1", "<unusable URL>", "y@<unusable URL>/c-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			shown, _ := MaskedCacheServer(cfg, tc.server)
			assert.Equal(t, tc.wantServer, shown)
			assert.Equal(t, tc.wantKey, MaskedCacheKey(cfg, tc.server, tc.key))
		})
	}
}
