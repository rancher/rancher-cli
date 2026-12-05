package output

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

func sampleProfile() *Profile {
	return &Profile{
		Name: "alice-prod", URL: "https://rancher.example.com",
		User:       &ProfileUser{Kind: "user", ID: "u-b4qkhsnliz"},
		Credential: ProfileCredential{Source: "stored"}, ChosenBy: "flag",
	}
}

func decodeObject(t *testing.T, p *Profile) map[string]any {
	t.Helper()
	b, err := json.Marshal(p)
	require.NoError(t, err)
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m))
	return m
}

// TestProfileFormsCarryTheirKeys asserts the keys of each form: the full
// form always has user, null when not known; the short form the name and
// the credential; the name-only form the name and how it was chosen; a
// name-only object stays name-only in any form.
func TestProfileFormsCarryTheirKeys(t *testing.T) {
	t.Parallel()
	p := sampleProfile()
	assert.Equal(t, map[string]any{
		"name": "alice-prod", "url": "https://rancher.example.com",
		"user":       map[string]any{"kind": "user", "id": "u-b4qkhsnliz"},
		"credential": map[string]any{"source": "stored"}, "chosenBy": "flag",
	}, decodeObject(t, p.In(ProfileFull)))
	assert.Equal(t, map[string]any{"name": "alice-prod", "credential": map[string]any{"source": "stored"}}, decodeObject(t, p.In(ProfileShort)))
	assert.Equal(t, map[string]any{"name": "alice-prod", "chosenBy": "flag"}, decodeObject(t, p.In(ProfileNameOnly)))

	helper := &Profile{Name: "alice-prod", URL: "https://rancher.example.com", Credential: ProfileCredential{Source: "helper", Helper: "pass"}, ChosenBy: "default"}
	assert.Equal(t, map[string]any{
		"name": "alice-prod", "url": "https://rancher.example.com", "user": nil,
		"credential": map[string]any{"source": "helper", "helper": "pass"}, "chosenBy": "default",
	}, decodeObject(t, helper.In(ProfileFull)))

	noName := &Profile{URL: "https://other.example.com", Credential: ProfileCredential{Source: "RANCHER_CLI_TOKEN"}}
	assert.Equal(t, map[string]any{"url": "https://other.example.com", "user": nil, "credential": map[string]any{"source": "RANCHER_CLI_TOKEN"}},
		decodeObject(t, noName.In(ProfileFull)))
	assert.Nil(t, noName.In(ProfileNameOnly), "a name-only object with no name carries no key")

	refused := &Profile{Name: "nobody", ChosenBy: "variable", Form: ProfileNameOnly}
	for _, form := range []ProfileForm{ProfileFull, ProfileShort, ProfileNameOnly} {
		assert.Equal(t, map[string]any{"name": "nobody", "chosenBy": "variable"}, decodeObject(t, refused.In(form)))
	}
	assert.Nil(t, (*Profile)(nil).In(ProfileFull))
}

// TestSetProfilePutsOneKeyAndRemovesTheRemovalMark asserts that an envelope
// carries the object under profile or pluginLogin, never both, and without
// clierr.RemovalMark in its strings; a control character stays as data.
func TestSetProfilePutsOneKeyAndRemovesTheRemovalMark(t *testing.T) {
	t.Parallel()
	p := &Profile{Name: "a\x07b" + clierr.RemovalMark, ChosenBy: "flag", Form: ProfileNameOnly}
	for _, pluginLogin := range []bool{false, true} {
		env := NewEnvelope("X", nil)
		env.SetProfile(p, pluginLogin)
		b, err := json.Marshal(env)
		require.NoError(t, err)
		var m map[string]any
		require.NoError(t, json.Unmarshal(b, &m))
		key, absent := "profile", "pluginLogin"
		if pluginLogin {
			key, absent = absent, key
		}
		assert.NotContains(t, m, absent)
		assert.Equal(t, map[string]any{"name": "a\x07b", "chosenBy": "flag"}, m[key])
	}
	assert.Equal(t, "a\x07b"+clierr.RemovalMark, p.Name, "the object set is not changed")
	env := NewEnvelope("X", nil)
	env.SetProfile(p, false)
	env.SetProfile(nil, false)
	assert.Nil(t, env.Profile)
	assert.Nil(t, env.PluginLogin)
}

// TestFullProfileSizeIsBounded asserts that the full object, compact, is at
// most its strings plus 200 bytes, for the longest profile name and a long
// URL and user id, with a helper.
func TestFullProfileSizeIsBounded(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("n", 454)
	url := "https://" + strings.Repeat("h", 200) + ".example.com:8443"
	id := "u-" + strings.Repeat("i", 254)
	helper := strings.Repeat("p", 64)
	p := &Profile{Name: name, URL: url, User: &ProfileUser{Kind: "user", ID: id}, Credential: ProfileCredential{Source: "helper", Helper: helper}, ChosenBy: "variable"}
	b, err := json.Marshal(p.In(ProfileFull))
	require.NoError(t, err)
	assert.LessOrEqual(t, len(b), len(name)+len(url)+len(id)+len(helper)+200, "%s", b)
}
