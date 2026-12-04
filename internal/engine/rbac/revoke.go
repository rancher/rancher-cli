package rbac

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/rbac/complete"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// RevokeFailure identifies the single delete that failed a multi-binding
// revoke, with the underlying failure's structured code preserved.
// OutcomeUnknown is true when the delete's request was sent and the server
// did not say whether it deleted the binding: the binding may be gone.
type RevokeFailure struct {
	Name           string `json:"name"`
	Code           string `json:"code"`
	Message        string `json:"message"`
	OutcomeUnknown bool   `json:"outcomeUnknown,omitempty"`
}

// RevokePartialFailure is revoke's execute-phase details payload: what
// this execution actually knows - deleted by this run, the failed delete,
// and never-attempted names. No claim about current server state. Objects
// lists every binding of the run with its role and what happened to it, in
// the order the run deletes them: the same bindings as the three fields
// before it.
type RevokePartialFailure struct {
	Deleted     []string        `json:"deleted"`
	Failed      RevokeFailure   `json:"failed"`
	Unattempted []string        `json:"unattempted"`
	Objects     []safety.Object `json:"objects"`
}

// TextDetails projects what this run actually deleted, the binding it failed
// on, and what it never attempted, onto indented lines, closing with the
// standing recovery note: a partial revoke never undoes what already
// succeeded: a re-run only needs to reach the rest. A binding whose delete
// has an unknown result is listed as unknown, and the note says to read the
// bindings first. A binding that has a role in Objects is followed by it,
// as "(role <role>)".
func (p RevokePartialFailure) TextDetails() []clierr.DetailLine {
	var lines []clierr.DetailLine
	if len(p.Deleted) > 0 {
		lines = append(lines, clierr.Line(p.withRoles(clierr.ListParts("deleted: ", p.Deleted))...))
	}
	label, note := "failed: ", "bindings already deleted stay deleted; run the same revoke command again to delete the rest"
	if p.Failed.OutcomeUnknown {
		label, note = "unknown: ", "bindings already deleted stay deleted; read the bindings before you run the same revoke command again"
	}
	failed := append([]clierr.DetailPart{clierr.ValuePart(label, p.Failed.Name)}, p.roleParts(p.Failed.Name)...)
	lines = append(lines, clierr.Line(append(failed,
		clierr.ValuePart(" (", p.Failed.Code),
		clierr.ValuePart(": ", p.Failed.Message),
		clierr.LabelPart(")"))...))
	if len(p.Unattempted) > 0 {
		lines = append(lines, clierr.Line(p.withRoles(clierr.ListParts("not attempted: ", p.Unattempted))...))
	}
	lines = append(lines, clierr.Line(clierr.LabelPart(note)))
	return lines
}

// withRoles is the parts of a list of binding names (clierr.ListParts) with
// each name followed by its role.
func (p RevokePartialFailure) withRoles(list []clierr.DetailPart) []clierr.DetailPart {
	var parts []clierr.DetailPart
	for _, part := range list {
		parts = append(parts, part)
		if part.Value != "" {
			parts = append(parts, p.roleParts(part.Value)...)
		}
	}
	return parts
}

// roleParts is " (role <role>)" for the binding name, or nothing when the
// binding has no role in Objects.
func (p RevokePartialFailure) roleParts(name string) []clierr.DetailPart {
	for _, o := range p.Objects {
		if o.Name == name && o.Role != nil && *o.Role != "" {
			return []clierr.DetailPart{clierr.ValuePart(" (role ", *o.Role), clierr.LabelPart(")")}
		}
	}
	return nil
}

// MapText maps the message of the failed delete, which is the text of the
// error the delete failed with and can have a remedy command in it, and the
// same message in each item of Objects. It writes the new messages to a copy
// of Objects and leaves the original as it was. The names and roles are the
// server's, the code is the CLI's own word.
func (p RevokePartialFailure) MapText(f func(string) string) clierr.TextDetails {
	p.Failed.Message = f(p.Failed.Message)
	if p.Objects != nil {
		objects := make([]safety.Object, len(p.Objects))
		for i, o := range p.Objects {
			o.Message = f(o.Message)
			objects[i] = o
		}
		p.Objects = objects
	}
	return p
}

// bindingToDelete is one binding a revoke deletes: its name, the role it gives
// (the value of roleTemplateName or globalRoleName) and the resourceVersion
// the delete is bound to.
type bindingToDelete struct {
	name            string
	role            string
	resourceVersion string
}

