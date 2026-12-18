package access

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
)

const flagShowDenied = "show-denied"

// rowsAreClusterRBACLine is the line under the rows: what an allowed row
// proves and what it does not, ending with the command that shows whether
// Rancher lets a user in.
func rowsAreClusterRBACLine() string {
	return "  " + clierr.Text("rows are the cluster's own RBAC answer, apart from the fixed system:masters row; to reach the cluster through Rancher a user also needs a Rancher binding that lets the user in, "+
		"such as a ClusterRoleTemplateBinding, a ProjectRoleTemplateBinding or a GlobalRoleBinding",
		clierr.Lead("; to see whether Rancher lets a user in, run: "), clierr.NewCommand("access clusters").FlagText(" --as <user-id>")) + "\n"
}

// fixedMastersNote explains the candidate included independently of
// bindings.
const fixedMastersNote = "fixed candidate: the apiserver allows system:masters before RBAC is consulted; its answer carries no reason and its members are not visible to the CLI"

type whoCanCmd struct {
	clients engine.ClusterClientFactory
	roots   engine.RootClientFactory
	local   engine.ClusterClient
}

// NewWhoCan builds `access who-can`; see NewCan for the roots and local arguments.
func NewWhoCan(clients engine.ClusterClientFactory, roots engine.RootClientFactory, local engine.ClusterClient) runtime.Command {
	return &whoCanCmd{clients: clients, roots: roots, local: local}
}

func (c *whoCanCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "access who-can",
		Usage: "List the subjects the cluster's authorizer allows to perform a verb on a resource",
		Desc: "Reads the subjects named in the cluster's RoleBindings and ClusterRoleBindings, adds system:masters, and posts one " +
			"SubjectAccessReview per subject with your permissions. Every row is the server's " +
			"decision. A subject whose groups Rancher does not know, such " +
			"as a user the CLI could not read or whose cached groups it could not read, is unknown when denied, never denied, " +
			"and an allowed answer stands. Such rows leave the exit code unchanged: exit 0 does not mean every row was " +
			"answered. Exit 13 when a row has a request issue or is unknown because the authorizer returned an evaluation " +
			"error; an allowed answer with an evaluation error stays allowed and warns. Denied rows are listed with " +
			"--show-denied, in the JSON as in the text. Without it, data.rollup.denied counts them and data.deniedListed is " +
			"false. The same goes for the rows that are unknown only because the subject's groups are unknown: the JSON has " +
			"them only with --show-denied, data.groupsUnknown names each such subject once with or without the flag, and the " +
			"text always folds them into one line that names each such subject. With --project or --all-namespaces each " +
			"subject is first asked the cluster-wide question (one review with no namespace), on a row with namespace \"*\". " +
			"When that answer is allowed with no evaluation error, that row is the subject's only row: a grant in every " +
			"namespace of the cluster. Otherwise the subject is also asked in each namespace where a RoleBinding names it " +
			"(with --project, each such namespace of the project), one row for each. A grant through a RoleBinding that " +
			"names one of the subject's groups shows on the group's row only. Every row has every " +
			"key, and data.note is always there: a value that does not apply is \"\", [] or, for issue, null. Test a value, " +
			"never whether a key is there. " + clusterWideDesc(whoCanSelectors) +
			" Rows are the cluster's own RBAC answer, apart from the fixed system:masters row: to reach the cluster through " +
			"Rancher a user also needs a Rancher binding that lets the user in, such as a ClusterRoleTemplateBinding, a " +
			"ProjectRoleTemplateBinding or a GlobalRoleBinding, and `rancher access clusters --as <user-id>` shows whether " +
			"Rancher lets that user in.",
		Args: []runtime.ArgSpec{
			{Name: "verb", Type: "string", Required: true, Desc: "Kubernetes verb (get, list, create, ...) or, with --non-resource-url, an HTTP verb"},
			{Name: "resource", Type: "string", Desc: "resource plural, singular, short name, or resource.group; optionally /<name>; omitted with --non-resource-url"},
		},
		Flags: []runtime.ArgSpec{
			clusterFlag("cluster name or id the question is about"),
			namespaceFlag("namespace the question is about; " + clusterWideFlagText),
			runtime.ProjectFlag(false, "ask each subject cluster-wide and in each namespace of the project where a RoleBinding names it"),
			{Name: "all-namespaces", Type: "bool", Aliases: []string{"A"}, Desc: "ask each subject cluster-wide and in each namespace where a RoleBinding names it"},
			{Name: "group", Type: "string", Desc: "API group when the resource name exists in several groups"},
			{Name: "subresource", Type: "string", Desc: "subresource such as status or log"},
			{Name: "non-resource-url", Type: "string", Desc: "ask about a non-resource path such as /healthz instead of a resource"},
			{Name: "show-denied", Type: "bool", Desc: "list the denied subjects, in the JSON as in the text"},
			timeoutFlag(),
		},
		Examples: []string{
			"rancher access who-can delete pods --cluster prod -n team-a",
			"rancher access who-can get secrets --cluster prod --project p-cvrp4 -o json",
			"rancher access who-can get nodes --cluster prod --show-denied",
			"rancher access who-can post --non-resource-url /healthz --cluster prod",
		},
		CommandType:      runtime.ReadOnly,
		Auth:             true,
		SuccessExitCodes: []int{0, 13},
		Shape:            runtime.ShapeText,
	}
}

