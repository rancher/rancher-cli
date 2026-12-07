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

// flagTimeout is the flag every access command takes to set its time limit.
const flagTimeout = "timeout"

// fanOutLimit bounds concurrent reviews in every fan-out; fanOutBudget is
// the default time limit for a whole call (target discovery, subject and
// group reads, reviews), not one request; --timeout replaces it per call.
// Both are variables so tests can shrink them.
var (
	fanOutLimit  = 5
	fanOutBudget = 60 * time.Second
)

// budgetExhausted is the cause the time limit's context carries once its
// deadline passes. budget is the limit that ran out. less is what the
// user can type to ask in fewer namespaces, and is empty when the command
// has nothing narrower to ask.
type budgetExhausted struct {
	budget time.Duration
	less   string
}

func (e *budgetExhausted) Error() string {
	return "the time limit of " + e.budget.String() + " ran out"
}

// message is the one text of a time limit that ran out: the limit, the
// stage it ended in, how many reviews were answered or that none had been
// asked (progress), and --timeout, with the advice to ask in fewer
// namespaces when there is one.
func (e *budgetExhausted) message(stage, progress string) string {
	msg := fmt.Sprintf("the time limit of %s ran out during %s; %s; raise --timeout", e.budget, stage, progress)
	if e.less != "" {
		msg += ", or " + e.less
	}
	return msg
}

// exhaustedBudget reports the time limit when it is what cancelled ctx.
func exhaustedBudget(ctx context.Context) (*budgetExhausted, bool) {
	return errors.AsType[*budgetExhausted](context.Cause(ctx))
}

// The progress texts of a time limit error. Every call of budgetError and
// of budgetExhausted.message outside this file names one of these; the
// forms stay in one place.
const (
	// reviewsNotStarted is the progress of a stage that ends before the
	// reviews of the question start.
	reviewsNotStarted = "the reviews had not started"
	// questionNotStarted is the progress of your identity review,
	// which is itself a review but not one of the question.
	questionNotStarted = "no review of the question had started"
	// clustersNotStarted is the progress of your identity review of
	// access clusters, whose reviews are of clusters.
	clustersNotStarted = "no review of a cluster had started"
	// projectsNotStarted is the progress of your identity review of
	// access projects, whose reviews are of clusters and namespaces.
	projectsNotStarted = "no review of a cluster or namespace had started"
	// reviewsAllAnswered is the progress of a stage that ends after the
	// last review was answered.
	reviewsAllAnswered = "every review was answered"
	// clusterNamespacesNotStarted is the progress of a stage of one
	// cluster that ends before the reviews of the cluster's namespaces.
	clusterNamespacesNotStarted = "the namespace reviews of the cluster had not started"
	// projectNamespacesNotStarted is the progress of the namespace reviews
	// of a project with no namespace on the cluster.
	projectNamespacesNotStarted = "the namespace reviews of the project had not started"
)

// reviewsProgress is the progress of reviews that were asked: how many were
// answered of how many; with no review to ask it is reviewsNotStarted.
func reviewsProgress(answered, total int) string {
	if total == 0 {
		return reviewsNotStarted
	}
	return fmt.Sprintf("evaluated %d of %d", answered, total)
}

// clusterProgress is the progress of the cluster probes: how many clusters
// answered of how many.
func clusterProgress(answered, total int) string {
	if total == 0 {
		return reviewsNotStarted
	}
	return fmt.Sprintf("evaluated %d of %d clusters", answered, total)
}

// projectNamespacesProgress is the progress of the namespace reviews of one
// project: how many namespaces answered of how many the project has on the
// cluster.
func projectNamespacesProgress(answered, total int) string {
	if total == 0 {
		return projectNamespacesNotStarted
	}
	return fmt.Sprintf("evaluated %d of %d namespaces of the project", answered, total)
}

// askLess is what the user can type to ask in fewer namespaces, for the
// commands that take -n and --project; empty when no selector was typed, or
// only -n.
func askLess(in runtime.Input) string {
	switch {
	case in.Bool(flagAllNamespaces):
		return "ask in fewer namespaces with -n or --project"
	case in.String(flagProject) != "":
		return "ask in fewer namespaces with -n"
	}
	return ""
}

// timeoutFlag is the --timeout ArgSpec every access command carries.
func timeoutFlag() runtime.ArgSpec {
	return runtime.ArgSpec{Name: flagTimeout, Type: "string", Desc: "time limit for the whole command, e.g. 2m (default 60s)"}
}

// parseTimeout reads --timeout: empty is the default time limit; anything
// else must be a positive duration, else a VALIDATION error.
func parseTimeout(in runtime.Input) (time.Duration, error) {
	return runtime.DurationFlag(in, flagTimeout, fanOutBudget, "2m")
}

// fanOutContext opens the one time limit context for a call. It is created
// before target discovery and subject resolution, so a slow LIST or
// UserAttribute read spends the same time the reviews do. less is what the
// user can type to ask in fewer namespaces (see budgetExhausted).
func fanOutContext(ctx context.Context, budget time.Duration, less string) (context.Context, context.CancelFunc) {
	return fanOutDeadline(ctx, budget, less)
}

// fanOutDeadline ends the context of a command when its time limit runs
// out, with the budgetExhausted cause; a test replaces it to end the limit
// at a point of its choosing, without waiting on the clock.
var fanOutDeadline = func(ctx context.Context, budget time.Duration, less string) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, budget, &budgetExhausted{budget: budget, less: less})
}

// budgetError names the time limit, the stage and the progress as the cause
// when the time limit cancelled the stage; any other error passes through
// unchanged. Every time limit message in the package has the one shape of
// budgetExhausted.message. The progress is required: a stage cannot end the
// command without saying how many reviews were answered of how many or that
// the reviews had not started.
func budgetError(ctx context.Context, err error, stage, progress string) error {
	e, exhausted := exhaustedBudget(ctx)
	if err == nil || !exhausted {
		return err
	}
	return clierr.New(clierr.CodeGeneric, e.message(stage, progress))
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

// runFanOut evaluates fn for every key under the fan-out limit and time limit
// and applies the review outcome matrix: a degradable outcome becomes the
// member's issue; the first terminal outcome (or the time limit running out) aborts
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
	// The time limit or the parent's cancellation wins over whatever a member reported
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
// time limit message when the time limit ran out, else "cancelled", with how
// many of the total reviews were answered.
func endedMessage(parent context.Context, evaluated, total int) string {
	progress := reviewsProgress(evaluated, total)
	if e, exhausted := exhaustedBudget(parent); exhausted {
		return e.message("the reviews", progress)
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
