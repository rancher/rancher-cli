package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
	"sigs.k8s.io/yaml"
)

// TestAnIdentityRecordRefusalNamesTheAccountOfItsCredential asserts that the
// refusal of a damaged identity record names the keychain account the entry's
// credential is stored under, with only the id left to fill in: put the id
// the record holds in its place, and the keychain holds that account, for a
// profile and for a kubectl login.
func TestAnIdentityRecordRefusalNamesTheAccountOfItsCredential(t *testing.T) {
	account := regexp.MustCompile(`keychain entry whose account name is (.+?), then delete the file`)
	for _, entry := range []string{"prod", "exec-login-r.ex"} {
		t.Run(entry, func(t *testing.T) {
			keyring.MockInit()
			dir, store := keychainDir(t)
			ref := ServerRef{Name: entry, URL: "https://r.ex"}
			require.NoError(t, store.SetToken(ref, "token-1"))

			path := filepath.Join(identityDirPath(dir), identityFileName(entry))
			raw, err := os.ReadFile(path)
			require.NoError(t, err)
			var rec map[string]any
			require.NoError(t, yaml.Unmarshal(raw, &rec))
			id, _ := rec["id"].(string)
			require.Len(t, id, identityIDLen)
			// The entry without the prefix of its kind: a record for another
			// entry.
			rec["entry"] = entry
			damaged, err := yaml.Marshal(rec)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(path, damaged, 0o600))

			_, err = store.GetToken(ref)
			require.Error(t, err)
			assert.True(t, IsCredentialIdentityError(err), "%v", err)
			require.ErrorContains(t, err, "is a record for another profile or kubectl login")
			m := account.FindStringSubmatch(err.Error())
			require.Len(t, m, 2, "the refusal names an account: %v", err)
			named := strings.Replace(m[1], "<that id>", id, 1)
			assert.NotEqual(t, m[1], named, "the id is left to fill in: %s", m[1])
			tok, kerr := keyring.Get(keyringService, named)
			require.NoError(t, kerr, "the keychain holds the account the refusal names: %s", named)
			assert.Equal(t, "token-1", tok)
		})
	}
}