// subjectRow is one candidate's decision. With --project or
// --all-namespaces it is the answer in one namespace, or in every namespace
// at once (namespace "*", the cluster-wide question). Name is the binding's
// subject name byte for byte; ID, DisplayName and Username are set for a
// Rancher user the CLI read. Via
// marks how a binding-derived subject is reachable ("direct", "group <g>"
// for a cached member of a bound group); KnownMembers lists the users
// Rancher has cached in a group. Every field is written on every row, empty
// when it does not apply: a template that reads a field prints an empty
// value, not "<no value>". Issue is the exception: it is null without one,
// and a template prints "<no value>" for it.
type subjectRow struct {
	Kind            SubjectKind  `json:"kind"`
	Name            string       `json:"name"`
	ID              string       `json:"id"`
	DisplayName     string       `json:"displayName"`
	Username        string       `json:"username"`
	Namespace       string       `json:"namespace"`
	Source          MemberSource `json:"source"`
	Decision        Decision     `json:"decision"`
	GroupsFrom      GroupsFrom   `json:"groupsFrom"`
	Reason          string       `json:"reason"`
	Note            string       `json:"note"`
	EvaluationError string       `json:"evaluationError"`
	Via             []string     `json:"via"`
	KnownMembers    []string     `json:"knownMembers"`
	Issue           *Issue       `json:"issue"`
}

// subjectsRollup counts every row the reviews produced, the rows Subjects
// leaves out without --show-denied included: the denied rows and the rows
// unknown only because the groups are unknown. GroupsUnknown is the subset
// of Unknown whose only cause is a subject with unknown groups.
type subjectsRollup struct {
	Candidates          int      `json:"candidates"`
	Rows                int      `json:"rows"`
	Evaluated           int      `json:"evaluated"`
	Allowed             int      `json:"allowed"`
	Denied              int      `json:"denied"`
	Unknown             int      `json:"unknown"`
	GroupsUnknown       int      `json:"groupsUnknown"`
	Issues              int      `json:"issues"`
	OutsideCandidateSet []string `json:"outsideCandidateSet"`
}

type subjectsResult struct {
	Question        Question     `json:"question"`
	Scope           Scope        `json:"scope"`
	CandidateSource string       `json:"candidateSource"`
	Note            string       `json:"note"`
	Subjects        []subjectRow `json:"subjects"`
	// DeniedListed says whether Subjects has the denied rows and the rows
	// unknown only because the subject's groups are unknown (--show-denied).
	DeniedListed bool `json:"deniedListed"`
	// GroupsUnknown names, once each and in candidate order, the subjects
	// with a row that is unknown only because the subject's groups are
	// unknown. The text prints these names on its one line for such subjects.
	GroupsUnknown []string       `json:"groupsUnknown"`
	Rollup        subjectsRollup `json:"rollup"`
	ResultSource  ResultSource   `json:"resultSource"`
	Identity      Identity       `json:"identity"`
}

