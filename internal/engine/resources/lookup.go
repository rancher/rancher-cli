package resources

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/projects"
	"github.com/rancher/rancher-cli/internal/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// handleLookupTimeout bounds the read a lookup makes after a miss. It is
// below the 30 s request limit; a slow server cannot stretch a command that
// already failed. A test that lowers it runs serially and restores it.
var handleLookupTimeout = 10 * time.Second

// argName is the name of a generated verb's positional argument: the row's
// handle name where it has one, "name" otherwise.
func argName(k kinds.Kind) string {
	if k.Handle != nil {
		return k.Handle.Arg
	}
	return "name"
}

// argSpec declares a generated verb's positional argument: one name, for
// delete and patch, which act on one object.
func argSpec(k kinds.Kind, required bool) runtime.ArgSpec {
	return runtime.ArgSpec{Name: argName(k), Type: "string", Required: required, Desc: k.ArgDesc}
}

// getArgSpec declares the positional argument of a generated get: argSpec's,
// taking one or more names (runtime.RepeatsLastArg).
func getArgSpec(k kinds.Kind) runtime.ArgSpec {
	a := argSpec(k, false)
	a.Type = "stringSlice"
	return a
}

// handleMatch is one object whose looked-up field equals the typed text:
// its id, the name to show for it, and the labels of the fields that match.
type handleMatch struct {
	id, name string
	labels   []string
}

// handleName is the name a generated verb sends for the typed argument. For a
// project, a <cluster id>:<project id> value whose cluster id is ns, the
// cluster the verb acts on, is sent as the id after the colon. As for
// --project, the whole typed value comes first: it is sent as typed when it
// is the display name of a project on ns, or when the projects cannot be
// listed. When it is a display name, no project has it as an id, and the
// error names the project that has the display name. Any other value is sent
// as typed.
func handleName(ctx context.Context, clients engine.ClusterClientFactory, k kinds.Kind, ns, typed string) string {
	if k.Key != "project" {
		return typed
	}
	cluster, project, ok := projects.ParseQualifiedID(typed)
	if !ok || cluster != ns {
		return typed
	}
	lister, ok := clients.(engine.ProjectNameLister)
	if !ok {
		return typed
	}
	lctx, cancel := context.WithTimeout(ctx, handleLookupTimeout)
	defer cancel()
	refs, err := lister.ListProjects(lctx, ns)
	if err != nil || lctx.Err() != nil {
		return typed
	}
	if slices.ContainsFunc(refs, func(r engine.ProjectRef) bool { return r.DisplayName == typed }) {
		return typed
	}
	return project
}

// otherClusterProject returns the VALIDATION error when typed is not the
// display name of any project and has the <cluster id>:<project id> form with
// a cluster id other than ns, the cluster the verb acts on. For any other
// value it returns err.
func otherClusterProject(k kinds.Kind, ns, typed string, err error) error {
	if k.Key != "project" {
		return err
	}
	if mismatch := projects.OtherClusterError(typed, ns); mismatch != nil {
		return mismatch
	}
	return err
}

