package rbac

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/rbac/complete"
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
// and never-attempted names. No claim about current server state.
type RevokePartialFailure struct {
	Deleted     []string      `json:"deleted"`
	Failed      RevokeFailure `json:"failed"`
	Unattempted []string      `json:"unattempted"`
}

// TextDetails projects what this run actually deleted, the binding it failed
// on, and what it never attempted, onto indented lines, closing with the
// standing recovery note: a partial revoke never undoes what already
// succeeded: a re-run only needs to reach the rest. A binding whose delete
// has an unknown result is listed as unknown, and the note says to read the
// bindings first.
func (p RevokePartialFailure) TextDetails() []clierr.DetailLine {
	var lines []clierr.DetailLine
	if len(p.Deleted) > 0 {
		lines = append(lines, clierr.Line(clierr.ListParts("deleted: ", p.Deleted)...))
	}
	label, note := "failed: ", "bindings already deleted stay deleted; run the same revoke command again to delete the rest"
	if p.Failed.OutcomeUnknown {
		label, note = "unknown: ", "bindings already deleted stay deleted; read the bindings before you run the same revoke command again"
	}
	lines = append(lines, clierr.Line(
		clierr.ValuePart(label, p.Failed.Name),
		clierr.ValuePart(" (", p.Failed.Code),
		clierr.ValuePart(": ", p.Failed.Message),
		clierr.LabelPart(")")))
	if len(p.Unattempted) > 0 {
		lines = append(lines, clierr.Line(clierr.ListParts("not attempted: ", p.Unattempted)...))
	}
	lines = append(lines, clierr.Line(clierr.LabelPart(note)))
	return lines
}

// MapText maps the message of the failed delete, which is the text of the
// error the delete failed with and can hold a remedy command. The names are
// the server's, the code is the CLI's own word.
func (p RevokePartialFailure) MapText(f func(string) string) clierr.TextDetails {
	p.Failed.Message = f(p.Failed.Message)
	return p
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
	var names []string
	rvByName := map[string]string{}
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
		names = append(names, b.GetName())
		rvByName[b.GetName()] = b.GetResourceVersion()
	}
	sort.Strings(names)

	if len(names) == 0 {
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
	for _, name := range names {
		if err := client.Delete(ctx, bindKind.GVR, scope.NS, name, rvByName[name], true); err != nil {
			return safety.Effect{}, nil, errorWithWarnings(err, unreadWarnings)
		}
	}

	target := bindKind.GVR.Resource + "/" + names[0]
	displayName := names[0]
	var rv string
	warnings := unreadWarnings
	if len(names) > 1 {
		target = fmt.Sprintf("%s (%d) for %s", bindKind.GVR.Resource, len(names), args[0])
		displayName = fmt.Sprintf("(%d) for %s", len(names), args[0])
		warnings = append(warnings, fmt.Sprintf(
			"%d bindings are deleted sequentially; on failure some may already be deleted", len(names)))
	} else {
		rv = rvByName[names[0]]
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
		ConflictDetection: len(names) == 1,
		Reversible:        false,
		Destructive:       true,
		Warnings:          warnings,
	}
	exec := func(ctx context.Context) (runtime.Result, error) {
		deleted := make([]string, 0, len(names))
		var text clierr.Builder
		for i, name := range names {
			if err := client.Delete(ctx, bindKind.GVR, scope.NS, name, rvByName[name], false); err != nil {
				return runtime.Result{}, partialFailure(err, name, deleted, names[i+1:], bindingsCommand(scope, bindKind))
			}
			deleted = append(deleted, name)
			text.Write(clierr.Plain(runtime.MutationText(bindKind.Name, name, "deleted").Text))
		}
		final := text.Filtered()
		return runtime.Result{
			Kind:       bindKind.K8sKind + "Delete",
			Data:       map[string]any{"deleted": deleted},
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
// says it is unknown whether the server deleted it, and the hint is bindings,
// the command that lists the bindings at the scope.
func partialFailure(err error, failedName string, deleted, unattempted []string, bindings clierr.Command) error {
	code, msg, retryable := clierr.CodeGeneric, err.Error(), false
	ce, ok := errors.AsType[*clierr.Error](err)
	if ok {
		code, msg, retryable = ce.Code, ce.Message, ce.Retryable
	}
	if deleted == nil {
		deleted = []string{}
	}
	if unattempted == nil {
		unattempted = []string{}
	}
	details := RevokePartialFailure{
		Deleted:     deleted,
		Failed:      RevokeFailure{Name: failedName, Code: code, Message: msg},
		Unattempted: append([]string{}, unattempted...),
	}
	if ok && ce.OutcomeUnknown {
		details.Failed.OutcomeUnknown = true
		out := clierr.New(clierr.CodeGeneric, clierr.Text(
			fmt.Sprintf("revoke stopped: %d deleted, %d not attempted, and whether the server deleted %q is unknown",
				len(deleted), len(unattempted), failedName),
			clierr.Lead("; read the bindings before you run the same revoke command again: "), bindings)).
			WithCause(err).
			WithHintCommand(bindings).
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
