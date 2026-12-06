package access

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// flagTimeout is the flag every access command takes to set its budget.
const flagTimeout = "timeout"

// fanOutLimit bounds concurrent reviews in every fan-out; fanOutBudget is
// the default budget for a whole call (target discovery, subject and
// group reads, reviews), not one request; --timeout replaces it per call.
// Both are variables so tests can shrink them.
var (
	fanOutLimit  = 5
	fanOutBudget = 60 * time.Second
)

// budgetExhausted is the cause the budget context carries once its
// deadline passes, naming the budget that ran out.
type budgetExhausted struct{ budget time.Duration }

func (e *budgetExhausted) Error() string {
	return "fan-out budget of " + e.budget.String() + " exhausted"
}

// exhaustedBudget reports the budget when it is what cancelled ctx.
func exhaustedBudget(ctx context.Context) (time.Duration, bool) {
	e, ok := errors.AsType[*budgetExhausted](context.Cause(ctx))
	if !ok {
		return 0, false
	}
	return e.budget, true
}

// timeoutFlag is the --timeout ArgSpec every access command carries.
func timeoutFlag() runtime.ArgSpec {
	return runtime.ArgSpec{Name: flagTimeout, Type: "string", Desc: "time limit for the whole command, e.g. 2m (default 60s)"}
}

// parseTimeout reads --timeout: empty is the default budget; anything
// else must be a positive duration, else a VALIDATION error.
func parseTimeout(in runtime.Input) (time.Duration, error) {
	return runtime.DurationFlag(in, flagTimeout, fanOutBudget, "2m")
}

// fanOutContext opens the one budget context for a call. It is created
// before target discovery and subject resolution, so a slow LIST or
// UserAttribute read spends the same budget the reviews do.
func fanOutContext(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	return fanOutDeadline(ctx, budget)
}

// fanOutDeadline ends the context of a command when its time limit runs
// out, with the budgetExhausted cause; a test replaces it to end the limit
// at a point of its choosing, without waiting on the clock.
var fanOutDeadline = func(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, budget, &budgetExhausted{budget})
}

// budgetError names the budget and the stage as the cause when the budget
// cancelled the stage; any other error passes through unchanged. Every
// exhaustion message in the package has this one shape: "fan-out budget of
// <budget> exhausted during <stage>", with the stage's progress appended
// when it has any.
func budgetError(ctx context.Context, err error, stage string) error {
	return budgetErrorWithProgress(ctx, err, stage, "")
}

// budgetErrorWithProgress is budgetError for a stage that had done part of
// its work when the budget ran out; progress reads like "evaluated 2 of 5".
func budgetErrorWithProgress(ctx context.Context, err error, stage, progress string) error {
	budget, exhausted := exhaustedBudget(ctx)
	if err == nil || !exhausted {
		return err
	}
	return clierr.New(clierr.CodeGeneric, budgetMessage(budget, stage, progress))
}

// budgetMessage is the one text of an exhausted budget.
func budgetMessage(budget time.Duration, stage, progress string) string {
	msg := fmt.Sprintf("fan-out budget of %s exhausted during %s", budget, stage)
	if progress != "" {
		msg += "; " + progress
	}
	return msg
}

// member is one fan-out row: a namespace for can --project and list, a
// candidate for who-can.
type member[T any] struct {
	Key    string
	Source MemberSource
	Issue  *Issue
	Value  T
}

// fanOutFailure is the outcome that aborted a fan-out; Kind and Status
// let a caller remap exactly one shape (see can.go) and nothing else.
// Ended is set when the parent context ended the fan-out (the time
// limit ran out or the run was cancelled). Evaluated is the number of
// members answered before the fan-out ended; it is set when Ended is
// and when the caller lost access to the cluster.
type fanOutFailure struct {
	Kind      ReviewOutcomeKind
	Status    int
	Err       *clierr.Error
	Ended     bool
	Evaluated int
}

func (f *fanOutFailure) Error() string { return f.Err.Error() }

