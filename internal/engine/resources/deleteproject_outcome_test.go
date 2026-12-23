package resources

import (
	"errors"
	"io"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/remedytest"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lostDeleteOf is the error the cluster client returns for the delete of
// the object name of kind key when the request was sent and the response was
// lost: what sent names, ns its namespace and cluster the request's cluster.
func lostDeleteOf(key, sent, ns, name, cluster string) *clierr.Error {
	k, _ := kinds.Lookup(key)
	return clierr.UnknownOutcome("the request to delete "+sent+" "+clierr.ShellQuote(name),
		"the connection failed", io.EOF, kinds.ReadCommand(k, ns, name, cluster))
}

// TestDeleteProjectFlagNamespaceWhoseDeleteResultIsUnknown asserts that a
// namespace delete whose response was lost stops the run and keeps the
// project, lists the namespace as unknown with the delete's message, counts
// it neither as started nor as failed, and returns a GENERIC error with
// OutcomeUnknown whose message ends with the namespace's get command, which
// is also its hint.
func TestDeleteProjectFlagNamespaceWhoseDeleteResultIsUnknown(t *testing.T) {
	t.Parallel()
	f := newProjectFixture(t, member("apps", "1"), member("tools", "2"), member("zeta", "3"))
	lost := lostDeleteOf("namespace", "namespaces", "", "tools", "c-abc")
	f.down.deleteErr = func(_, name, _ string, dryRun bool) error {
		if !dryRun && name == "tools" {
			return lost
		}
		return nil
	}
	_, exec := f.mustPlan(t, f.memberNames()...)
	planned := len(f.log)
	_, err := exec(t.Context())
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	read := clierr.Rancher + " get namespace 'tools' --cluster 'c-abc'"
	assert.Equal(t, clierr.CodeGeneric, ce.Code)
	assert.True(t, ce.OutcomeUnknown)
	assert.False(t, ce.RetryableInOutput())
	assert.Equal(t, read, ce.Hint)
	assert.Equal(t, "delete project stopped: deletion started for 1 namespaces, 1 not attempted, and whether the server deleted namespace tools is unknown; the project was kept; once you know, list the namespaces that remain with the plain --dry-run, then preview the delete for them; to find out, read the namespace with: "+read, ce.Message)
	require.ErrorIs(t, err, io.EOF, "the delete's error stays the cause")
	assert.Equal(t, []safety.Object{
		{Kind: "namespace", Name: "apps", Outcome: "deletion started"},
		{Kind: "namespace", Name: "tools", Outcome: "unknown", Code: clierr.CodeGeneric, Message: lost.Message},
		{Kind: "namespace", Name: "zeta", Outcome: "not attempted"},
		{Kind: "project", Name: "p-1", Outcome: "not attempted"},
	}, detailsOf(t, err).Objects)
	assert.Equal(t, []string{"delete apps rv=1", "delete tools rv=2"}, f.log[planned:], "no further namespace and not the project")
	assert.Equal(t, []string{
		"namespaces:",
		"  unknown: tools (" + lost.Message + ")",
		"  deletion started: apps",
		"  not attempted: zeta",
		"projects:",
		"  not attempted: p-1",
	}, remedytest.DetailTexts(detailsOf(t, err).TextDetails()))
}

// TestDeleteProjectFlagProjectWhoseDeleteResultIsUnknown asserts that a
// project delete whose response was lost lists the project as unknown, not
// failed, and returns the delete's own error, with OutcomeUnknown and the
// project's get command.
func TestDeleteProjectFlagProjectWhoseDeleteResultIsUnknown(t *testing.T) {
	t.Parallel()
	f := newProjectFixture(t, member("apps", "1"))
	lost := lostDeleteOf("project", "projects.management.cattle.io", "c-abc", "p-1", "local")
	f.local.deleteErr = func(_, name, _ string, dryRun bool) error {
		if !dryRun && name == "p-1" {
			return lost
		}
		return nil
	}
	_, exec := f.mustPlan(t, f.memberNames()...)
	_, err := exec(t.Context())
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok)
	assert.True(t, ce.OutcomeUnknown)
	assert.Equal(t, lost.Message, ce.Message)
	assert.Equal(t, lost.Hint, ce.Hint)
	assert.Equal(t, map[string]string{"namespace/apps": "deleted", "project/p-1": "unknown"}, objectsByName(detailsOf(t, err).Objects))
}

// TestDeleteProjectFlagNamespaceWhoseUnknownResultNamesItsOwnRead asserts
// that the get command of a namespace whose delete result is unknown is built
// from the namespace and the cluster, not taken from the delete's error: a
// delete error with no command still gives the get as the hint and at the end
// of the message, and a namespace name no shell reads as written leaves the
// command out, with no hint.
func TestDeleteProjectFlagNamespaceWhoseUnknownResultNamesItsOwnRead(t *testing.T) {
	t.Parallel()
	head := " is unknown; the project was kept; once you know, list the namespaces that remain with the plain --dry-run, then preview the delete for them; to find out, read the namespace"
	for _, tc := range []struct {
		name, namespace, hint, tail string
	}{
		{"a delete error with no command", "apps", clierr.Rancher + " get namespace 'apps' --cluster 'c-abc'", " with: " + clierr.Rancher + " get namespace 'apps' --cluster 'c-abc'"},
		{"a name no shell reads as written", "o'b", "", "; " + clierr.LeftOutNote},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newProjectFixture(t, member(tc.namespace, "1"))
			f.down.deleteErr = func(_, _, _ string, dryRun bool) error {
				if !dryRun {
					return clierr.UnknownOutcome("the request to delete namespaces", "the connection failed", io.EOF, clierr.Command{})
				}
				return nil
			}
			_, exec := f.mustPlan(t, f.memberNames()...)
			_, err := exec(t.Context())
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok)
			assert.True(t, ce.OutcomeUnknown)
			assert.Equal(t, tc.hint, ce.Hint)
			assert.Equal(t, "delete project stopped: deletion started for 0 namespaces, 0 not attempted, and whether the server deleted namespace "+tc.namespace+head+tc.tail, ce.Message)
		})
	}
}
