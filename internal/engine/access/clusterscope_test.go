package access

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// The expected texts are written out here, never built by the code under
// test: a change of wording must fail the table.
const (
	wantNoteStart = "this answer counts only RBAC grants made cluster-wide, through a ClusterRoleBinding, " +
		"apart from the system:masters group, which the apiserver allows before RBAC is consulted; " +
		"a RoleBinding grants in one namespace and is not counted; to ask in a namespace, add "
	wantFooterStart = "  rows are the cluster's own RBAC answer, apart from the fixed system:masters row; to reach the cluster through Rancher a user also needs " +
		"a Rancher binding that lets the user in, such as a ClusterRoleTemplateBinding, a ProjectRoleTemplateBinding or a GlobalRoleBinding"
	wantFooterCommand = "access clusters --as <user-id>"
	wantProxyRefusal  = "; Rancher refuses the user before the cluster's own RBAC is asked"
)

type answerKind int

const (
	answerDenied answerKind = iota
	answerAllowed
	answerUnknown
)

// String names the answer in a subtest name: a failure says which answer
// broke.
func (a answerKind) String() string {
	switch a {
	case answerAllowed:
		return "allowed"
	case answerUnknown:
		return "unknown"
	}
	return "denied"
}

// TestAnswerKindNamesItself asserts a subtest name says which answer the case
// asked for, never a number.
func TestAnswerKindNamesItself(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "denied", answerDenied.String())
	assert.Equal(t, "allowed", answerAllowed.String())
	assert.Equal(t, "unknown", answerUnknown.String())
}

// answerStatus is the status of the scripted review for an answer; unknown
// is an evaluation error, the one case where the server decides nothing.
func answerStatus(a answerKind) map[string]any {
	switch a {
	case answerAllowed:
		return map[string]any{"allowed": true, "reason": explainReason}
	case answerUnknown:
		return map[string]any{"allowed": false, "evaluationError": "webhook unreachable"}
	}
	return map[string]any{"allowed": false, "reason": ""}
}

// clusterScopeCommand runs one question command with one scripted answer:
// one table reads every command the same way. advice is the selector
// list the command's note and refusal name, written out.
type clusterScopeCommand struct {
	name      string
	advice    string
	selectors scopeFlags
	describe  runtime.Descriptor
	run       func(t *testing.T, a answerKind, flags map[string]string, args ...string) (runtime.Result, []engine.ReviewRequest, error)
}

func clusterScopeCommands() []clusterScopeCommand {
	return []clusterScopeCommand{
		{
			name: "access can", advice: "-n or --project", selectors: canSelectors, describe: NewCan(nil, nil, nil).Describe(),
			run: func(t *testing.T, a answerKind, flags map[string]string, args ...string) (runtime.Result, []engine.ReviewRequest, error) {
				t.Helper()
				f := canFactory("user-vwq4j", scripted{resp: review(engine.ReviewSelfSubjectAccess, answerStatus(a))})
				res, err := NewCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(flags, args...), nil)
				return res, f.caller.Reviews, err
			},
		},
		{
			name: "access who-can", advice: "-n, --project, or --all-namespaces", selectors: whoCanSelectors, describe: NewWhoCan(nil, nil, nil).Describe(),
			run: func(t *testing.T, a answerKind, flags map[string]string, args ...string) (runtime.Result, []engine.ReviewRequest, error) {
				t.Helper()
				serialFanOut(t)
				f := whoCanFactory(scripted{resp: review(engine.ReviewSubjectAccess, answerStatus(a))})
				res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(flags, args...), nil)
				return res, f.caller.Reviews, err
			},
		},
		{
			name: "access explain", advice: "-n", selectors: explainSelectors, describe: NewExplain(nil, nil, nil).Describe(),
			run: func(t *testing.T, a answerKind, flags map[string]string, args ...string) (runtime.Result, []engine.ReviewRequest, error) {
				t.Helper()
				f, local := explainFixtures(scripted{resp: review(engine.ReviewSelfSubjectAccess, answerStatus(a))})
				res, err := NewExplain(f, attrRootsFor(local), local).(runtime.ReadCommand).Execute(t.Context(), canInput(flags, args...), nil)
				return res, f.caller.Reviews, err
			},
		},
	}
}

