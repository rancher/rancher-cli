package access

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// explainCmd answers one question for one subject on one cluster with the
// authorizer's decision and reason, the binding and role the reason names,
// the rules in that role covering the request, and the Rancher chain
// behind the binding.
type explainCmd struct {
	clients engine.ClusterClientFactory
	roots   engine.RootClientFactory
	local   engine.ClusterClient
}

// NewExplain builds `access explain`. local is the management-cluster
// client the Rancher layer reads through; nil resolves it from clients.
// roots serves the steve reads of the subject's cached groups.
func NewExplain(clients engine.ClusterClientFactory, roots engine.RootClientFactory, local engine.ClusterClient) runtime.Command {
	return &explainCmd{clients: clients, roots: roots, local: local}
}

func (c *explainCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "access explain",
		Usage: "Explain the cluster's authorizer's decision for a subject, a verb, and a resource",
		Desc: "Asks the same review as access can (SelfSubjectAccessReview as you or the impersonated subject, SubjectAccessReview " +
			"for a group or on the management cluster) and explains the answer: on allow, the one binding and role the server's " +
			"reason names, the rules in that role covering the request, and the Rancher chain behind the binding " +
			"(ClusterRoleTemplateBinding or ProjectRoleTemplateBinding, GlobalRoleBinding and GlobalRole, RoleTemplate " +
			"inheritance) read from its labels and annotations; on deny, the bindings on the cluster naming the subject or its " +
			"groups. The decision is the server's; the chain is provenance. Exit 0 allowed, 12 denied, 13 unknown; a partial or " +
			"unknown chain never changes the exit and is reported in chain and chainIssues. " + clusterWideDesc(explainSelectors),
		Args: []runtime.ArgSpec{
			{Name: "verb", Type: "string", Required: true, Desc: "Kubernetes verb (get, list, create, ...) or, with --non-resource-url, an HTTP verb"},
			{Name: "resource", Type: "string", Desc: "resource plural, singular, short name, or resource.group; optionally /<name>; omitted with --non-resource-url"},
		},
		Flags: []runtime.ArgSpec{
			clusterFlag("cluster name or id the question is about"),
			namespaceFlag("namespace the question is about (explain takes no --project or -A); " + clusterWideFlagText),
			{Name: "group", Type: "string", Desc: "API group when the resource name exists in several groups"},
			{Name: "subresource", Type: "string", Desc: "subresource such as status or log"},
			{Name: "non-resource-url", Type: "string", Desc: "ask about a non-resource path such as /healthz instead of a resource"},
			{Name: "as", Type: "string", Desc: "subject to explain instead of you: a Rancher user (user id, username, or user principal), a group principal, or a service account"},
			{Name: "type", Type: "string", Enum: []string{typeUser, typeGroup}, Desc: "how to read a bare --as value: user or group"},
			timeoutFlag(),
		},
		Examples: []string{
			"rancher access explain delete pods --cluster prod -n team-a",
			"rancher access explain delete pods --cluster prod -n team-a --as u-abc12 -o json",
			"rancher access explain get nodes --cluster prod --as okta_group://eng",
			"rancher access explain get --non-resource-url /healthz --cluster prod",
		},
		CommandType:      runtime.ReadOnly,
		Auth:             true,
		SuccessExitCodes: []int{0, exitDenied, exitUnknown},
		Shape:            runtime.ShapeText,
	}
}

// explainResult is the JSON kind AccessExplanation.
type explainResult struct {
	Subject         AccessSubject `json:"subject"`
	Question        Question      `json:"question"`
	Scope           Scope         `json:"scope"`
	Decision        Decision      `json:"decision"`
	Reason          string        `json:"reason"`
	Note            string        `json:"note"`
	EvaluationError string        `json:"evaluationError,omitempty"`
	Chain           chainState    `json:"chain"`
	ChainIssues     []chainIssue  `json:"chainIssues"`
	Tree            *chainNode    `json:"tree"`
	ResultSource    ResultSource  `json:"resultSource"`
	Identity        Identity      `json:"identity"`
	GroupsFrom      GroupsFrom    `json:"groupsFrom,omitempty"`
	GroupAliases    *groupAliases `json:"groupAliases,omitempty"`
}

const (
	deniedNote = "the CLI found no binding above that the server accepted for this request"
)