// revokeObjects is the one list of the bindings of a run that the preview,
// the result and the partial-failure payload carry: every binding with its
// kind, name and role, and the outcome outcomeOf gives it. outcomeOf also
// returns the code and message of a binding that failed.
func revokeObjects(kind string, bindings []bindingToDelete, outcomeOf func(i int) (outcome, code, message string)) []safety.Object {
	objects := make([]safety.Object, len(bindings))
	for i, b := range bindings {
		o := safety.Object{Kind: kind, Name: b.name, Role: new(b.role)}
		o.Outcome, o.Code, o.Message = outcomeOf(i)
		objects[i] = o
	}
	return objects
}

// revokeOutcome is an outcomeOf that gives every binding the same outcome.
func revokeOutcome(outcome string) func(int) (string, string, string) {
	return func(int) (string, string, string) { return outcome, "", "" }
}

type revokeCmd struct {
	clients engine.ClusterClientFactory
}

// NewRevoke builds `revoke <subject> [--role <r>] (--project|--cluster|--global)`
// (mutating, destructive): deletes the subject's role binding(s) at the
// scope. Without --role every binding for the subject at the scope goes;
// with --role only that role's. Multi-binding deletion is sequential and
// non-atomic - previewed via an Effect warning and reported on failure
// via the RevokePartialFailure details payload.
func NewRevoke(clients engine.ClusterClientFactory) runtime.Command {
	return &revokeCmd{clients: clients}
}

func (revokeCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "revoke",
		Usage: "Revoke a subject's role(s) at project, cluster, or global scope",
		Desc: "Finds the subject's bindings at the scope (only those for --role when it is given), " +
			"checks each deletion with a server-side dry-run, and previews deleting them one at a time. " +
			"List the available roles with: `rancher get roletemplates` (project and cluster scopes) " +
			"or `rancher get globalroles` (global scope). " +
			"A subject that is not a principal is matched by user id, then by username. A display name is never matched: when the value is the display name of one or more users and the user id or username of no user, the command fails with NOT_FOUND and lists those users with their user ids. " +
			"When Rancher refuses the read of users, the command warns and uses the subject exactly as typed if it is `local://<id>` or an id that looks like u-lpnxw " +
			"(u-, m- or user- followed by at least five characters from bcdfghjklmnpqrstvwxz2456789). " +
			"A username, an id that does not look like u-lpnxw, or a user principal other than local://<id> fails: pass the user id as local://<id>.",
		CommandType: runtime.Mutating,
		Args:        []runtime.ArgSpec{{Name: "subject", Type: "string", Required: true, Desc: "user id, username, or a user or group principal (for example local://<id>, <provider>_user://<id>, <provider>_group://<id>)"}},
		Flags: []runtime.ArgSpec{
			{Name: "role", Type: "string", Desc: "revoke only this role; without it, every role of the subject at the scope is revoked"},
			runtime.ProjectFlag(false, "project scope: project `id|name`"),
			{Name: "cluster", Type: "string", Desc: "cluster scope, or the cluster the --project is in"},
			{Name: "global", Type: "bool", Desc: "global scope"},
			{Name: "type", Type: "string", Enum: []string{"user", "group"}, Desc: "subject type, user or group; the CLI infers it from a principal prefix it recognizes, and requires it for any other principal prefix"},
		},
		Examples: []string{
			"rancher revoke u-abc123 --project p-x --cluster c-x --apply --yes",
			"rancher revoke jane --cluster c-x --role cluster-owner --apply --yes",
			"rancher revoke okta_group://gid --global --role admin --apply --yes",
		},
		Destructive: "true",
		Auth:        true,
		Shape:       runtime.ShapeText,
	}
}

// LiveSource hands the surface revoke's source: --role completes every
// role of the scope typed on the line, locked role templates included,
// and the subject positional the user subjects unless --type group is
// typed; every other site is declined.
func (revokeCmd) LiveSource() completion.Source { return complete.RevokeSource() }