// questionOver builds access can or access explain over the fixtures and
// returns the selector advice its note names.
func questionOver(name string, f *fakeFactory, local *fakeClient) (runtime.Command, string) {
	if name == "access explain" {
		return NewExplain(f, attrRootsFor(local), local), "-n"
	}
	return NewCan(f, attrRootsFor(local), local), "-n or --project"
}

// jsonNote is data.note of an answer, read from its JSON.
func jsonNote(t *testing.T, res runtime.Result) string {
	t.Helper()
	b, err := json.Marshal(res.Data)
	require.NoError(t, err)
	var data struct {
		Note string `json:"note"`
	}
	require.NoError(t, json.Unmarshal(b, &data))
	return data.Note
}

func firstLine(text string) string {
	first, _, _ := strings.Cut(text, "\n")
	return first
}

// TestClusterScopeSaysTheSameInEveryCommand asserts access can, access
// who-can and access explain give one answer to a question about a
// namespaced resource with no namespace selector: every verb the commands
// offer is asked cluster-wide (one review with no namespace, as kubectl
// auth can-i --all-namespaces asks it) and says so in the first line, never
// "in all namespaces"; a denied or unknown answer carries the one note of
// what a cluster-wide answer counts (access who-can always carries it), in
// the text and in data.note; and a named object is refused with the
// selectors the command takes.
func TestClusterScopeSaysTheSameInEveryCommand(t *testing.T) {
	for _, cmd := range clusterScopeCommands() {
		wantNote := "  note: " + wantNoteStart + cmd.advice + "\n"
		for _, answer := range []answerKind{answerDenied, answerUnknown} {
			for _, verb := range ResourceVerbs {
				t.Run(fmt.Sprintf("%s %s answer %s", cmd.name, verb, answer), func(t *testing.T) {
					res, reviews, err := cmd.run(t, answer, nil, verb, "pods")
					require.NoError(t, err)
					require.Greater(t, len(reviews), 1)
					for _, r := range reviews[1:] {
						ra, _, _ := unstructured.NestedMap(r.Object.Object, "spec", "resourceAttributes")
						assert.NotContains(t, ra, "namespace", "a cluster-wide question is asked with no namespace")
					}
					assert.Contains(t, firstLine(res.Text), " "+verb+" pods cluster-wide on c-phmj7")
					assert.NotContains(t, res.Text, "all namespaces")
					assert.Contains(t, res.Text, wantNote)
					assert.Contains(t, jsonNote(t, res), wantNoteStart+cmd.advice, "the JSON note says what a cluster-wide answer counts")
				})
			}
		}
		t.Run(cmd.name+" list allowed", func(t *testing.T) {
			res, _, err := cmd.run(t, answerAllowed, nil, "list", "pods")
			require.NoError(t, err)
			assert.Contains(t, res.Text, " list pods cluster-wide on c-phmj7\n")
			if cmd.name != "access who-can" {
				assert.NotContains(t, res.Text, "counts only RBAC grants made cluster-wide", "an allowed answer needs no caveat")
				assert.NotContains(t, jsonNote(t, res), "counts only RBAC grants made cluster-wide", "nor does its JSON note")
			} else {
				assert.Contains(t, jsonNote(t, res), wantNoteStart+cmd.advice, "who-can always carries the note")
			}
		})
		for _, args := range [][]string{{"get", "pods/web"}, {"list", "pods/web"}, {"delete", "pods/web"}} {
			t.Run(cmd.name+" refuses "+strings.Join(args, " "), func(t *testing.T) {
				_, reviews, err := cmd.run(t, answerDenied, nil, args...)
				require.ErrorContains(t, err, args[0]+" pods/web needs a namespace: a named object is in one namespace; add "+cmd.advice)
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.LessOrEqual(t, len(reviews), 1, "at most the caller preflight ran")
			})
		}
		t.Run(cmd.name+" in a namespace", func(t *testing.T) {
			res, _, err := cmd.run(t, answerDenied, map[string]string{"namespace": "team-a"}, "list", "pods")
			require.NoError(t, err)
			assert.NotContains(t, res.Text, "cluster-wide")
			assert.NotContains(t, res.Text, "counts only RBAC grants made")
			assert.NotContains(t, jsonNote(t, res), "counts only RBAC grants made")
		})
		t.Run(cmd.name+" a cluster-scoped resource", func(t *testing.T) {
			res, _, err := cmd.run(t, answerDenied, nil, "get", "nodes")
			require.NoError(t, err)
			assert.NotContains(t, res.Text, "cluster-wide")
			assert.NotContains(t, res.Text, "counts only RBAC grants made")
		})
	}
}