// lookupHandle adds what the caller needs to a miss on a kind whose
// argument is an id: when the typed text is another field of an object, the
// message names that object's id, the candidates list the matches and the
// hint is the command that reads the object. err is the error of the Get
// that carried typed; ns is the namespace that Get used, which for a
// project is its cluster id.
//
// It acts on a NOT_FOUND and, for a project, also on an RBAC refusal: a
// project member's role grants get on the project's id only; a member who
// types a display name is refused instead of told NOT_FOUND. Any other
// error, no match, a failed or cancelled lookup, and a timeout return err
// itself. It only reads and never acts on a match.
func lookupHandle(ctx context.Context, clients engine.ClusterClientFactory, client engine.ClusterClient, k kinds.Kind, ns, typed string, err error) error {
	if k.Handle == nil || err == nil || typed == "" {
		return err
	}
	refused := false
	base := clierr.AsNotFound(err)
	if base == nil {
		ce, ok := errors.AsType[*clierr.Error](err)
		if !ok || k.Key != "project" || ce.Code != clierr.CodeRBAC {
			return err
		}
		base, refused = ce, true
	}
	lctx, cancel := context.WithTimeout(ctx, handleLookupTimeout)
	defer cancel()
	matches, ok := findHandleMatches(lctx, clients, client, k, ns, typed)
	if !ok || lctx.Err() != nil {
		return err
	}
	if len(matches) == 0 {
		return otherClusterProject(k, ns, typed, err)
	}
	slices.SortFunc(matches, func(a, b handleMatch) int { return strings.Compare(a.id, b.id) })

	quoted := clierr.ShellQuote(typed)
	candidates := make([]clierr.Candidate, 0, len(matches))
	for _, m := range matches {
		candidates = append(candidates, clierr.Candidate{ID: m.id, Name: m.name})
	}
	if len(matches) == 1 {
		m := matches[0]
		msg := base.Message + "; " + quoted + " is the " + strings.Join(m.labels, " and ") + " of " + k.Name + " " + m.id
		getHint := clierr.NewCommand("get").Word(k.Word()).Arg(m.id)
		if k.Policy == kinds.NSCluster {
			getHint = getHint.FlagValue("--cluster", ns)
		}
		return base.WithMessage(msg).WithCandidates(candidates).WithHintCommand(getHint)
	}
	labels := make([]string, 0, len(k.Handle.Lookup))
	for _, f := range k.Handle.Lookup {
		labels = append(labels, f.Label)
	}
	msg := base.Message + "; " + strconv.Itoa(len(matches)) + " " + k.Aliases[0] + " have that " + strings.Join(labels, " or ")
	out := base.WithMessage(msg).WithCandidates(candidates)
	switch {
	case refused:
		accessHint := clierr.NewCommand("access projects")
		if k.Key == "project" {
			accessHint = accessHint.FlagValue("--cluster", ns)
		}
		out = out.WithHintCommand(accessHint)
	case out.Hint == "":
		out = out.WithHintCommand(clierr.NewCommand("get").Word(k.AliasWord()))
	}
	return out
}

// findHandleMatches returns the objects of k whose Lookup fields equal typed,
// exactly and case-sensitively, one entry per id; false when the lookup
// cannot be made or fails. A project is found among the projects the caller
// can read on its cluster, through the factory's project lister; every other
// kind through one LIST with the client the verb already has.
func findHandleMatches(ctx context.Context, clients engine.ClusterClientFactory, client engine.ClusterClient, k kinds.Kind, ns, typed string) ([]handleMatch, bool) {
	var matches []handleMatch
	if k.Key == "project" {
		lister, ok := clients.(engine.ProjectNameLister)
		if !ok || ns == "" {
			return nil, false
		}
		refs, err := lister.ListProjects(ctx, ns)
		if err != nil {
			return nil, false
		}
		for _, r := range refs {
			if r.DisplayName == typed && !slices.ContainsFunc(matches, func(m handleMatch) bool { return m.id == r.ID }) {
				matches = append(matches, handleMatch{id: r.ID, name: r.DisplayName, labels: []string{k.Handle.Lookup[0].Label}})
			}
		}
		return matches, true
	}
	list, err := client.List(ctx, k.GVR, ns, "")
	if err != nil || list == nil {
		return nil, false
	}
	for _, item := range list.Items {
		m := handleMatch{id: item.GetName()}
		for _, f := range k.Handle.Lookup {
			v, _, _ := unstructured.NestedString(item.Object, f.Path...)
			if v == "" {
				continue
			}
			m.name = v
			if v == typed {
				m.labels = append(m.labels, f.Label)
			}
		}
		if len(m.labels) > 0 && !slices.ContainsFunc(matches, func(o handleMatch) bool { return o.id == m.id }) {
			matches = append(matches, m)
		}
	}
	return matches, true
}