func (c revokeCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	args := in.Args()
	if len(args) == 0 || args[0] == "" {
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation,
			"argument <subject> is required; provide a user id, a username, or a user or group principal")
	}
	sub, err := ParseSubject(args[0], in.String("type"))
	if err != nil {
		return safety.Effect{}, nil, err
	}
	scope, err := ResolveScope(ctx, c.clients, in)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	rs, err := ResolveSubject(ctx, c.clients, sub)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	var unreadWarnings []string
	if rs.UserReadRefused {
		unreadWarnings = append(unreadWarnings, userReadRefusedWarning(rs))
	}

	client, err := c.clients.Cluster(ctx, engine.LocalCluster)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	bindKind, _ := kinds.Lookup(scope.KindKey)
	list, err := client.List(ctx, bindKind.GVR, scope.NS, "")
	if err != nil {
		return safety.Effect{}, nil, err
	}

	roleFilter := in.String("role")
	var bindings []bindingToDelete
	heldRoles := map[string]bool{}
	for i := range list.Items {
		b := &list.Items[i]
		// No aliasPrincipals: revoke matches more narrowly -
		// a provisioned binding is revocable by the SAME principal
		// string that granted it, plus resolved-userName matches.
		if !bindingMatchesSubject(b, rs, sub, false) {
			continue
		}
		r, _, _ := unstructured.NestedString(b.Object, scope.RoleField)
		heldRoles[r] = true
		if roleFilter != "" && r != roleFilter {
			continue
		}
		bindings = append(bindings, bindingToDelete{name: b.GetName(), role: r, resourceVersion: b.GetResourceVersion()})
	}
	slices.SortFunc(bindings, func(a, b bindingToDelete) int { return strings.Compare(a.name, b.name) })

	if len(bindings) == 0 {
		msg := fmt.Sprintf("no %s for subject %q at this scope", bindKind.GVR.Resource, args[0])
		var hint clierr.Command
		hinted := false
		held := slices.DeleteFunc(slices.Sorted(maps.Keys(heldRoles)), func(r string) bool { return r == "" })
		var heldCands []clierr.Candidate
		if len(held) > 0 {
			msg = fmt.Sprintf("no %s with that role for subject %q at this scope; the subject has: %s", bindKind.GVR.Resource, args[0], strings.Join(held, ", "))
			for _, r := range held {
				heldCands = append(heldCands, clierr.Candidate{ID: r, Name: r})
			}
		} else {
			hint = bindingsCommand(scope, bindKind)
			hinted = true
		}
		e := clierr.New(clierr.CodeNotFound, msg)
		if hinted {
			e = e.WithHintCommand(hint)
		}
		if len(heldCands) > 0 {
			e = e.WithCandidates(heldCands)
		}
		return safety.Effect{}, nil, e.WithWarnings(unreadWarnings...)
	}

	// Admission preview: per-object dry-run delete with rv preconditions.
	for _, b := range bindings {
		if err := client.Delete(ctx, bindKind.GVR, scope.NS, b.name, b.resourceVersion, true); err != nil {
			return safety.Effect{}, nil, errorWithWarnings(err, unreadWarnings)
		}
	}

	target := bindKind.GVR.Resource + "/" + bindings[0].name
	displayName := bindings[0].name
	var rv string
	warnings := unreadWarnings
	if len(bindings) > 1 {
		target = fmt.Sprintf("%s (%d) for %s", bindKind.GVR.Resource, len(bindings), args[0])
		displayName = fmt.Sprintf("(%d) for %s", len(bindings), args[0])
		warnings = append(warnings, fmt.Sprintf(
			"%d bindings are deleted sequentially; on failure some may already be deleted", len(bindings)))
	} else {
		rv = bindings[0].resourceVersion
	}
	effCluster := scope.Cluster
	if scope.Kind == ScopeGlobal {
		effCluster = engine.LocalCluster
	}
	eff := safety.Effect{
		PreviewSource:     safety.PreviewServerDryRun,
		Action:            safety.ActionDelete,
		Target:            target,
		DisplayKind:       bindKind.Name,
		DisplayName:       displayName,
		Cluster:           effCluster,
		ResourceVersion:   rv,
		ConflictDetection: len(bindings) == 1,
		Reversible:        false,
		Destructive:       true,
		Objects:           revokeObjects(bindKind.Name, bindings, revokeOutcome(safety.OutcomeWillBeDeleted)),
		Warnings:          warnings,
	}
	exec := func(ctx context.Context) (runtime.Result, error) {
		deleted := make([]string, 0, len(bindings))
		var text clierr.Builder
		for i, b := range bindings {
			if err := client.Delete(ctx, bindKind.GVR, scope.NS, b.name, b.resourceVersion, false); err != nil {
				return runtime.Result{}, partialFailure(err, bindKind.Name, bindings, i, bindingsCommand(scope, bindKind))
			}
			deleted = append(deleted, b.name)
			if b.role == "" {
				text.Printf("%s/%s deleted\n", bindKind.Name, output.FilterValue(b.name))
			} else {
				text.Printf("%s/%s deleted (role %s)\n", bindKind.Name, output.FilterValue(b.name), output.FilterValue(b.role))
			}
		}
		final := text.Filtered()
		return runtime.Result{
			Kind:       bindKind.K8sKind + "Delete",
			Data:       map[string]any{"deleted": deleted, "objects": revokeObjects(bindKind.Name, bindings, revokeOutcome(safety.OutcomeDeleted))},
			Text:       final.Marked(),
			StyledText: runtime.StyleEveryLineBoldOf(final),
		}, nil
	}
	return eff, exec, nil
}