// outsideCandidateSet names what no candidate row can show.
func outsideCandidateSet() []string {
	return []string{"system:masters members", "non-RBAC authorizers"}
}

// rowSpec is one fan-out row: a candidate asked in one namespace, or with
// namespace "" for the cluster-wide question. The row of a cluster-wide
// review with --project or --all-namespaces says "*"; the review never
// does.
type rowSpec struct {
	cand      int
	namespace string
}

func (c *whoCanCmd) Execute(ctx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	p, err := parseQuestion(in, whoCanSelectors.allowAll, whoCanSelectors.takesProject)
	if err != nil {
		return runtime.Result{}, err
	}
	if p.as.Raw != "" {
		return runtime.Result{}, clierr.New(clierr.CodeValidation, "who-can takes no --as: it asks about every subject the bindings name")
	}
	showDenied := in.Bool(flagShowDenied)
	// One time limit for the whole operation: candidate discovery, identity
	// reads, group members, reviews.
	budget, err := parseTimeout(in)
	if err != nil {
		return runtime.Result{}, err
	}
	ctx, cancel := fanOutContext(ctx, budget, askLess(in))
	defer cancel()
	clusterID, err := engine.ResolveDownstreamCluster(ctx, c.clients, in, true)
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "cluster resolution", reviewsNotStarted)
	}
	callerClient, err := c.clients.Cluster(ctx, clusterID)
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "the connection to the cluster", reviewsNotStarted)
	}
	// The identity protocol's first check, as in every access command: no
	// subject is named, but a caller without cluster access is refused here
	// for the one reason every command gives, so a refused binding LIST
	// below always means the list right is missing.
	if _, err := callerPreflight(ctx, callerClient, clusterID); err != nil {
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
	project, err := typedProject(ctx, in, clusterID)
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "project resolution", reviewsNotStarted)
	}
	// --all-namespaces sends no namespace LIST: the RoleBindings that name a
	// subject give the namespaces it is asked in.
	scope := allNamespacesScope(clusterID)
	if !p.scope.allNamespaces {
		scope, err = resolveScope(ctx, c.clients, c.roots, clusterID, p.scope, project)
		if err != nil {
			return runtime.Result{}, budgetError(ctx, err, "namespace discovery", reviewsNotStarted)
		}
	}
	clusterWide, err := askClusterWide(ref, scope, p)
	if err != nil {
		return runtime.Result{}, err
	}
	out := subjectsResult{
		Question: p.question, Scope: scope, CandidateSource: candidateSourceFor(clusterID),
		Subjects: []subjectRow{}, DeniedListed: showDenied, GroupsUnknown: []string{}, Rollup: subjectsRollup{OutsideCandidateSet: outsideCandidateSet()}, Identity: IdentitySAR,
	}
	if scope.mode == scopeProject && len(scope.targets) == 0 {
		// A verified-empty project: no candidate is read and no question
		// is evaluated for anyone.
		out.Note = fmt.Sprintf("project %s has no namespaces on cluster %s", scope.Project, clusterID)
		out.ResultSource = SourceScopeDiscovery
		res := runtime.Result{Kind: "AccessSubjects", Data: out, ExitStatus: 0, Text: whoCanText(out, showDenied, clusterWide).Marked()}
		return withDiscoveryWarning(res, discoveryWarning), nil
	}
	cands, warnings, err := listCandidates(ctx, callerClient, scope)
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "candidate discovery", reviewsNotStarted)
	}
	if discoveryWarning != "" {
		warnings = append([]string{discoveryWarning}, warnings...)
	}
	local, err := localClient(ctx, c.clients, c.local)
	if err != nil {
		return runtime.Result{}, budgetError(ctx, err, "the connection to the local cluster", reviewsNotStarted)
	}
	attrs := steve.NewUserAttributes(steve.RootFactoryGetter(c.roots), local)
	// One identity per distinct candidate, under the same time limit
	// as the reviews. A read failure private to one candidate is that
	// candidate's issue; the rows about it are unknown and post no review.
	identities, failure := runFanOut(ctx, indexKeys(len(cands)), func(ctx context.Context, key string) (candidateIdentity, reviewResult) {
		id, err := resolveCandidate(ctx, local, attrs, cands[atoi(key)])
		if err != nil {
			return candidateIdentity{}, acquisitionIssue(ctx, err)
		}
		return id, reviewResult{kind: outcomeAnswer}
	})
	if failure != nil {
		// A time limit that ends the identity reads ends no review: its
		// count would be of reads, not of reviews.
		return runtime.Result{}, budgetError(ctx, failure.Err, "the identity reads", reviewsNotStarted)
	}
	// A refused read of users or of cached groups is the same for every
	// candidate it touches: one warning for each of the two, never one per
	// row.
	unreadUsers, unreadGroups, groupsRefusal := 0, 0, ""
	for _, id := range identities {
		switch {
		case id.Issue != nil:
		case id.Value.UserUnread:
			unreadUsers++
		case id.Value.GroupsUnavailable != nil:
			if unreadGroups == 0 {
				groupsRefusal = id.Value.GroupsUnavailable.Message
			}
			unreadGroups++
		}
	}
	if unreadUsers > 0 {
		warnings = append(warnings, unreadUsersWarning(unreadUsers))
	}
	if unreadGroups > 0 {
		warnings = append(warnings, unreadGroupsWarning(unreadGroups, groupsRefusal))
	}
	var groupCands []candidate
	for _, cand := range cands {
		if cachedGroup(cand) {
			groupCands = append(groupCands, cand)
		}
	}
	// Rancher's membership cache matters only when a binding names a group
	// Rancher can hold members for (knownMembers under it, "group <g>"
	// markers on its members); without one, no management request is spent
	// and no cache warning raised.
	members := map[string][]string{}
	if len(groupCands) > 0 {
		var memberWarning string
		members, memberWarning = groupMembers(ctx, attrs)
		if memberWarning != "" {
			warnings = append(warnings, memberWarning)
		}
		warnings = append(warnings, groupsCacheWarning)
	}
	ask := func(specs []rowSpec) ([]member[Outcome], *fanOutFailure) {
		return runFanOut(ctx, indexKeys(len(specs)), func(ctx context.Context, key string) (Outcome, reviewResult) {
			spec := specs[atoi(key)]
			id := identities[spec.cand]
			if id.Issue != nil {
				return Outcome{}, reviewResult{kind: outcomeDegradable, err: clierr.New(id.Issue.Code, id.Issue.Message).WithRetryable(id.Issue.Retryable)}
			}
			r := postReview(ctx, callerClient, engine.ReviewSubjectAccess,
				subjectAccessReviewObject(p.question, spec.namespace, sarUser(id.Value.Subject), id.Value.Groups))
			if r.kind != outcomeAnswer {
				return Outcome{}, r
			}
			outcome := classifyAccess(r.resp.Object)
			if id.Value.groupsUnknown() && outcome.Decision == DecisionDenied {
				outcome.Decision, outcome.Note = DecisionUnknown, groupsUnknownNote
			}
			return outcome, r
		})
	}
	multi := scope.mode == scopeProject || scope.mode == scopeAllNamespaces
	// A failure that stops the reviews, in either fan-out, is the run's
	// error and no row is returned. When the time limit, a stopped command
	// or lost access to the cluster ends the reviews, the progress counts
	// both fan-outs: answered is the number of reviews answered before
	// this fan-out, and total the reviews of both. The time limit error
	// also says how to ask in fewer namespaces (see askLess).
	fanOutError := func(failure *fanOutFailure, answered, total int) error {
		if failure.Kind == outcomeTerminal && failure.Status == 403 {
			return whoCanSARRefusal(clusterID)
		}
		if failure.Kind == outcomeNoClusterAccess {
			return failure.Err.WithMessage(clusterAccessChangedMessage(answered+failure.Evaluated, total))
		}
		if !failure.Ended {
			return failure.Err
		}
		return clierr.New(clierr.CodeGeneric, endedMessage(ctx, answered+failure.Evaluated, total))
	}
	// One review per candidate: in the namespace of -n, else with the empty
	// namespace, the cluster-wide question, which --project and
	// --all-namespaces ask first.
	ns := ""
	if scope.mode == scopeNamespace {
		ns = scope.Namespace
	}
	specs := make([]rowSpec, 0, len(cands))
	for ci := range cands {
		specs = append(specs, rowSpec{cand: ci, namespace: ns})
	}
	rows, failure := ask(specs)
	if failure != nil {
		return runtime.Result{}, fanOutError(failure, 0, len(specs))
	}
	if multi {
		// A cluster-wide answer that allows with no evaluation error is a
		// grant in every namespace and ends the subject's questions. Any
		// other subject is asked in each namespace of the RoleBindings that
		// name it. In any other namespace RBAC answers as for the
		// cluster-wide question, apart from a RoleBinding that names one of
		// the subject's groups, whose grant is on the group's row.
		var more []rowSpec
		answered := 0
		for ci, m := range rows {
			if m.Source == MemberAuthorizer {
				answered++
			}
			if m.Source == MemberAuthorizer && m.Value.Decision == DecisionAllowed && m.Value.EvaluationError == "" {
				continue
			}
			for _, ns := range cands[ci].Namespaces {
				more = append(more, rowSpec{cand: ci, namespace: ns})
			}
		}
		moreRows, failure := ask(more)
		if failure != nil {
			return runtime.Result{}, fanOutError(failure, answered, len(specs)+len(more))
		}
		specs, rows = append(specs, more...), append(rows, moreRows...)
	}
	out.Rollup.Candidates, out.Rollup.Rows = len(cands), len(rows)
	byCandidate := make([][]subjectRow, len(cands))
	for i, m := range rows {
		spec := specs[i]
		cand := cands[spec.cand]
		id := identities[spec.cand].Value
		row := newSubjectRow(cand, id, m)
		if multi {
			row.Namespace = spec.namespace
			if spec.namespace == "" {
				row.Namespace = "*"
			}
		}
		if m.Source == MemberAuthorizer {
			out.Rollup.Evaluated++
			row.Decision, row.Reason, row.Note, row.EvaluationError = m.Value.Decision, m.Value.Reason, m.Value.Note, m.Value.EvaluationError
			if row.Decision == DecisionAllowed && row.EvaluationError != "" {
				// Allowed stays allowed (one authorizer said yes); the
				// error another authorizer reported is a warning, as in
				// every access command.
				where := ""
				switch {
				case multi && spec.namespace == "":
					where = " cluster-wide"
				case multi:
					where = " in " + spec.namespace
				}
				warnings = append(warnings, fmt.Sprintf("the authorizer reported an evaluation error for %s%s: %s", cand.Name, where, row.EvaluationError))
			}
		} else {
			row.Decision = DecisionUnknown
			out.Rollup.Issues++
		}
		if cand.Fixed {
			row.Note = joinNotes(fixedMastersNote, row.Note)
		} else {
			row.Via = []string{"direct"}
		}
		if cachedGroup(cand) && members[cand.Name] != nil {
			row.KnownMembers = members[cand.Name]
		}
		if cand.Kind == KindUser && id.Subject.ID != "" {
			for _, g := range groupCands {
				if slices.Contains(members[g.Name], id.Subject.ID) {
					row.Via = append(row.Via, "group "+g.Name)
				}
			}
		}
		switch row.Decision {
		case DecisionAllowed:
			out.Rollup.Allowed++
		case DecisionDenied:
			out.Rollup.Denied++
		default:
			out.Rollup.Unknown++
			if m.Source == MemberAuthorizer && m.Value.Note == groupsUnknownNote {
				out.Rollup.GroupsUnknown++
			}
		}
		byCandidate[spec.cand] = append(byCandidate[spec.cand], row)
	}
	for _, group := range byCandidate {
		for _, r := range group {
			if groupsUnknownOnly(r) && !slices.Contains(out.GroupsUnknown, r.Name) {
				out.GroupsUnknown = append(out.GroupsUnknown, r.Name)
			}
			if showDenied || (r.Decision != DecisionDenied && !groupsUnknownOnly(r)) {
				out.Subjects = append(out.Subjects, r)
			}
		}
	}
	out.ResultSource = deriveSource(rows)
	exit := 0
	if out.Rollup.Issues > 0 || out.Rollup.Unknown > out.Rollup.GroupsUnknown {
		exit = exitUnknown
	}
	text := whoCanText(out, showDenied, clusterWide)
	if clusterWide {
		out.Note = withClusterWideNote(out.Note, whoCanSelectors)
	}
	out.Note = withWhoCanScopeNote(out.Note, out.Scope)
	return runtime.Result{Kind: "AccessSubjects", Data: out, ExitStatus: exit, Warnings: warnings, Text: text.Marked()}, nil
}

