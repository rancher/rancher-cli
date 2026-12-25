package cli

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
)

// lostWrite is the error the action, node action and cloud credential
// clients give for a write whose response is lost: a connection that failed
// after the whole request was written, or a 500 with no body.
type lostWrite struct {
	name string
	err  func(method string) error
}

var lostWrites = []lostWrite{
	{"a connection lost after the request was written", func(string) error { return &engine.ActionOutcomeUnknown{Err: io.ErrUnexpectedEOF} }},
	{"a 500 with no body", func(method string) error {
		return &engine.ActionOutcomeUnknown{Err: clierr.ResponseError(method, http.StatusInternalServerError, nil)}
	}},
}

// lostActions is the action client factory whose every action returns the
// error of a lost response, and counts the requests.
type lostActions struct {
	lost  lostWrite
	count *atomic.Int32
}

func (l lostActions) Action() (engine.ActionClient, error) { return lostActionClient(l), nil }

type lostActionClient lostActions

func (l lostActionClient) PostAction(context.Context, string, []byte) ([]byte, error) {
	l.count.Add(1)
	return nil, l.lost.err(http.MethodPost)
}

// lostNodeActions is the node action client factory whose reads go to the
// row's own client and whose every action returns the error of a lost
// response, and counts the actions.
type lostNodeActions struct {
	inner engine.NodeActionClientFactory
	lost  lostWrite
	count *atomic.Int32
}

func (l lostNodeActions) NodeActions() (engine.NodeActionClient, error) {
	c, err := l.inner.NodeActions()
	if err != nil {
		return nil, err
	}
	return lostNodeActionClient{NodeActionClient: c, lost: l.lost, count: l.count}, nil
}

type lostNodeActionClient struct {
	engine.NodeActionClient
	lost  lostWrite
	count *atomic.Int32
}

func (l lostNodeActionClient) PostNodeAction(context.Context, string, string, engine.NodeAction, []byte) error {
	l.count.Add(1)
	return l.lost.err(http.MethodPost)
}

// lostCloudCredentials is the cloud credential client factory whose every
// request returns the error of a lost response, and counts the requests.
type lostCloudCredentials struct {
	lost  lostWrite
	count *atomic.Int32
}

func (l lostCloudCredentials) CloudCredentials() (engine.CloudCredentialClient, error) {
	return lostCloudCredentialClient(l), nil
}

type lostCloudCredentialClient lostCloudCredentials

func (l lostCloudCredentialClient) Create(context.Context, engine.CloudCredentialBody) (string, error) {
	l.count.Add(1)
	return "", l.lost.err(http.MethodPost)
}

func (l lostCloudCredentialClient) Update(context.Context, string, engine.CloudCredentialBody) error {
	l.count.Add(1)
	return l.lost.err(http.MethodPut)
}

func (l lostCloudCredentialClient) Delete(context.Context, string) error {
	l.count.Add(1)
	return l.lost.err(http.MethodDelete)
}

// lostNormanClusters is the Norman cluster client factory whose every update
// returns the error of a lost response, and counts the updates.
type lostNormanClusters struct {
	lost  lostWrite
	count *atomic.Int32
}

func (l lostNormanClusters) NormanClusters() (engine.NormanClusterClient, error) {
	return lostNormanClusterClient(l), nil
}

type lostNormanClusterClient lostNormanClusters

func (l lostNormanClusterClient) UpdateCluster(context.Context, string, engine.NormanClusterBody) error {
	l.count.Add(1)
	return l.lost.err(http.MethodPut)
}

// TestEveryWriteThroughARancherActionOrNormanSetsOutcomeUnknown asserts that a
// lost response to a write through a Rancher action or Norman gives an error
// with OutcomeUnknown set. It runs every result-scrub row of a command whose
// preview comes from server reads (serverReadsCommands and serverReadsRows)
// with --apply, with the write client replaced by one whose write returns the
// error of a lost response. Each run must end after one write in GENERIC, not
// retryable in the JSON of the error, with the message of an unknown result
// and a rancher command as its hint. Every command and row of the two lists
// must have a row that runs.
func TestEveryWriteThroughARancherActionOrNormanSetsOutcomeUnknown(t *testing.T) {
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	entries := map[string]entry{}
	for _, e := range buildEntries() {
		entries[e.make(runDeps{}).Describe().Name] = e
	}
	ran := map[string]bool{}
	for _, row := range scrubRows() {
		if row.dryRun || row.refused != "" || row.deps == nil {
			continue
		}
		if !slices.Contains(serverReadsCommands, row.command) && !slices.Contains(serverReadsRows, row.name()) {
			continue
		}
		for _, lost := range lostWrites {
			t.Run(row.name()+" "+lost.name, func(t *testing.T) {
				var count atomic.Int32
				r := row
				deps := row.deps
				r.deps = func(t *testing.T, f *scrubFake, ps *plantSet) runDeps {
					t.Helper()
					d := deps(t, f, ps)
					if d.actions != nil {
						d.actions = lostActions{lost: lost, count: &count}
					}
					if d.nodeActions != nil {
						d.nodeActions = lostNodeActions{inner: d.nodeActions, lost: lost, count: &count}
					}
					if d.cloudCreds != nil {
						d.cloudCreds = lostCloudCredentials{lost: lost, count: &count}
					}
					if d.normanClusters != nil {
						d.normanClusters = lostNormanClusters{lost: lost, count: &count}
					}
					return d
				}
				run := runScrubRow(t, wr.reg, entries, r, "json", 1)
				require.NotNil(t, run.ce, "%s: the run ends in an error", r.name())
				assert.Equal(t, int32(1), count.Load(), "%s: one write, never sent again", r.name())
				assert.Equal(t, clierr.CodeGeneric, run.ce.Code)
				assert.True(t, run.ce.OutcomeUnknown, "%s: %s", r.name(), run.ce.Message)
				assert.Contains(t, run.ce.Message, "was sent, but whether the server applied the change is unknown")
				assert.Contains(t, run.ce.Hint, clierr.Rancher, "%s: the hint is the command to run first", r.name())
				raw, err := json.Marshal(run.ce)
				require.NoError(t, err)
				var got lostResponseError
				require.NoError(t, json.Unmarshal(raw, &got))
				assert.True(t, got.OutcomeUnknown, "%s: the JSON of the error", r.name())
				assert.False(t, got.Retryable, "%s: the JSON of the error", r.name())
				ran[r.command] = true
				ran[r.name()] = true
			})
		}
	}
	for _, c := range serverReadsCommands {
		assert.True(t, ran[c], "%s writes through a Rancher action or Norman and no row ran it", c)
	}
	for _, name := range serverReadsRows {
		assert.True(t, ran[name], "%s writes through a Rancher action and no row ran it", name)
	}
}
