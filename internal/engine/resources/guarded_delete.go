package resources

import (
	"context"

	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type guardedDeleteCmd struct {
	inner deleteCmd
	guard func(ctx context.Context, in runtime.Input) error
	// prePlan controls when the guard runs relative to the inner Plan.
	//
	// false (PostPlan, the default via NewGuardedDelete): the inner Plan
	// runs first - existence confirmed, resourceVersion captured, dry-run
	// admission preview completed - then the guard may refuse. A nonexistent
	// target fails NOT_FOUND before the guard fires. Tradeoff: a refused
	// delete still performed the harmless server-side dry-run.
	//
	// true (PrePlan, via NewGuardedDeletePrePlan): the guard runs before the
	// inner Plan's server-side dry-run. Required when the server itself would
	// refuse the dry-run with a rawer version of the guard's own message
	// (e.g. the self-delete webhook on users), so the curated refusal always
	// wins over raw webhook text. Cost: the guard fires - including any
	// identity probe - even for nonexistent targets (a mistyped name triggers
	// one probe before the 404). For user deletion the probe is a cheap
	// read-equivalent call; the accepted tradeoff is documented at
	// NewGuardedDeletePrePlan. A third timing variant is the signal to move
	// that kind bespoke rather than grow this flag.
	prePlan  bool
	warnings []string
	// objectWarnings, when set, returns warnings for the object that the
	// inner delete read, after the guard and warnings above.
	objectWarnings func(ctx context.Context, obj *unstructured.Unstructured, effectCluster string) []string
}

// NewGuardedDelete wraps the generic delete for kinds whose deletion needs a
// bespoke refusal check and/or preview warnings. Plan runs inner.Plan FIRST
// (PostPlan timing; see the prePlan field doc for the full tradeoff). On
// success the guard (may be nil) runs and may refuse by returning a non-nil
// error; warnings are appended to the Effect after both succeed.
//
// Use NewGuardedDeletePrePlan when the server itself would deny the inner
// Plan's dry-run before the guard can fire.
func NewGuardedDelete(k kinds.Kind, clients engine.ClusterClientFactory, guard func(ctx context.Context, in runtime.Input) error, warnings ...string) runtime.Command {
	return newGuardedDelete(k, clients, false, guard, warnings...)
}

// NewGuardedDeletePrePlan wraps the generic delete with the guard running
// before the inner Plan's server-side dry-run (prePlan=true). Use when the
// server itself would refuse the dry-run with a rawer version of the guard's
// own message - the curated refusal must win. See the prePlan field doc for
// the complete every-invocation-probe cost and accepted tradeoff.
func NewGuardedDeletePrePlan(k kinds.Kind, clients engine.ClusterClientFactory, guard func(ctx context.Context, in runtime.Input) error, warnings ...string) runtime.Command {
	return newGuardedDelete(k, clients, true, guard, warnings...)
}

// NewGuardedDeleteWithObjectWarnings is NewGuardedDelete with warnings that
// depend on the object that the delete read. After the guard and the plan
// succeed, objectWarnings is called with that object and the cluster of the
// Effect, and the warnings that it returns follow the others. A delete of an
// object that the caller cannot get (the uid precondition) reads no object and adds
// none.
func NewGuardedDeleteWithObjectWarnings(k kinds.Kind, clients engine.ClusterClientFactory, guard func(ctx context.Context, in runtime.Input) error, objectWarnings func(ctx context.Context, obj *unstructured.Unstructured, effectCluster string) []string, warnings ...string) runtime.Command {
	return &guardedDeleteCmd{inner: deleteCmd{k: k, clients: clients}, guard: guard, warnings: warnings, objectWarnings: objectWarnings}
}

func newGuardedDelete(k kinds.Kind, clients engine.ClusterClientFactory, prePlan bool, guard func(ctx context.Context, in runtime.Input) error, warnings ...string) runtime.Command {
	return &guardedDeleteCmd{inner: deleteCmd{k: k, clients: clients}, guard: guard, prePlan: prePlan, warnings: warnings}
}

func (c *guardedDeleteCmd) Describe() runtime.Descriptor {
	return c.inner.Describe()
}

func (c *guardedDeleteCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	// A bad --wait or --timeout is refused before the guard sends anything.
	w, err := ParseDeleteWait(in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	if c.prePlan && c.guard != nil {
		if err := c.guard(ctx, in); err != nil {
			return safety.Effect{}, nil, err
		}
	}
	eff, exec, obj, err := c.inner.planWithObject(ctx, in, w)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	if !c.prePlan && c.guard != nil {
		if err := c.guard(ctx, in); err != nil {
			return safety.Effect{}, nil, err
		}
	}
	eff.Warnings = append(eff.Warnings, c.warnings...)
	if obj != nil && c.objectWarnings != nil {
		eff.Warnings = append(eff.Warnings, c.objectWarnings(ctx, obj, eff.Cluster)...)
	}
	return eff, exec, nil
}

var _ runtime.MutatingCommand = (*guardedDeleteCmd)(nil)