// runFanOut evaluates fn for every key under the fan-out limit and budget
// and applies the review outcome matrix: a degradable outcome becomes the
// member's issue; the first terminal outcome (or budget exhaustion) aborts
// the whole fan-out and is returned with the evaluated count. Members come
// back in key order regardless of completion order.
func runFanOut[T any](parent context.Context, keys []string, fn func(ctx context.Context, key string) (T, reviewResult)) ([]member[T], *fanOutFailure) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	out := make([]member[T], len(keys))
	var mu sync.Mutex
	var terminal *fanOutFailure
	evaluated := 0
	// A fixed worker pool instead of errgroup.SetLimit: SetLimit's Go
	// blocks on its slot without watching the context, so a queued member
	// would still start after a terminal result freed the slot. Here a
	// worker re-checks the context after taking a key and before calling
	// fn, so nothing starts once a terminal member cancelled the run.
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(fanOutLimit, len(keys)) {
		wg.Go(func() {
			for {
				var i int
				select {
				case <-ctx.Done():
					return
				case idx, ok := <-next:
					if !ok {
						return
					}
					i = idx
				}
				if ctx.Err() != nil {
					return
				}
				val, r := fn(ctx, keys[i])
				mu.Lock()
				switch r.kind {
				case outcomeAnswer:
					out[i] = member[T]{Key: keys[i], Source: MemberAuthorizer, Value: val}
					evaluated++
				case outcomeDegradable:
					iss := issueFrom(r.err)
					out[i] = member[T]{Key: keys[i], Source: MemberRequest, Issue: &iss, Value: val}
				case outcomeNoClusterAccess:
					// The caller passed the preflight and lost access to the
					// cluster mid-run: terminal, never a row.
					if terminal == nil {
						terminal = &fanOutFailure{Kind: r.kind, Status: r.resp.Status,
							Err: clierr.New(clierr.CodeRBAC, clusterAccessChangedMessage(evaluated, len(keys))), Evaluated: evaluated}
					}
					mu.Unlock()
					cancel()
					return
				default:
					if terminal == nil {
						terminal = &fanOutFailure{Kind: r.kind, Status: r.resp.Status, Err: r.err}
					}
					mu.Unlock()
					cancel()
					return
				}
				mu.Unlock()
			}
		})
	}
feed:
	for i := range keys {
		select {
		case <-ctx.Done():
			break feed
		case next <- i:
		}
	}
	close(next)
	wg.Wait()
	// Budget or parent cancellation wins over whatever a member reported
	// while the context was already dead.
	if parent.Err() != nil {
		return nil, &fanOutFailure{Kind: outcomeTerminal, Err: clierr.New(clierr.CodeGeneric, endedMessage(parent, evaluated, len(keys))),
			Ended: true, Evaluated: evaluated}
	}
	if terminal != nil {
		return nil, terminal
	}
	return out, nil
}

// clusterAccessChangedMessage is the text of reviews that ended because
// the caller lost access to the cluster during the run, with how many of the
// total reviews were answered.
func clusterAccessChangedMessage(evaluated, total int) string {
	return fmt.Sprintf("cluster access changed during the run; evaluated %d of %d", evaluated, total)
}

// endedMessage is the text of reviews the parent context ended: the
// budget message when the budget ran out, else "cancelled", with how many
// of the total reviews were answered.
func endedMessage(parent context.Context, evaluated, total int) string {
	progress := fmt.Sprintf("evaluated %d of %d", evaluated, total)
	if budget, exhausted := exhaustedBudget(parent); exhausted {
		return budgetMessage(budget, "the reviews", progress)
	}
	return "cancelled; " + progress
}

// deriveSource applies the rollup rule: no members -> scopeDiscovery; one
// source shared by all -> that source; otherwise mixed.
func deriveSource[T any](members []member[T]) ResultSource {
	if len(members) == 0 {
		return SourceScopeDiscovery
	}
	first := members[0].Source
	for _, m := range members[1:] {
		if m.Source != first {
			return SourceMixed
		}
	}
	return ResultSource(first)
}