// newSubjectRow is the row of one candidate before its decision: the subject
// as the binding names it, with the id, display name and username of the
// Rancher user the CLI read, empty for any other subject.
func newSubjectRow(cand candidate, id candidateIdentity, m member[Outcome]) subjectRow {
	return subjectRow{Kind: cand.Kind, Name: cand.Name, ID: id.Subject.ID, DisplayName: id.Subject.DisplayName, Username: id.Subject.Username,
		Source: m.Source, Issue: m.Issue, GroupsFrom: id.GroupsFrom, Via: []string{}, KnownMembers: []string{}}
}

// groupsUnknownOnly reports whether a row is unknown for the one reason
// that the subject's groups are unknown: a denied answer that proves
// nothing, no request issue and no evaluation error.
func groupsUnknownOnly(r subjectRow) bool {
	return r.Decision == DecisionUnknown && r.Issue == nil && r.EvaluationError == "" && r.Note == groupsUnknownNote
}

// indexKeys are the fan-out keys for n slice positions: decimal indexes,
// so no subject name can ever split or collide with a key.
func indexKeys(n int) []string {
	keys := make([]string, n)
	for i := range n {
		keys[i] = strconv.Itoa(i)
	}
	return keys
}

func atoi(key string) int {
	i, err := strconv.Atoi(key)
	if err != nil {
		panic("fan-out key is not an index: " + key)
	}
	return i
}

