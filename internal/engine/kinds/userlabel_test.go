package kinds

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestUserLabelRows asserts which rows name the label whose value is a user id,
// and that every row of the Token kind (the ext.cattle.io Token and the
// management.cattle.io v3 Token) is one of them.
func TestUserLabelRows(t *testing.T) {
	t.Parallel()
	want := map[string]string{
		"token":           "cattle.io/user-id",
		"managementtoken": "authn.management.cattle.io/token-userId",
	}
	got := map[string]string{}
	for _, k := range All() {
		if k.UserLabel != "" {
			got[k.Key] = k.UserLabel
		}
		if k.K8sKind == "Token" {
			assert.NotEmpty(t, k.UserLabel, "the %s row is a Token kind and has no UserLabel", k.Key)
		}
	}
	assert.Equal(t, want, got)
}

// TestValidateKindsRejectsABadUserLabel asserts a UserLabel on a row that
// cannot list by it, or one that is not a label key, fails validation, and a
// sound one passes.
func TestValidateKindsRejectsABadUserLabel(t *testing.T) {
	t.Parallel()
	sound := func() Kind {
		return Kind{Key: "thing", Name: "thing", Aliases: []string{"things"}, K8sKind: "Thing",
			Scope: Management, Policy: NSNone, UserLabel: "example.cattle.io/user-id"}
	}
	require.NoError(t, validateKinds([]Kind{sound()}))

	cases := map[string]struct {
		edit func(k *Kind)
		want string
	}{
		"downstream row":    {func(k *Kind) { k.Scope = Downstream }, "not Management with no namespace"},
		"namespaced row":    {func(k *Kind) { k.Policy = NSPlain }, "not Management with no namespace"},
		"server table":      {func(k *Kind) { k.ServerTable = true }, "not Management with no namespace"},
		"space in the key":  {func(k *Kind) { k.UserLabel = "user id" }, "not a valid label key"},
		"two slashes":       {func(k *Kind) { k.UserLabel = "a/b/c" }, "not a valid label key"},
		"selector operator": {func(k *Kind) { k.UserLabel = "user-id=x" }, "not a valid label key"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			k := sound()
			c.edit(&k)
			require.ErrorContains(t, validateKinds([]Kind{k}), c.want)
		})
	}
}

// recordedTokenLabels returns the label keys of every token object in the
// responses recorded from a real Rancher (the fidelity goldens), by the
// apiVersion of the object: a Kubernetes object (kind Token, labels in
// metadata) under its apiVersion, and the Norman form of a v3 token (type
// token, labels at the root) under management.cattle.io/v3.
func recordedTokenLabels(t *testing.T) map[string]map[string]bool {
	t.Helper()
	root := filepath.Join("..", "..", "testrancher", "fidelity", "testdata", "oracle")
	out := map[string]map[string]bool{}
	add := func(apiVersion string, labels any) {
		m, ok := labels.(map[string]any)
		if !ok {
			return
		}
		if out[apiVersion] == nil {
			out[apiVersion] = map[string]bool{}
		}
		for k := range m {
			out[apiVersion][k] = true
		}
	}
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if x["kind"] == "Token" {
				if md, ok := x["metadata"].(map[string]any); ok {
					api, _ := x["apiVersion"].(string)
					add(api, md["labels"])
				}
			}
			if x["type"] == "token" {
				add("management.cattle.io/v3", x["labels"])
			}
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	require.NoError(t, filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(path) != ".json" {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var doc any
		if json.Unmarshal(raw, &doc) == nil {
			walk(doc)
		}
		return nil
	}))
	return out
}

// TestUserLabelIsALabelRancherWrites asserts the UserLabel of each row is a
// label of a token of its own apiVersion in the responses recorded from a real
// Rancher. A key mistyped the same way in a row and in TestUserLabelRows still
// fails here.
func TestUserLabelIsALabelRancherWrites(t *testing.T) {
	t.Parallel()
	recorded := recordedTokenLabels(t)
	require.NotEmpty(t, recorded, "no recorded token object was found")
	for _, k := range All() {
		if k.UserLabel == "" {
			continue
		}
		apiVersion := k.GVR.Group + "/" + k.GVR.Version
		if k.GVR.Version == "" {
			apiVersion = k.GVR.Group + "/v1"
		}
		assert.True(t, recorded[apiVersion][k.UserLabel],
			"the %s row has the UserLabel %q, which no recorded %s token carries (%v)", k.Key, k.UserLabel, apiVersion, recorded[apiVersion])
	}
}