func (c *explainCmd) Execute(ctx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	p, err := parseQuestion(in, explainSelectors.allowAll, explainSelectors.takesProject)
	if err != nil {
		return runtime.Result{}, err
	}
	// One time limit for the whole explanation: discovery, identity, the
	// review, and every read of the chain.
	budget, err := parseTimeout(in)
	if err != nil {
		return runtime.Result{}, err
	}
	ctx, cancel := fanOutContext(ctx, budget, "")
	defer cancel()
	clusterID, err := engine.ResolveDownstreamCluster(ctx, c.clients, in, true)
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "cluster resolution", reviewsNotStarted)
	}
	callerClient, err := c.clients.Cluster(ctx, clusterID)
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "the connection to the cluster", reviewsNotStarted)
	}
	caller, err := callerPreflight(ctx, callerClient, clusterID)
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "your identity review", questionNotStarted)
	}
	var ref *ResourceRef
	var discoveryWarning string
	if p.question.NonResourceURL == "" {
		r, warn, err := ResolveResource(ctx, callerClient, p.resource, in.String(flagGroup))
		if err != nil {
			return runtime.Result{}, budgetError(ctx, err, "resource discovery", reviewsNotStarted)
		}
		ref, discoveryWarning = &r, warn
		p.question.Resource, p.question.Group, p.question.Version = r.Resource, r.Group, r.Version
		if p.question.Subresource != "" && !slices.Contains(r.Subresources, p.question.Subresource) {
			return runtime.Result{}, clierr.New(clierr.CodeValidation,
				fmt.Sprintf("%s has no subresource %s; discovered: %s", r.Resource, p.question.Subresource, strings.Join(r.Subresources, ", ")))
		}
		if err := r.rejectSelectors(p.scope); err != nil {
			return runtime.Result{}, err
		}
	}
	scope, err := resolveScope(ctx, c.clients, c.roots, clusterID, p.scope, runtime.Project{})
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "namespace discovery", reviewsNotStarted)
	}
	clusterWide, err := askClusterWide(ref, scope, p)
	if err != nil {
		return runtime.Result{}, err
	}
	local, err := localClient(ctx, c.clients, c.local)
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "the connection to the local cluster", reviewsNotStarted)
	}
	attrs := steve.NewUserAttributes(steve.RootFactoryGetter(c.roots), local)
	plan, err := planIdentity(ctx, c.clients, callerClient, local, attrs, clusterID, caller, p.as, false)
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "subject resolution", reviewsNotStarted)
	}
	out := explainResult{Subject: plan.Subject, Question: p.question, Scope: scope, Identity: plan.Identity, GroupsFrom: plan.GroupsFrom, GroupAliases: plan.GroupAliases,
		Chain: chainComplete, ChainIssues: []chainIssue{}}
	// Without the cached groups the chain can name no binding held through a
	// group, so it is never complete.
	groupsIssue := groupsUnavailableChainIssue(plan)
	if plan.Denied != nil {
		// The proxy refused the subject's cluster access before any
		// authorizer was asked: one denial, nothing to explain further.
		out.Decision, out.ResultSource, out.GroupsFrom, out.GroupAliases, out.Note = DecisionDenied, SourceRancherProxy, "", nil, plan.Denied.Note
		if groupsIssue != nil {
			out.Chain, out.ChainIssues = chainPartial, []chainIssue{*groupsIssue}
		}
		res := runtime.Result{Kind: "AccessExplanation", Data: out, ExitStatus: exitDenied, Text: explainText(out, false).Marked(), Warnings: slices.Clone(plan.Warnings)}
		return withDiscoveryWarning(res, discoveryWarning), nil
	}
	var r reviewResult
	if plan.Identity == IdentitySAR {
		r = postReview(ctx, plan.Client, engine.ReviewSubjectAccess, subjectAccessReviewObject(p.question, scope.Namespace, sarUser(plan.Subject), plan.Groups))
	} else {
		r = postReview(ctx, plan.Client, engine.ReviewSelfSubjectAccess, accessReviewObject(p.question, scope.Namespace))
	}
	if r.kind != outcomeAnswer {
		if r.kind == outcomeTerminal && r.resp.Status == 403 && plan.Identity == IdentitySAR {
			return runtime.Result{}, sarRefusal(ResolvedSubject{Subject: plan.Subject}, clusterID, clierr.Command{})
		}
		return runtime.Result{}, budgetError(ctx, r.err, "the review", reviewsProgress(0, 1))
	}
	outcome := classifyAccess(r.resp.Object)
	if plan.groupsUnknown() && outcome.Decision == DecisionDenied {
		outcome.Decision, outcome.Note = DecisionUnknown, groupsUnknownNote
	}
	out.Decision, out.Reason, out.EvaluationError, out.Note = outcome.Decision, outcome.Reason, outcome.EvaluationError, outcome.Note
	out.ResultSource = SourceAuthorizer

	groups := plan.Groups
	if plan.AsCaller && len(groups) == 0 {
		groups = caller.Groups
	}
	subject := chainSubject{Kind: plan.Subject.Kind, Name: plan.Subject.Name, ID: plan.Subject.ID, PrincipalIDs: plan.PrincipalIDs, Groups: groups}
	// The chain is read with the caller's own client on the downstream and
	// the management client: what the caller may read, never more.
	walker := newChainWalker(ctx, callerClient, local, clusterID, subject, p.question, c.roots)
	if groupsIssue != nil {
		walker.issues = append(walker.issues, *groupsIssue)
	}
	switch out.Decision {
	case DecisionAllowed:
		out.Tree, out.Chain = walker.explainAllowed(out.Reason)
	case DecisionDenied:
		root, state := walker.explainDenied(scope.Namespace)
		out.Tree, out.Chain = &root, state
		out.Note = strings.TrimPrefix(deniedNote+"; "+out.Note, "; ")
		out.Note = strings.TrimSuffix(out.Note, "; ")
	default:
		out.Chain = chainUnknown
	}
	if walker.issues != nil {
		out.ChainIssues = walker.issues
	}
	text := explainText(out, clusterWide)
	if clusterWide && out.Decision != DecisionAllowed {
		out.Note = withClusterWideNote(out.Note, explainSelectors)
	}
	res := runtime.Result{Kind: "AccessExplanation", Data: out, ExitStatus: exitFor(out.Decision), Text: text.Marked(), Warnings: slices.Clone(plan.Warnings)}
	if outcome.EvaluationError != "" && outcome.Decision == DecisionAllowed {
		res.Warnings = append(res.Warnings, "the authorizer reported an evaluation error: "+outcome.EvaluationError)
	}
	return withDiscoveryWarning(res, discoveryWarning), nil
}

