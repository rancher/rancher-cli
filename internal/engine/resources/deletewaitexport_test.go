package resources

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDeleteWaitFlagsReadLikeTheGeneratedDeletes asserts that the exported wait
// flags of a delete that is not generated from a kind are the generated
// delete's flags for the clause that says when the delete is done.
func TestDeleteWaitFlagsReadLikeTheGeneratedDeletes(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "pod")
	assert.Equal(t, deleteWaitFlags(k), DeleteWaitFlags("the pod is gone"))
	flags := DeleteWaitFlags("every object that it deleted is gone")
	require.Len(t, flags, 2)
	assert.Equal(t, "wait until every object that it deleted is gone before returning (default true; --wait=false returns once the server accepts the request)", flags[0].Desc)
}

// TestDeleteWaitReportsWhatParseDeleteWaitRead asserts the accessors of a
// DeleteWait: on with the default time limit, with --timeout as given, and off.
func TestDeleteWaitReportsWhatParseDeleteWaitRead(t *testing.T) {
	t.Parallel()
	w, err := ParseDeleteWait(input{})
	require.NoError(t, err)
	assert.True(t, w.On())
	assert.Equal(t, 5*time.Minute, w.Timeout())
	assert.Equal(t, "5m", w.TimeoutText())

	w, err = ParseDeleteWait(input{s: map[string]string{"timeout": "90s"}})
	require.NoError(t, err)
	assert.True(t, w.On())
	assert.Equal(t, 90*time.Second, w.Timeout())
	assert.Equal(t, "90s", w.TimeoutText())

	w, err = ParseDeleteWait(input{b: map[string]bool{"wait": false}, isSet: map[string]bool{"wait": true}})
	require.NoError(t, err)
	assert.False(t, w.On())
	assert.Zero(t, w.Timeout())
}

// TestWaitDeletedWaitsForTheObjectItIsGiven asserts that WaitDeleted returns
// true once the server responds NOT_FOUND for the object, and an error that
// says the deletion was requested at the time limit.
func TestWaitDeletedWaitsForTheObjectItIsGiven(t *testing.T) {
	t.Parallel()
	k := mustKind(t, "pod")
	obj := objWithRV("web", "5")

	gone := &delClient{obj: obj}
	require.NoError(t, gone.Delete(t.Context(), k.GVR, "team-a", "web", "5", false))
	waited, warnings, err := WaitDeleted(t.Context(), gone, k, "team-a", "web", obj, "c-abc", time.Now().Add(time.Minute), "1m")
	require.NoError(t, err)
	assert.True(t, waited)
	assert.Empty(t, warnings)

	stays := &delClient{obj: obj}
	_, _, err = WaitDeleted(t.Context(), stays, k, "team-a", "web", obj, "c-abc", time.Now().Add(50*time.Millisecond), "50ms")
	require.ErrorContains(t, err, "timed out after 50ms waiting for pod web to be deleted; the deletion was requested")
}