// TestClusterWideNoteFollowsAnyOtherNote asserts the JSON note of a
// cluster-wide answer of access can and access explain that already has a
// note (a denial for a subject whose groups are unknown) keeps it and adds
// the cluster-wide note after it, joined with "; ".
func TestClusterWideNoteFollowsAnyOtherNote(t *testing.T) {
	t.Parallel()
	const user = "system:kube-controller-manager"
	denied := review(engine.ReviewSubjectAccess, map[string]any{"allowed": false})
	t.Run("access can", func(t *testing.T) {
		t.Parallel()
		f := canFactory("user-vwq4j", scripted{resp: denied})
		f.impersonated = map[string]*fakeClient{user: {script: []scripted{{resp: whoamiResp("user-vwq4j")}}}}
		res, err := NewCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"as": user}, "get", "pods"), nil)
		require.NoError(t, err)
		assert.Equal(t, groupsUnknownNote+"; "+wantNoteStart+"-n or --project", jsonNote(t, res))
	})
	t.Run("access explain", func(t *testing.T) {
		t.Parallel()
		f, local := explainFixtures(scripted{resp: denied})
		f.impersonated = map[string]*fakeClient{user: {script: []scripted{{resp: whoamiResp("user-vwq4j")}}}}
		res, err := NewExplain(f, attrRootsFor(local), local).(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"as": user}, "get", "pods"), nil)
		require.NoError(t, err)
		assert.Equal(t, groupsUnknownNote+"; "+wantNoteStart+"-n", jsonNote(t, res))
	})
}

// TestUnknownAnswerFirstLineSaysNotDecided asserts the first line of an unknown
// answer of access can and access explain names the case: the authorizer
// returned an evaluation error and nothing was decided.
func TestUnknownAnswerFirstLineSaysNotDecided(t *testing.T) {
	for _, cmd := range clusterScopeCommands() {
		if cmd.name == "access who-can" {
			continue
		}
		t.Run(cmd.name, func(t *testing.T) {
			res, _, err := cmd.run(t, answerUnknown, nil, "list", "pods")
			require.NoError(t, err)
			assert.Equal(t, "unknown  not decided: whether you can list pods cluster-wide on c-phmj7", firstLine(res.Text))
		})
	}
}

// TestClusterWideAsksAboutAnotherSubject asserts a cluster-wide question
// about a named user says the same through a SubjectAccessReview: a denied
// answer of a user whose cached groups were not read is unknown, and the
// first line says the server said no without them.
func TestClusterWideAsksAboutAnotherSubject(t *testing.T) {
	const wantLine = "unknown  denied without the user's groups (not final): whether u-abc12 display (u-abc12) can list pods cluster-wide on c-phmj7"
	for _, name := range []string{"access can", "access explain"} {
		t.Run(name, func(t *testing.T) {
			f := canFactory("user-vwq4j", sarSubject(false))
			f.impersonated = refusedImpersonation()
			local := subjectLocal(groupsRefused)
			cmd, advice := questionOver(name, f, local)
			res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"as": "u-abc12"}, "list", "pods"), nil)
			require.NoError(t, err)
			assert.Equal(t, 13, res.ExitStatus)
			assert.Equal(t, wantLine, firstLine(res.Text))
			assert.Contains(t, res.Text, "  note: "+wantNoteStart+advice+"\n")
		})
	}
}

// TestRefusedUserIsNotAskedClusterWide asserts a user Rancher's proxy
// refuses cluster access gets a denial that says Rancher refused the user:
// no access review was sent to the cluster; the first line has no
// "cluster-wide" and there is no note about what a cluster-wide answer
// counts.
func TestRefusedUserIsNotAskedClusterWide(t *testing.T) {
	for _, name := range []string{"access can", "access explain"} {
		t.Run(name, func(t *testing.T) {
			noAccess := &fakeClient{script: []scripted{{resp: http403("")}}}
			f := canFactory("user-vwq4j")
			f.impersonated = map[string]*fakeClient{"u-abc12": noAccess}
			local := localWith("u-abc12")
			local.Lists["clusterroletemplatebindings|c-phmj7|"] = &unstructured.UnstructuredList{}
			local.Lists["projectroletemplatebindings||"] = &unstructured.UnstructuredList{}
			cmd, _ := questionOver(name, f, local)
			res, err := cmd.(runtime.ReadCommand).Execute(t.Context(), canInput(map[string]string{"as": "u-abc12"}, "list", "pods"), nil)
			require.NoError(t, err)
			assert.Equal(t, 12, res.ExitStatus)
			assert.Equal(t, "denied  u-abc12 display (u-abc12) cannot list pods on c-phmj7", firstLine(res.Text))
			assert.NotContains(t, res.Text, "cluster-wide")
			assert.Contains(t, res.Text, wantProxyRefusal)
		})
	}
}