// groupsUnavailableChainIssue is the chain issue for a subject whose cached
// groups were not read, or nil.
func groupsUnavailableChainIssue(plan identityPlan) *chainIssue {
	if plan.GroupsUnavailable == nil {
		return nil
	}
	i := plan.GroupsUnavailable
	return &chainIssue{Stage: stageManagementRead, Object: objectName("userattribute", "", plan.Subject.ID), Code: i.Code, Retryable: i.Retryable, Message: i.Message}
}

// explainText renders the decision line, the reason and note, the tree,
// the chain block when the chain is not complete, and the source line.
// Authored text is plain ASCII; server text passes the terminal-safety
// boundary at insertion.
func explainText(out explainResult, clusterWide bool) clierr.Filtered {
	who := subjectLine(out.Subject, out.Identity)
	target := out.Question.Resource
	if out.Question.Name != "" {
		target += "/" + out.Question.Name
	}
	if out.Question.Subresource != "" {
		target += " (" + out.Question.Subresource + ")"
	}
	if out.Question.NonResourceURL != "" {
		target = out.Question.NonResourceURL
	}
	where := scopeClause(out.Scope, clusterWide)
	var b clierr.Builder
	before, verbPhrase := decisionWords(out.Decision, out.ResultSource, out.Note)
	b.Printf("%s  %s%s %s %s %s%s\n", out.Decision, before, who, verbPhrase, out.Question.Verb, output.FilterValue(target), output.FilterValue(where))
	if out.Reason != "" {
		b.Printf("  reason: %s\n", output.FilterValue(out.Reason))
	}
	if out.Note != "" {
		b.Printf("  note: %s\n", runtime.FilterRemedies(out.Note))
	}
	if clusterWide && out.Decision != DecisionAllowed {
		b.Printf("  note: %s\n", clusterWideNote(explainSelectors))
	}
	if out.EvaluationError != "" {
		b.Printf("  evaluation error: %s\n", output.FilterValue(out.EvaluationError))
	}
	if out.Tree != nil {
		mark := "[" + string(out.Decision) + "]"
		for _, line := range renderTree(*out.Tree, mark) {
			b.Write(line)
			b.WriteString("\n")
		}
	}
	if out.Chain != chainComplete {
		noun := "issues"
		if len(out.ChainIssues) == 1 {
			noun = "issue"
		}
		b.Printf("chain: %s (%d %s)\n", out.Chain, len(out.ChainIssues), noun)
		for _, i := range out.ChainIssues {
			object := ""
			if i.Object != "" {
				object = " " + i.Object
			}
			b.Printf("  %s%s: %s - %s\n", i.Stage, output.FilterValue(object), i.Code, runtime.FilterRemedies(i.Message))
		}
	}
	b.Printf("source: %s | identity: %s", out.ResultSource, out.Identity)
	if out.GroupsFrom != "" {
		b.Printf(" | groups from %s%s", out.GroupsFrom, groupsUnavailableMark(out.GroupAliases))
	}
	b.WriteString("\n")
	return b.Filtered()
}
