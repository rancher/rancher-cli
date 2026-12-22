package testrancher

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	extTokenPath = "/k8s/clusters/local/apis/ext.cattle.io/v1/tokens"
	cliAgent     = "cli.rancher.io/dev (darwin/arm64)"
)

// privateFacade is a Facade that records its unbound token deletes into a
// list of its own. A test never leaves an entry in the package-level list
// that the package's TestMain fails on.
func privateFacade(t *testing.T, opts Options) (*Facade, *unboundDeletes) {
	t.Helper()
	opts.SeedToken = "seed:secret"
	f := New(opts)
	list := &unboundDeletes{}
	f.unbound = list
	return f, list
}

// extToken adds an ext token of owner to f and returns its record.
func extToken(f *Facade, owner string) *record {
	rec := f.newToken("", 0)
	f.mu.Lock()
	rec.kind, rec.userID = "ext", owner
	f.mu.Unlock()
	return rec
}

func serve(f *Facade, method, target, bearer, agent, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Content-Type", "application/json")
	if agent != "" {
		req.Header.Set("User-Agent", agent)
	}
	rec := httptest.NewRecorder()
	f.ServeHTTP(rec, req)
	return rec
}

// TestFacadeRecordsATokenDeleteThatCarriesNoPrecondition asserts the decision
// of the unbound-delete rule: a DELETE of a token that is not a dry run, comes
// from the CLI (its User-Agent starts with the product token), uses a bearer
// that is not the token's own and carries neither a uid nor a resourceVersion
// is recorded, and every other request is not. Dropping a condition of the
// rule fails the row that has it.
func TestFacadeRecordsATokenDeleteThatCarriesNoPrecondition(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		agent    string
		own      bool
		body     func(uid string) string
		recorded bool
	}{
		{"the CLI, another bearer, no body", cliAgent, false, func(string) string { return "" }, true},
		{"the CLI, another bearer, a body without a precondition", cliAgent, false, func(string) string { return `{"propagationPolicy":"Background"}` }, true},
		{"Go's client, another bearer, no body", "Go-http-client/1.1", false, func(string) string { return "" }, false},
		{"no agent, another bearer, no body", "", false, func(string) string { return "" }, false},
		{"kubectl, another bearer, no body", "kubectl/v1.37.0 (darwin/arm64) kubernetes/abc", false, func(string) string { return "" }, false},
		{"the CLI, another bearer, a uid", cliAgent, false, func(uid string) string { return `{"preconditions":{"uid":"` + uid + `"}}` }, false},
		{"the CLI, another bearer, a resourceVersion", cliAgent, false, func(string) string { return `{"preconditions":{"resourceVersion":"1"}}` }, false},
		{"the CLI, another bearer, a dry run", cliAgent, false, func(string) string { return `{"dryRun":["All"]}` }, false},
		{"the CLI, the token's own bearer, no body", cliAgent, true, func(string) string { return "" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, list := privateFacade(t, Options{})
			victim := extToken(f, "user-a")
			bearer := "seed:secret"
			if tc.own {
				bearer = victim.bearer()
			}
			serve(f, http.MethodDelete, extTokenPath+"/"+victim.name, bearer, tc.agent, tc.body(victim.uid))
			got := list.list()
			if !tc.recorded {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, extTokenPath+"/"+victim.name, got[0].path)
			assert.Equal(t, "seed:secret", got[0].bearer)
		})
	}
}

// TestFacadeRecordsNoUnboundTokenDeleteWithTheExplicitOption asserts a Facade
// built with Options.TokenDeletesWithoutUID records no unbound delete.
// Ignoring the option fails it.
func TestFacadeRecordsNoUnboundTokenDeleteWithTheExplicitOption(t *testing.T) {
	t.Parallel()
	f, list := privateFacade(t, Options{TokenDeletesWithoutUID: "the test deletes a token without a uid on purpose"})
	victim := extToken(f, "user-a")
	serve(f, http.MethodDelete, extTokenPath+"/"+victim.name, "seed:secret", cliAgent, "")
	assert.Empty(t, list.list())
}

// TestFailOnUnboundDeletesReportsTheEntries asserts the function that turns
// a list of unbound deletes into the exit code of a TestMain: an empty list
// returns the code it was given, a list with an entry returns 1 and writes
// the entry.
func TestFailOnUnboundDeletesReportsTheEntries(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	assert.Equal(t, 0, failOnUnboundDeletes(0, nil, &out))
	assert.Equal(t, 3, failOnUnboundDeletes(3, nil, &out), "an empty list keeps the code")
	assert.Empty(t, out.String())
	entry := unboundDelete{kind: "ext", name: "t-1", path: extTokenPath + "/t-1", bearer: "seed:secret"}
	assert.Equal(t, 1, failOnUnboundDeletes(0, []unboundDelete{entry}, &out))
	assert.Contains(t, out.String(), "DELETE "+extTokenPath+"/t-1")
}