// TestEmptyProjectAsksNothing asserts a project with no namespaces says no
// question was asked in access can, and that access who-can still ends with
// the line about the cluster's RBAC.
func TestEmptyProjectAsksNothing(t *testing.T) {
	f := canFactory("user-vwq4j")
	f.caller.Lists["namespaces||field.cattle.io/projectId=p-empty"] = &unstructured.UnstructuredList{}
	res, err := NewCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-empty", "Empty"), canInput(map[string]string{"project": "p-empty"}, "list", "pods"), nil)
	require.NoError(t, err)
	assert.Equal(t, "unknown  no question was asked: whether you can list pods in project p-empty on c-phmj7", firstLine(res.Text))

	g := whoCanFactory()
	res, err = NewWhoCan(g, attrRootsFor(g.caller), g.caller).(runtime.ReadCommand).Execute(projectContext(t, g.caller, "p-empty", "Empty"), canInput(map[string]string{"project": "p-empty"}, "list", "pods"), nil)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSuffix(res.Text, "\n"), "\n")
	require.GreaterOrEqual(t, len(lines), 2, res.Text)
	assert.Contains(t, lines[len(lines)-2], wantFooterStart)
}

// TestWhoCanAllNamespacesKeepsItsLabel asserts a question asked about every
// namespace still says so: the cluster-wide label is for the question with
// no namespace selector. The note under the first line, and the same words
// in data.note, say what -A asked: each subject cluster-wide and in the
// namespaces where a RoleBinding names it. The note of the cluster-wide
// question is not there.
func TestWhoCanAllNamespacesKeepsItsLabel(t *testing.T) {
	serialFanOut(t)
	f := whoCanFactory(sarAnswer(false, ""))
	res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(t.Context(), fakeInput{
		strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true}, args: []string{"list", "pods"}}, nil)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(res.Text, "who can list pods in all namespaces on c-phmj7\n  note: "+allNamespacesNote()+"\n"), res.Text)
	assert.Equal(t, allNamespacesNote(), jsonNote(t, res))
	assert.NotContains(t, res.Text, clusterWideNote(whoCanSelectors))
}

// TestQuestionDescriptorsShareTheClusterScopeText asserts the three
// commands describe the cluster scope in the same words, name the
// selectors each takes, and declare the flags those selectors name.
func TestQuestionDescriptorsShareTheClusterScopeText(t *testing.T) {
	t.Parallel()
	for _, cmd := range clusterScopeCommands() {
		d := cmd.describe
		assert.Contains(t, d.Desc, "is asked cluster-wide, whatever the verb: one review with no namespace, as kubectl auth can-i --all-namespaces asks it", cmd.name)
		assert.Contains(t, d.Desc, "counts only RBAC grants made through a ClusterRoleBinding (apart from the system:masters group, which the apiserver allows before RBAC is consulted), never a RoleBinding in a namespace", cmd.name)
		assert.Contains(t, d.Desc, "for a namespaced resource, a data.scope with no namespace, project or allNamespaces is that question", cmd.name)
		assert.Contains(t, d.Desc, "A named object needs "+cmd.advice+".", cmd.name)
		names := map[string]runtime.ArgSpec{}
		for _, f := range d.Flags {
			names[f.Name] = f
		}
		assert.Contains(t, names["namespace"].Desc, "; omit for the cluster-wide question", cmd.name)
		_, hasProject := names["project"]
		_, hasAll := names["all-namespaces"]
		assert.Equal(t, cmd.selectors.takesProject, hasProject, cmd.name+" --project")
		assert.Equal(t, cmd.selectors.allowAll, hasAll, cmd.name+" --all-namespaces")
	}
}

// TestSelectorAdviceListsTheSelectorsACommandTakes asserts the three
// spellings of the advice.
func TestSelectorAdviceListsTheSelectorsACommandTakes(t *testing.T) {
	t.Parallel()
	for _, cmd := range clusterScopeCommands() {
		assert.Equal(t, cmd.advice, cmd.selectors.selectorAdvice(), cmd.name)
	}
}

