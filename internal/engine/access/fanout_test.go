package access

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// TestRunFanOutDerivesSourceAndHonoursTerminalOutcomes asserts the member
// policy: degradable failures become issues, a terminal outcome aborts
// with its error, and the result source is derived from member sources.
func TestRunFanOutDerivesSourceAndHonoursTerminalOutcomes(t *testing.T) {
	t.Parallel()
	answers := map[string]reviewResult{
		"a": {kind: outcomeAnswer},
		"b": {kind: outcomeDegradable, err: clierr.Retryable(clierr.CodeGeneric, "503")},
	}
	members, terminal := runFanOut(t.Context(), []string{"a", "b"}, func(_ context.Context, k string) (string, reviewResult) {
		return k, answers[k]
	})
	require.Nil(t, terminal)
	require.Len(t, members, 2)
	assert.Equal(t, MemberAuthorizer, members[0].Source)
	assert.Equal(t, MemberRequest, members[1].Source)
	require.NotNil(t, members[1].Issue)
	assert.True(t, members[1].Issue.Retryable)
	assert.Equal(t, SourceMixed, deriveSource(members))

	_, terminal = runFanOut(t.Context(), []string{"a", "b"}, func(_ context.Context, k string) (string, reviewResult) {
		if k == "b" {
			return k, reviewResult{kind: outcomeTerminal, err: clierr.New(clierr.CodeRBAC, "cannot create resource")}
		}
		return k, reviewResult{kind: outcomeAnswer}
	})
	require.NotNil(t, terminal)
	assert.Equal(t, outcomeTerminal, terminal.Kind)
	assert.Equal(t, clierr.CodeRBAC, terminal.Err.Code)
}

// TestRunFanOutMidRunClusterAccessLossIsTerminal asserts a member's
// cluster-access refusal after a successful preflight aborts the fan-out and keeps
// its own kind, so no caller can mistake it for a refused review.
func TestRunFanOutMidRunClusterAccessLossIsTerminal(t *testing.T) {
	t.Parallel()
	_, terminal := runFanOut(t.Context(), []string{"a", "b"}, func(_ context.Context, k string) (string, reviewResult) {
		if k == "b" {
			return k, reviewResult{kind: outcomeNoClusterAccess, resp: http403(""), err: clierr.New(clierr.CodeRBAC, "")}
		}
		return k, reviewResult{kind: outcomeAnswer}
	})
	require.NotNil(t, terminal)
	assert.Equal(t, outcomeNoClusterAccess, terminal.Kind)
	assert.Equal(t, 403, terminal.Status)
	assert.Equal(t, clierr.CodeRBAC, terminal.Err.Code)
	require.ErrorContains(t, terminal, "cluster access changed during the run")
}

// TestRunFanOutTimeLimitIsTerminal asserts a time limit that ran out is an
// error carrying the evaluated count, never a rollup.
func TestRunFanOutTimeLimitIsTerminal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := fanOutContext(t.Context(), fanOutBudget, "")
		defer cancel()
		start := time.Now()
		_, terminal := runFanOut(ctx, []string{"a", "b", "c"}, func(ctx context.Context, k string) (string, reviewResult) {
			select {
			case <-ctx.Done():
				return k, reviewResult{kind: outcomeTerminal, err: clierr.New(clierr.CodeGeneric, ctx.Err().Error())}
			case <-time.After(fanOutBudget + time.Second):
				return k, reviewResult{kind: outcomeAnswer}
			}
		})
		require.NotNil(t, terminal)
		assert.Equal(t, outcomeTerminal, terminal.Kind)
		assert.Equal(t, 0, terminal.Status)
		assert.Equal(t, fanOutBudget, time.Since(start), "the default time limit elapsed on the fake clock")
		require.ErrorContains(t, terminal, fmt.Sprintf("the time limit of %s ran out during the reviews; evaluated 0 of 3; raise --timeout", fanOutBudget))
	})
}

// TestRunFanOutTerminalAbandonsQueuedMembers asserts that after a terminal
// member no queued member is launched, even with a dead context.
func TestRunFanOutTerminalAbandonsQueuedMembers(t *testing.T) {
	old := fanOutLimit
	fanOutLimit = 1
	t.Cleanup(func() { fanOutLimit = old })
	var calls atomic.Int32
	_, terminal := runFanOut(t.Context(), []string{"a", "b", "c"}, func(_ context.Context, k string) (string, reviewResult) {
		calls.Add(1)
		return k, reviewResult{kind: outcomeTerminal, err: clierr.New(clierr.CodeGeneric, "endpoint gone")}
	})
	require.NotNil(t, terminal)
	assert.Equal(t, int32(1), calls.Load(), "queued members are abandoned, never launched")
}