// TestFailOnWritesWithoutFieldManagerReadsTheUnboundDeletes asserts the
// function every TestMain calls also reports the package-level list of
// unbound token deletes: with an entry in it the code is 1 and the entry is
// written. It swaps the package variable and is not parallel.
func TestFailOnWritesWithoutFieldManagerReadsTheUnboundDeletes(t *testing.T) {
	saved := packageUnboundDeletes
	t.Cleanup(func() { packageUnboundDeletes = saved })
	packageUnboundDeletes = &unboundDeletes{}
	var out bytes.Buffer
	require.Equal(t, 0, FailOnWritesWithoutFieldManager(0, &out), "an empty list keeps the code")
	packageUnboundDeletes.add(unboundDelete{kind: "ext", name: "t-2", path: extTokenPath + "/t-2", bearer: "seed:secret"})
	assert.Equal(t, 1, FailOnWritesWithoutFieldManager(0, &out), "an unbound token delete in the package list must fail the test binary")
	assert.Contains(t, out.String(), "DELETE "+extTokenPath+"/t-2")
}

// TestFacadeRespondsToATokenDeleteWithAWrongUID asserts the uid precondition of
// a token DELETE: a uid that differs from the token's gets a 409 with a
// Status body and deletes nothing; with Options.UIDMismatchAnswers500 it
// gets a 500 InternalError with the text of the Rancher versions that wrap
// the conflict; the token's own uid deletes it. Dropping the check fails it.
func TestFacadeRespondsToATokenDeleteWithAWrongUID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		opts       Options
		wantStatus int
		wantReason string
		wantText   string
	}{
		{"a conflict", Options{}, http.StatusConflict, "Conflict", "the object has been modified; please apply your changes to the latest version and try again"},
		{"a wrapped conflict", Options{UIDMismatchAnswers500: true}, http.StatusInternalServerError, "InternalError", "Precondition failed: UID in precondition: other-uid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _ := privateFacade(t, tc.opts)
			victim := extToken(f, "user-a")
			body := `{"preconditions":{"uid":"other-uid"}}`
			resp := serve(f, http.MethodDelete, extTokenPath+"/"+victim.name, "seed:secret", cliAgent, body)
			assert.Equal(t, tc.wantStatus, resp.Code, "a token delete whose uid differs from the token's must be refused")
			var status struct {
				Kind    string `json:"kind"`
				Reason  string `json:"reason"`
				Message string `json:"message"`
			}
			require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &status))
			assert.Equal(t, "Status", status.Kind)
			assert.Equal(t, tc.wantReason, status.Reason)
			assert.Contains(t, status.Message, tc.wantText)
			assert.Equal(t, 1, f.TokenCount(), "the token stays")

			body = `{"preconditions":{"uid":"` + victim.uid + `"}}`
			resp = serve(f, http.MethodDelete, extTokenPath+"/"+victim.name, "seed:secret", cliAgent, body)
			assert.Equal(t, http.StatusOK, resp.Code)
			assert.Equal(t, 0, f.TokenCount(), "the token's own uid deletes it")
		})
	}
}

// TestFacadeHidesATokenOfAnotherUserFromAGetByName asserts a GET of a token
// by name gets a 404 with a Status body for the bearer of another user who is
// not an administrator, as a delete does, and 200 to the owner and to an
// administrator.
func TestFacadeHidesATokenOfAnotherUserFromAGetByName(t *testing.T) {
	t.Parallel()
	f, _ := privateFacade(t, Options{})
	victim := extToken(f, "user-a")
	other := extToken(f, "user-b")
	for _, tc := range []struct {
		name   string
		bearer string
		want   int
	}{
		{"the owner", victim.bearer(), http.StatusOK},
		{"an administrator", "seed:secret", http.StatusOK},
		{"another user", other.bearer(), http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := serve(f, http.MethodGet, extTokenPath+"/"+victim.name, tc.bearer, cliAgent, "")
			assert.Equal(t, tc.want, resp.Code)
			if tc.want == http.StatusNotFound {
				var status struct {
					Kind string `json:"kind"`
				}
				require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &status))
				assert.Equal(t, "Status", status.Kind)
			}
		})
	}
}

// TestFacadeReplaceTokenReusesTheName asserts ReplaceToken leaves a token of
// the same name and owner with a new uid and a new bearer: the new bearer
// authenticates and the old one does not.
func TestFacadeReplaceTokenReusesTheName(t *testing.T) {
	t.Parallel()
	f, _ := privateFacade(t, Options{})
	victim := extToken(f, "user-a")
	oldBearer, oldUID := victim.bearer(), victim.uid
	newBearer := f.ReplaceToken(victim.name)
	require.NotEmpty(t, newBearer)
	assert.NotEqual(t, oldBearer, newBearer)
	owner, ok := f.BearerOwner(newBearer)
	assert.True(t, ok)
	assert.Equal(t, "user-a", owner)
	_, ok = f.BearerOwner(oldBearer)
	assert.False(t, ok, "the old bearer no longer authenticates")
	f.mu.Lock()
	replaced := f.tokens[victim.name]
	f.mu.Unlock()
	assert.NotEqual(t, oldUID, replaced.uid)
	assert.Empty(t, f.ReplaceToken("no-such-token"), "no token of that name: nothing replaced")
}
