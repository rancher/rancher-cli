package token

import (
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// getCounter counts the GET requests the facade sees for one token path. A
// test uses it to assert how many reads by name a path sent.
type getCounter struct {
	mu   sync.Mutex
	gets []string
}

func (c *getCounter) hook(r *http.Request) {
	if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, ExtTokensPath+"/") {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gets = append(c.gets, r.URL.Path)
}

func (c *getCounter) count(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, p := range c.gets {
		if p == ExtTokensPath+"/"+name {
			n++
		}
	}
	return n
}

// failedReads is a handler in front of a facade that responds with 500 to
// every read of an ext token by name and passes every other request on. A test
// uses it to make the read that follows a refused delete decide nothing.
type failedReads struct {
	mu sync.Mutex
	n  int
}

func (r *failedReads) front(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, ExtTokensPath+"/") {
			r.mu.Lock()
			r.n++
			r.mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, req)
	})
}

func (r *failedReads) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n
}

// deletesOf returns the DELETE requests the facade recorded for name.
func deletesOf(f *testrancher.Facade, name string) []testrancher.DeleteRecord {
	var out []testrancher.DeleteRecord
	for _, d := range f.DeleteRequests() {
		if d.Name == name {
			out = append(out, d)
		}
	}
	return out
}

// TestRetireDeletesARecordWithItsUIDAndKeepsATokenThatReusedTheName asserts
// the retirement pass sends the recorded uid with the new login's bearer. A
// token that now has the name is refused; the read that follows shows
// a different uid, the record is dropped and the reused token still
// authenticates.
func TestRetireDeletesARecordWithItsUIDAndKeepsATokenThatReusedTheName(t *testing.T) {
	gets := &getCounter{}
	x := newRetireFixture(t, testrancher.Options{RequestHook: gets.hook})
	old, fresh := x.credAs(t, "a"), x.credAs(t, "a")
	recorded := record(old, "2026-09-02T00:00:00Z")
	require.NotEmpty(t, recorded.Ref.UID, "the create response carries the uid")
	reused := x.f.ReplaceToken(old.Ref.Name)
	x.seedRecords(t, []config.SupersededToken{recorded})

	rep := RetireSuperseded(t.Context(), config.ReadStrict, x.dir, retireEntry, x.url, fresh, x.records(t))
	assert.Equal(t, []TokenRef{recorded.Ref}, rep.Retired)
	assert.Empty(t, rep.Failed)
	assert.Empty(t, rep.Kept)
	require.Len(t, rep.Warnings, 1)
	assert.Contains(t, rep.Warnings[0], "now has a different uid")
	deletes := deletesOf(x.f, old.Ref.Name)
	require.Len(t, deletes, 1)
	assert.Equal(t, recorded.Ref.UID, deletes[0].UID, "the delete carries the recorded uid")
	assert.Equal(t, fresh.Token, deletes[0].Bearer)
	assert.Equal(t, 1, gets.count(old.Ref.Name), "one read decides the refusal")
	owner, ok := x.f.BearerOwner(reused)
	assert.True(t, ok, "the token that reused the name still authenticates")
	assert.Equal(t, "user-a", owner)
	assert.Empty(t, x.records(t))
}

// TestRetireReadsARecordWithNoUIDAndNeverDeletesIt asserts an ext record that
// an earlier version wrote, with no uid, gets one read by name and no
// DELETE: a token that exists keeps the record with one warning and no
// LastAttempt, and a token the server does not have drops it.
func TestRetireReadsARecordWithNoUIDAndNeverDeletesIt(t *testing.T) {
	gets := &getCounter{}
	x := newRetireFixture(t, testrancher.Options{RequestHook: gets.hook})
	old, fresh := x.credAs(t, "a"), x.credAs(t, "a")
	noUID := record(old, "2026-09-02T00:00:00Z")
	noUID.Ref.UID = ""
	gone := config.SupersededToken{Ref: TokenRef{Kind: TokenKindExt, Name: "token-gone"}, UserID: "user-a", SupersededAt: "2026-09-01T00:00:00Z"}
	x.seedRecords(t, []config.SupersededToken{gone, noUID})

	rep := RetireSuperseded(t.Context(), config.ReadStrict, x.dir, retireEntry, x.url, fresh, x.records(t))
	assert.Equal(t, []TokenRef{gone.Ref}, rep.Retired, "a token the server does not have is dropped")
	require.Len(t, rep.Kept, 1, "a record with no uid is kept, neither deleted nor dropped")
	assert.Equal(t, noUID.Ref, rep.Kept[0].Ref)
	assert.Empty(t, rep.Failed, "nothing was attempted")
	require.Len(t, rep.Warnings, 2, "one for the dropped record and one for the kept one")
	assert.Contains(t, rep.Warnings[1], "its uid was not recorded")
	for _, d := range x.f.DeleteRequests() {
		assert.Equal(t, testrancher.RouteLogout, d.Route, "only the logouts of the acquisitions; no DELETE for a record with no uid")
	}
	assert.Equal(t, 1, gets.count(old.Ref.Name))
	assert.Equal(t, 1, gets.count("token-gone"))
	kept := x.records(t)
	require.Len(t, kept, 1)
	assert.Nil(t, kept[0].LastAttempt, "no attempt is stamped")
	_, alive := x.f.TokenOwner(old.Ref.Name)
	assert.True(t, alive)
}