// TestUnknownDecisionWordsNameTheCase asserts the words before the subject
// of an unknown answer: why nothing was decided.
func TestUnknownDecisionWordsNameTheCase(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		source ResultSource
		note   string
		want   string
	}{
		"evaluation error": {SourceAuthorizer, "", "not decided: whether "},
		"groups unknown":   {SourceAuthorizer, "groups unknown", "denied without the user's groups (not final): whether "},
		"mixed rows":       {SourceMixed, "", "not decided: whether "},
		"request issues":   {SourceRequest, "", "not decided: whether "},
		"empty project":    {SourceScopeDiscovery, "project p has no namespaces on cluster c", "no question was asked: whether "},
	} {
		before, phrase := decisionWords(DecisionUnknown, tc.source, tc.note)
		assert.Equal(t, tc.want, before, name)
		assert.Equal(t, "can", phrase, name)
	}
	before, phrase := decisionWords(DecisionDenied, SourceAuthorizer, "")
	assert.Equal(t, "", before)
	assert.Equal(t, "cannot", phrase)
}

// TestWhoCanSaysItsRowsAreTheClusterRBACAnswer asserts every shape of the
// who-can text, whatever the scope, ends with the line that says a row is
// the cluster's own RBAC answer and what a user also needs to reach the
// cluster through Rancher, and that the JSON note does not carry it.
func TestWhoCanSaysItsRowsAreTheClusterRBACAnswer(t *testing.T) {
	for name, in := range map[string]fakeInput{
		"cluster-wide":  canInput(nil, "list", "pods"),
		"a namespace":   canInput(map[string]string{"namespace": "team-a"}, "get", "pods"),
		"a project":     canInput(map[string]string{"project": "p-cvrp4"}, "get", "pods"),
		"all":           {strs: map[string]string{"cluster": "prod"}, bools: map[string]bool{"all-namespaces": true}, args: []string{"get", "pods"}},
		"non-resource":  canInput(map[string]string{"non-resource-url": "/healthz"}, "get"),
		"cluster-scope": canInput(nil, "get", "nodes"),
	} {
		t.Run(name, func(t *testing.T) {
			serialFanOut(t)
			f := whoCanFactory(sarAnswer(false, ""))
			ctx := t.Context()
			if name == "a project" {
				ctx = projectContext(t, f.caller, "p-cvrp4", "Team")
			}
			res, err := NewWhoCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(ctx, in, nil)
			require.NoError(t, err)
			lines := strings.Split(strings.TrimSuffix(res.Text, "\n"), "\n")
			require.GreaterOrEqual(t, len(lines), 3, res.Text)
			footer := lines[len(lines)-2]
			assert.True(t, strings.HasPrefix(footer, wantFooterStart), footer)
			assert.Contains(t, footer, "; to see whether Rancher lets a user in, run: ")
			assert.Contains(t, footer, wantFooterCommand)
			assert.Equal(t, "source: authorizer | identity: subjectAccessReview", lines[len(lines)-1])
			assert.NotContains(t, decodeSubjects(t, res).Note, "own RBAC answer", "the JSON note is unchanged")
		})
	}
}

// TestWhoCanDescriptorSaysExitZeroIsNotEveryRowAnswered asserts the who-can
// description tells a reader that a denied answer for a user the CLI could
// not read is unknown while an allowed answer stands, and that exit 0 does
// not mean every row was answered.
func TestWhoCanDescriptorSaysExitZeroIsNotEveryRowAnswered(t *testing.T) {
	t.Parallel()
	desc := NewWhoCan(nil, nil, nil).Describe().Desc
	assert.Contains(t, desc, "is unknown when denied, never denied, and an allowed answer stands")
	assert.Contains(t, desc, "exit 0 does not mean every row was answered")
	assert.Contains(t, desc, "Rows are the cluster's own RBAC answer, apart from the fixed system:masters row: to reach the cluster through Rancher a user also needs a Rancher binding that lets the user in, "+
		"such as a ClusterRoleTemplateBinding, a ProjectRoleTemplateBinding or a GlobalRoleBinding, and `rancher access clusters --as <user-id>` shows whether Rancher lets that user in.")
}