// acquisitionIssue classifies a failed identity read of one candidate: the
// candidate's own request issue (degradable), unless the context is
// already dead, which is terminal like everywhere else.
func acquisitionIssue(ctx context.Context, err error) reviewResult {
	ce := clierr.From(err)
	if ctx.Err() != nil {
		return reviewResult{kind: outcomeTerminal, err: ce}
	}
	return reviewResult{kind: outcomeDegradable, err: ce}
}

func joinNotes(a, b string) string {
	if b == "" {
		return a
	}
	return a + "; " + b
}

// whoCanSARRefusal is the authorizer refusing the caller's
// SubjectAccessReview: the caller lacks the create right there.
func whoCanSARRefusal(clusterID string) *clierr.Error {
	where := "cluster " + clusterID
	if clusterID == engine.LocalCluster {
		where = "the management cluster"
	}
	return clierr.New(clierr.CodeRBAC,
		fmt.Sprintf("cannot ask the authorizer about other subjects on %s: you lack create subjectaccessreviews there; the answer cannot be computed without it", where)).
		WithHintCommand(clierr.NewCommand("get globalroles"))
}

// cachedGroup reports whether Rancher may hold members for a candidate
// group. It caches the principals of identity-provider groups only, never
// Kubernetes' own system: groups (which every cluster's bootstrap bindings
// name), and the fixed system:masters row's members are not visible to the
// CLI at all: a cached principal that happens to carry that name is not
// evidence of them. Such a group still gets its own decision, just no
// members under it and no membership request spent on it.
func cachedGroup(c candidate) bool {
	return c.Kind == KindGroup && !c.Fixed && !strings.HasPrefix(c.Name, "system:")
}