// TestRetireReadsAfterARefusedDeleteAndKeepsTheUID asserts a delete the
// server refused with a status is followed by one read by name: the same uid
// keeps the record as failed with LastAttempt and the uid. The next login
// sends the same delete again.
func TestRetireReadsAfterARefusedDeleteAndKeepsTheUID(t *testing.T) {
	gets := &getCounter{}
	x := newRetireFixture(t, testrancher.Options{RequestHook: gets.hook})
	old, fresh := x.credAs(t, "a"), x.credAs(t, "a")
	recorded := record(old, "2026-09-02T00:00:00Z")
	x.f.SetDeleteMode(old.Ref.Name, "fail")
	x.seedRecords(t, []config.SupersededToken{recorded})

	rep := RetireSuperseded(t.Context(), config.ReadStrict, x.dir, retireEntry, x.url, fresh, x.records(t))
	assert.Equal(t, []TokenRef{recorded.Ref}, rep.Failed)
	assert.Empty(t, rep.Retired)
	require.Len(t, rep.Warnings, 1)
	assert.Contains(t, rep.Warnings[0], "the next login tries again")
	assert.Len(t, deletesOf(x.f, old.Ref.Name), 1)
	assert.Equal(t, 1, gets.count(old.Ref.Name))
	kept := x.records(t)
	require.Len(t, kept, 1)
	assert.Equal(t, recorded.Ref.UID, kept[0].Ref.UID, "the uid stays on the record")
	require.NotNil(t, kept[0].LastAttempt)
	assert.Equal(t, clierr.ResultFailed, kept[0].LastAttempt.Result)
}

// TestRetireKeepsTheRecordWhenTheReadAfterARefusedDeleteFails asserts a delete
// the server refused, followed by a read by name that fails, keeps the record
// with its uid and LastAttempt: one DELETE, one read, and the next login
// sends the same delete again.
func TestRetireKeepsTheRecordWhenTheReadAfterARefusedDeleteFails(t *testing.T) {
	reads := &failedReads{}
	x := newRetireFixtureBehind(t, testrancher.Options{}, reads.front)
	old, fresh := x.credAs(t, "a"), x.credAs(t, "a")
	recorded := record(old, "2026-09-02T00:00:00Z")
	x.f.SetDeleteMode(old.Ref.Name, "fail")
	x.seedRecords(t, []config.SupersededToken{recorded})

	rep := RetireSuperseded(t.Context(), config.ReadStrict, x.dir, retireEntry, x.url, fresh, x.records(t))
	assert.Equal(t, []TokenRef{recorded.Ref}, rep.Failed)
	assert.Empty(t, rep.Retired)
	require.Len(t, rep.Warnings, 1)
	assert.Contains(t, rep.Warnings[0], "the next login tries again")
	assert.Len(t, deletesOf(x.f, old.Ref.Name), 1)
	assert.Equal(t, 1, reads.count(), "one read after the refusal")
	kept := x.records(t)
	require.Len(t, kept, 1)
	assert.Equal(t, recorded.Ref.UID, kept[0].Ref.UID, "the uid stays on the record")
	require.NotNil(t, kept[0].LastAttempt)
}

// TestRetireDoesNotReadAfterADeleteThatGotNoStatus asserts a delete whose
// response was lost is kept as unknown with LastAttempt and the uid, after
// one DELETE and no read: the next login sends the same delete again.
func TestRetireDoesNotReadAfterADeleteThatGotNoStatus(t *testing.T) {
	gets := &getCounter{}
	x := newRetireFixture(t, testrancher.Options{RequestHook: gets.hook})
	old, fresh := x.credAs(t, "a"), x.credAs(t, "a")
	recorded := record(old, "2026-09-02T00:00:00Z")
	x.f.SetDeleteMode(old.Ref.Name, "lost")
	x.seedRecords(t, []config.SupersededToken{recorded})

	rep := RetireSuperseded(t.Context(), config.ReadStrict, x.dir, retireEntry, x.url, fresh, x.records(t))
	assert.Equal(t, []TokenRef{recorded.Ref}, rep.Failed)
	assert.Len(t, deletesOf(x.f, old.Ref.Name), 1)
	assert.Equal(t, 0, gets.count(old.Ref.Name), "no read after a delete with no status")
	kept := x.records(t)
	require.Len(t, kept, 1)
	assert.Equal(t, recorded.Ref.UID, kept[0].Ref.UID)
	require.NotNil(t, kept[0].LastAttempt)
	assert.Equal(t, clierr.ResultUnknown, kept[0].LastAttempt.Result)
}