// TestProjectQuestionIsNotClusterWide asserts a question about the
// namespaces of a project is not the cluster-wide question: no label on the
// first line and no note about what a cluster-wide answer counts. The
// who-can note about what --project asked says "cluster-wide" for the rows
// with namespace "*".
func TestProjectQuestionIsNotClusterWide(t *testing.T) {
	serialFanOut(t)
	f := canFactory("user-vwq4j", scripted{resp: sar(false, "")})
	res, err := NewCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-cvrp4", "Team"), canInput(map[string]string{"project": "p-cvrp4"}, "get", "pods"), nil)
	require.NoError(t, err)
	assert.Contains(t, firstLine(res.Text), " in project p-cvrp4 on c-phmj7")
	assert.NotContains(t, res.Text, "cluster-wide")
	assert.NotContains(t, res.Text, "counts only RBAC grants made")

	g := whoCanFactory(sarAnswer(false, ""))
	res, err = NewWhoCan(g, attrRootsFor(g.caller), g.caller).(runtime.ReadCommand).Execute(projectContext(t, g.caller, "p-cvrp4", "Team"), canInput(map[string]string{"project": "p-cvrp4"}, "get", "pods"), nil)
	require.NoError(t, err)
	assert.Contains(t, firstLine(res.Text), " in project p-cvrp4 on c-phmj7")
	assert.NotContains(t, firstLine(res.Text), "cluster-wide")
	assert.NotContains(t, res.Text, clusterWideNote(whoCanSelectors))
	assert.NotContains(t, res.Text, "counts only RBAC grants made")
}

// TestProjectRowsNameTheirCause asserts the first line of an unknown project
// answer says only that nothing was decided, and each unknown namespace
// carries its cause on its own line: a request issue, an evaluation error, or
// the denial without the groups of the user.
func TestProjectRowsNameTheirCause(t *testing.T) {
	t.Run("request issue and mixed sources", func(t *testing.T) {
		serialFanOut(t)
		f := canFactory("user-vwq4j",
			scripted{resp: sar(true, "RBAC: allowed by RoleBinding \"a\" of ClusterRole \"b\" to User \"c\"")},
			scripted{resp: engine.ReviewResponse{Status: 503, Mapped: clierr.Retryable(clierr.CodeGeneric, "POST selfsubjectaccessreviews: 503 Service Unavailable")}},
		)
		res, err := NewCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-cvrp4", "Team"), canInput(map[string]string{"project": "p-cvrp4"}, "get", "pods"), nil)
		require.NoError(t, err)
		assert.Equal(t, "unknown  not decided: whether you can get pods in project p-cvrp4 on c-phmj7", firstLine(res.Text))
		assert.Contains(t, res.Text, "team-b                   unknown  (GENERIC: POST selfsubjectaccessreviews: 503 Service Unavailable)\n")
	})
	t.Run("denied without the groups", func(t *testing.T) {
		serialFanOut(t)
		f := canFactory("user-vwq4j", sarSubject(false), sarSubject(false))
		f.impersonated = refusedImpersonation()
		local := subjectLocal(groupsRefused)
		res, err := newCanOver(f, local).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-cvrp4", "Team"), canInput(map[string]string{"project": "p-cvrp4", "as": "u-abc12"}, "get", "pods"), nil)
		require.NoError(t, err)
		assert.Equal(t, "unknown  not decided: whether u-abc12 display (u-abc12) can get pods in project p-cvrp4 on c-phmj7", firstLine(res.Text))
		assert.Contains(t, res.Text, "team-a                   unknown  (groups unknown)\n")
		assert.Contains(t, res.Text, "team-b                   unknown  (groups unknown)\n")
	})
	t.Run("evaluation error", func(t *testing.T) {
		serialFanOut(t)
		evalError := scripted{resp: review(engine.ReviewSelfSubjectAccess, answerStatus(answerUnknown))}
		f := canFactory("user-vwq4j", evalError, evalError)
		res, err := NewCan(f, attrRootsFor(f.caller), f.caller).(runtime.ReadCommand).Execute(projectContext(t, f.caller, "p-cvrp4", "Team"), canInput(map[string]string{"project": "p-cvrp4"}, "get", "pods"), nil)
		require.NoError(t, err)
		assert.Equal(t, "unknown  not decided: whether you can get pods in project p-cvrp4 on c-phmj7", firstLine(res.Text))
		assert.Contains(t, res.Text, "team-a                   unknown  (evaluation error: webhook unreachable)\n")
		assert.Contains(t, res.Text, "team-b                   unknown  (evaluation error: webhook unreachable)\n")
	})
}