// whoCanText renders the question, then the allowed rows, then the
// unknown rows that carry an issue or an evaluation error, then one folded
// line for the subjects whose groups are unknown, then (with --show-denied)
// the denied rows or their count, then the source line. Authored text is
// plain ASCII; names and reasons are printed verbatim.
func whoCanText(out subjectsResult, showDenied, clusterWide bool) clierr.Filtered {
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
	b.Printf("who can %s %s%s\n", out.Question.Verb, target, where)
	if out.Note != "" {
		b.Printf("  note: %s\n", runtime.FilterRemedies(out.Note))
	}
	if clusterWide {
		b.Printf("  note: %s\n", clusterWideNote(whoCanSelectors))
	}
	// The answer for a project with no namespaces asks nothing and has no
	// note about what was asked.
	if n := whoCanScopeNote(out.Scope); n != "" && out.Rollup.Rows > 0 {
		b.Printf("  note: %s\n", n)
	}
	multi := out.Scope.Project != "" || out.Scope.AllNamespaces
	var shown []subjectRow
	groupsUnknown := out.GroupsUnknown
	hiddenDenied := 0
	if !showDenied {
		hiddenDenied = out.Rollup.Denied
	}
	for _, r := range out.Subjects {
		if !groupsUnknownOnly(r) {
			shown = append(shown, r)
		}
	}
	slices.SortStableFunc(shown, func(x, y subjectRow) int { return decisionRank(x.Decision) - decisionRank(y.Decision) })
	header := []string{"KIND", "NAME", "DISPLAY NAME", "USERNAME", "DECISION", "VIA"}
	if multi {
		header = []string{"KIND", "NAME", "DISPLAY NAME", "USERNAME", "NAMESPACE", "DECISION", "VIA"}
	}
	fixedShown := false
	cells := make([][]string, 0, len(shown))
	for _, r := range shown {
		via := strings.Join(r.Via, ", ")
		note := r.Note
		// The fixed candidate's note is long enough to break the table: the
		// cell says "fixed" and the note is printed once, under the table.
		if rest, ok := strings.CutPrefix(note, fixedMastersNote); ok {
			fixedShown = true
			via = strings.TrimSpace(via + " fixed")
			note = strings.TrimPrefix(rest, "; ")
		}
		if note != "" {
			via = strings.TrimSpace(via + " (" + note + ")")
		}
		if r.EvaluationError != "" {
			via = strings.TrimSpace(via + " (evaluation error: " + r.EvaluationError + ")")
		}
		if r.Issue != nil {
			via = strings.TrimSpace(via + fmt.Sprintf(" (%s: %s)", r.Issue.Code, r.Issue.Message))
		}
		row := []string{string(r.Kind), r.Name, r.DisplayName, r.Username, string(r.Decision), via}
		if multi {
			row = []string{string(r.Kind), r.Name, r.DisplayName, r.Username, r.Namespace, string(r.Decision), via}
		}
		cells = append(cells, row)
	}
	if len(shown) > 0 {
		lines := tableLines("  ", header, cells)
		b.Write(lines[0])
		b.WriteString("\n")
		for i, r := range shown {
			b.Write(lines[i+1])
			b.WriteString("\n")
			if len(r.KnownMembers) > 0 {
				b.Printf("  known members: %s\n", output.FilterValue(strings.Join(r.KnownMembers, ", ")))
			}
		}
		if fixedShown {
			b.Printf("  fixed: %s\n", strings.TrimPrefix(fixedMastersNote, "fixed candidate: "))
		}
	}
	if len(groupsUnknown) > 0 {
		b.Printf("  %d subject(s) with unknown groups could not be ruled out: %s\n", len(groupsUnknown), output.FilterValue(strings.Join(groupsUnknown, ", ")))
	}
	if hiddenDenied > 0 {
		b.Printf("  %d denied not shown; pass --show-denied to list them\n", hiddenDenied)
	}
	b.WriteString(rowsAreClusterRBACLine())
	b.Printf("source: %s | identity: %s\n", out.ResultSource, out.Identity)
	return b.Filtered()
}

func decisionRank(d Decision) int {
	switch d {
	case DecisionAllowed:
		return 0
	case DecisionUnknown:
		return 1
	default:
		return 2
	}
}
