package token

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/testrancher"
)

// TestReimportedClusterRemedyText asserts the words of the remedy for a cluster
// with a new id, and that its one command writes the kubeconfig with a
// placeholder for the profile and one for the new id. In a config directory that
// no command can name, the text still says to download the kubeconfig.
func TestReimportedClusterRemedyText(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "if the cluster was deleted and imported again, it has a new id: download its kubeconfig from Rancher again; or write it from a profile with: rancher --profile <name> kubeconfig --cluster <id>",
		clierr.RemedyOpenersToWord(reimportedClusterRemedy()))
	assert.True(t, clierr.HasRemedy(reimportedClusterRemedy()))
	assert.Equal(t, "cluster not found; if the cluster was deleted and imported again, it has a new id: download its kubeconfig from Rancher again; "+runtime.UnprintableConfigDirNote,
		runtime.IO{RemedyDir: "/it's"}.ExpandText("cluster not found; "+reimportedClusterRemedy()))
}

// TestMissingClusterCreateErrorOnlyForA400OfACluster asserts that a create that
// Rancher answered with 400 gets the remedies when it was for a cluster, keeps
// every other field and its cause, and is classed as an error that a change in the
// kubeconfig fixes. A 400 for a token with no cluster, and any other status, are
// returned as they are.
func TestMissingClusterCreateErrorOnlyForA400OfACluster(t *testing.T) {
	t.Parallel()
	answered := func(status int) error {
		return clierr.ResponseError(http.MethodPost, status, []byte(`{"message":"cluster c-old not found"}`))
	}
	bad := clierr.From(answered(http.StatusBadRequest)).WithHint("a hint").WithDetails(clierr.LoginFailureDetails{Recovery: "r"}).WithWarnings("w")
	bad.OutcomeUnknown = true
	err := missingClusterCreateError(bad, "c-old")
	require.ErrorIs(t, err, bad)
	got := clierr.From(err)
	assert.Equal(t, bad.Message+"; "+correctCluster+"; "+reimportedClusterRemedy(), got.Message)
	assert.Equal(t, []any{bad.Code, bad.Hint, bad.Details, bad.Warnings(), true}, []any{got.Code, got.Hint, got.Details, got.Warnings(), got.OutcomeUnknown})
	assert.Equal(t, clierr.ClassFixInKubeconfig, PluginErrorClass(err))
	assert.Same(t, bad, missingClusterCreateError(bad, ""), "no cluster to correct")
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		other := answered(status)
		assert.Equal(t, other, missingClusterCreateError(other, "c-old"), "HTTP %d", status)
	}
}

// TestEveryPathForAMissingClusterGivesTheKubeconfigCommand asserts that a call
// for a cluster id that Rancher no longer has gives the command that writes the
// kubeconfig again, once, on each path that creates a cluster token: from a
// stored login, by a sign-in that is kept and by one that is not. It holds when
// the lookup before the create fails and when Rancher answers the create with
// 400. A create that Rancher answers with 403 has no such command.
func TestEveryPathForAMissingClusterGivesTheKubeconfigCommand(t *testing.T) {
	paths := []struct {
		name string
		err  func(t *testing.T, opts testrancher.Options, cluster string) error
	}{
		{"stored login", func(t *testing.T, opts testrancher.Options, cluster string) error {
			t.Helper()
			_, err := storedLoginFixture(t, opts, "user-e2e", clierr.ProvenanceDerived).getToken(t, cluster, "prod", localPrompter())
			return err
		}},
		{"stored kubectl login", func(t *testing.T, opts testrancher.Options, cluster string) error {
			t.Helper()
			x := storedLoginFixture(t, opts, "user-e2e", clierr.ProvenanceExecLogin)
			_, err := x.getToken(t, cluster, "exec-login-prod", localPrompter())
			return err
		}},
		{"sign-in that is kept", func(t *testing.T, opts testrancher.Options, cluster string) error {
			t.Helper()
			_, err := newPluginFixture(t, true, opts).getToken(t, cluster, "n", localPrompter())
			return err
		}},
		{"sign-in that is not kept", func(t *testing.T, opts testrancher.Options, cluster string) error {
			t.Helper()
			_, err := newPluginFixture(t, false, opts).getToken(t, cluster, "n", localPrompter())
			return err
		}},
	}
	answers := []struct {
		name, cluster string
		want          int
	}{
		{"the lookup finds no such cluster", "c-old", 1},
		{"the create answers 400", "c-gone", 1},
		{"the create answers 403", "c-denied", 0},
	}
	for _, path := range paths {
		for _, answer := range answers {
			t.Run(path.name+"/"+answer.name, func(t *testing.T) {
				err := path.err(t, testrancher.Options{ExtCreateClusterAccess: clusterAccess, ClusterVisibility: visibleClusters}, answer.cluster)
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "%v", err)
				text := ce.Message
				if d, ok := ce.Details.(clierr.LoginFailureDetails); ok {
					text += "\n" + d.Recovery
				}
				assert.Equal(t, answer.want, strings.Count(text, reimportedClusterRemedy()), text)
			})
		}
	}
}