// bindingsCommand is the get command that lists the bindings of the kind at
// the scope, as JSON. It uses bindKind.Name, not bindKind.GVR.Resource:
// kinds.Lookup matches Name/Key/Aliases only, and the plural GVR resource
// string is not among them for prtb/crtb - a command built from the GVR would
// name a kind the CLI does not have. The scope makes it return the same
// binding set revoke searches; without a scope the get falls back to an
// all-namespaces/all-clusters list.
func bindingsCommand(scope Scope, bindKind kinds.Kind) clierr.Command {
	switch scope.Kind {
	case ScopeProject:
		return clierr.NewCommand("get").Word(bindKind.Word()).FlagValue("--namespace", scope.NS).FlagText(" -o json")
	case ScopeCluster:
		return clierr.NewCommand("get").Word(bindKind.Word()).FlagValue("--cluster", scope.Cluster).FlagText(" -o json")
	default: // ScopeGlobal - no namespace qualifier needed
		return clierr.NewCommand("get").Word(bindKind.Word()).FlagText(" -o json")
	}
}

// partialFailure wraps a mid-sequence delete failure with the
// deleted/failed/unattempted split, preserving the underlying failure's
// code and retryability on the top-level error. A delete whose result is
// unknown is not counted as deleted: details.failed carries the binding with
// OutcomeUnknown, the error is GENERIC with OutcomeUnknown set, the message
// says it is unknown whether the server deleted it, and the hint is
// listCommand, the command that lists the bindings at the scope.
// details.objects lists every binding of the run with its role and its
// outcome: deleted, failed or unknown, and not attempted.
func partialFailure(err error, kind string, bindings []bindingToDelete, failedAt int, listCommand clierr.Command) error {
	code, msg, retryable := clierr.CodeGeneric, err.Error(), false
	ce, ok := errors.AsType[*clierr.Error](err)
	if ok {
		code, msg, retryable = ce.Code, ce.Message, ce.Retryable
	}
	failedName := bindings[failedAt].name
	deleted := []string{}
	for _, b := range bindings[:failedAt] {
		deleted = append(deleted, b.name)
	}
	unattempted := []string{}
	for _, b := range bindings[failedAt+1:] {
		unattempted = append(unattempted, b.name)
	}
	failedOutcome := safety.OutcomeFailed
	if ok && ce.OutcomeUnknown {
		failedOutcome = safety.OutcomeUnknown
	}
	details := RevokePartialFailure{
		Deleted:     deleted,
		Failed:      RevokeFailure{Name: failedName, Code: code, Message: msg},
		Unattempted: unattempted,
		Objects: revokeObjects(kind, bindings, func(i int) (string, string, string) {
			switch {
			case i < failedAt:
				return safety.OutcomeDeleted, "", ""
			case i == failedAt:
				return failedOutcome, code, msg
			default:
				return safety.OutcomeNotAttempted, "", ""
			}
		}),
	}
	if ok && ce.OutcomeUnknown {
		details.Failed.OutcomeUnknown = true
		out := clierr.New(clierr.CodeGeneric, clierr.Text(
			fmt.Sprintf("revoke stopped: %d deleted, %d not attempted, and whether the server deleted %q is unknown",
				len(deleted), len(unattempted), failedName),
			clierr.Lead("; read the bindings before you run the same revoke command again: "), listCommand)).
			WithCause(err).
			WithHintCommand(listCommand).
			WithDetails(details)
		out.OutcomeUnknown = true
		return out
	}
	return clierr.New(code,
		fmt.Sprintf("revoke partially applied: %d deleted, failed on %q, %d not attempted"+
			"; run the same revoke command again to delete the remaining bindings",
			len(deleted), failedName, len(unattempted))).
		WithRetryable(retryable).
		WithDetails(details)
}