// TestRunFanOutNoMemberStartsAfterCancellation asserts, with two workers,
// that a member still queued when the first member turned terminal is
// never started. A rendezvous holds a inside fn until b has started, so b
// is provably in flight when a turns terminal; b then observes the
// cancellation, and the third key never reaches fn.
func TestRunFanOutNoMemberStartsAfterCancellation(t *testing.T) {
	old := fanOutLimit
	fanOutLimit = 2
	t.Cleanup(func() { fanOutLimit = old })
	var mu sync.Mutex
	started := map[string]bool{}
	bStarted := make(chan struct{})
	_, terminal := runFanOut(t.Context(), []string{"a", "b", "c"}, func(ctx context.Context, k string) (string, reviewResult) {
		mu.Lock()
		started[k] = true
		mu.Unlock()
		switch k {
		case "a":
			<-bStarted
			return k, reviewResult{kind: outcomeTerminal, err: clierr.New(clierr.CodeGeneric, "endpoint gone")}
		case "b":
			close(bStarted)
		}
		<-ctx.Done()
		return k, reviewResult{kind: outcomeTerminal, err: clierr.New(clierr.CodeGeneric, ctx.Err().Error())}
	})
	require.NotNil(t, terminal)
	require.ErrorContains(t, terminal, "endpoint gone")
	mu.Lock()
	defer mu.Unlock()
	assert.True(t, started["a"])
	assert.True(t, started["b"], "the second worker is in flight when the first turns terminal")
	assert.False(t, started["c"], "a queued member never starts after the cancellation")
}

// TestBudgetErrorNamesTheTimeLimitOnlyWhenItCancelled asserts the mapping.
func TestBudgetErrorNamesTheTimeLimitOnlyWhenItCancelled(t *testing.T) {
	old := fanOutBudget
	fanOutBudget = time.Millisecond
	t.Cleanup(func() { fanOutBudget = old })
	ctx, cancel := fanOutContext(t.Context(), fanOutBudget, "")
	defer cancel()
	<-ctx.Done()
	err := budgetError(ctx, ctx.Err(), "namespace discovery", reviewsNotStarted)
	require.ErrorContains(t, err, "the time limit of 1ms ran out during namespace discovery; the reviews had not started; raise --timeout")
	plain := clierr.New(clierr.CodeRBAC, "forbidden")
	assert.Same(t, plain, budgetError(t.Context(), plain, "namespace discovery", reviewsNotStarted))
}

// TestParseTimeout asserts --timeout is the call's time limit: empty is the
// default, a positive duration is taken as written, anything else is a
// VALIDATION error naming the flag.
func TestParseTimeout(t *testing.T) {
	t.Parallel()
	d, err := parseTimeout(fakeInput{})
	require.NoError(t, err)
	assert.Equal(t, fanOutBudget, d)
	d, err = parseTimeout(fakeInput{strs: map[string]string{flagTimeout: "2m"}})
	require.NoError(t, err)
	assert.Equal(t, 2*time.Minute, d)
	for raw, want := range map[string]string{
		"soon": `--timeout "soon" is not a valid duration, e.g. 2m`,
		"0":    `--timeout "0" must be a positive duration, e.g. 2m`,
		"-5s":  `--timeout "-5s" must be a positive duration, e.g. 2m`,
	} {
		_, err := parseTimeout(fakeInput{strs: map[string]string{flagTimeout: raw}})
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, raw)
		assert.Equal(t, clierr.CodeValidation, ce.Code, raw)
		require.ErrorContains(t, err, want)
	}
}

// TestFanOutContextNamesTheTimeLimitThatRanOut asserts the cause carried
// by an expired time limit context reports the limit the call was given,
// not the default, and the advice to ask in fewer namespaces when the
// command has one.
func TestFanOutContextNamesTheTimeLimitThatRanOut(t *testing.T) {
	t.Parallel()
	ctx, cancel := fanOutContext(t.Context(), 10*time.Millisecond, "ask in fewer namespaces with -n")
	defer cancel()
	<-ctx.Done()
	limit, exhausted := exhaustedBudget(ctx)
	assert.True(t, exhausted)
	assert.Equal(t, 10*time.Millisecond, limit.budget)
	require.ErrorContains(t, budgetError(ctx, ctx.Err(), "a stage", reviewsProgress(2, 5)),
		"the time limit of 10ms ran out during a stage; evaluated 2 of 5; raise --timeout, or ask in fewer namespaces with -n")
	plain, cancelPlain := context.WithCancel(t.Context())
	cancelPlain()
	_, exhausted = exhaustedBudget(plain)
	assert.False(t, exhausted, "a plain cancellation is not a time limit")
}

// TestChainIssueFromATimeLimitThatRanOutHasTheOneShape asserts the explain
// chain walker's time limit issue reads like every other time limit error
// in the package: the limit, the stage, the object read named when there is
// one, and the review already answered.
func TestChainIssueFromATimeLimitThatRanOutHasTheOneShape(t *testing.T) {
	t.Parallel()
	ctx, cancel := fanOutContext(t.Context(), 10*time.Millisecond, "")
	defer cancel()
	<-ctx.Done()
	w := &chainWalker{ctx: ctx}
	w.requestIssue(stageBindingRead, "ClusterRoleBindings", ctx.Err())
	require.Len(t, w.issues, 1)
	assert.Equal(t, "the time limit of 10ms ran out during the chain read of ClusterRoleBindings; every review was answered; raise --timeout", w.issues[0].Message)
	assert.Equal(t, stageBindingRead, w.issues[0].Stage)
	assert.True(t, w.issues[0].Retryable)
	assert.Equal(t, "the time limit of 10ms ran out during the chain walk; every review was answered; raise --timeout", w.issueOf(ctx.Err()).Message)
}
