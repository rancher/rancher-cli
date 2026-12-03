package access

import (
	"fmt"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// clusterWideLabel is what the text of a question calls a namespaced
// resource asked with no namespace selector. The label must not read as
// "in any namespace": the question has one answer, for the cluster as a
// whole, and a RoleBinding never makes it allowed.
const clusterWideLabel = "cluster-wide"

// decisionWords returns the words of the first line of a point question's
// answer around the subject: the words before it and the verb phrase after
// it. An unknown answer is not a verb phrase; the words before the subject
// say why nothing was decided: no question was asked (a project with no
// namespaces), the server denied it without the groups of the user (so the
// denial is not final), or the answer is otherwise not decided (the lines
// that follow say how).
func decisionWords(d Decision, source ResultSource, note string) (before, phrase string) {
	switch d {
	case DecisionAllowed:
		return "", "can"
	case DecisionDenied:
		return "", "cannot"
	}
	switch {
	case source == SourceScopeDiscovery:
		return "no question was asked: whether ", "can"
	case note == groupsUnknownNote:
		return "denied without the user's groups (not final): whether ", "can"
	}
	return "not decided: whether ", "can"
}

// The selectors each question command takes besides --namespace.
var (
	canSelectors     = scopeFlags{takesProject: true}
	whoCanSelectors  = scopeFlags{allowAll: true, takesProject: true}
	explainSelectors = scopeFlags{}
)

// selectorAdvice lists the namespace selectors the command takes, as a
// refusal or a note offers them: "-n", "-n or --project", or "-n,
// --project, or --all-namespaces".
func (f scopeFlags) selectorAdvice() string {
	names := []string{"-n"}
	if f.takesProject {
		names = append(names, "--project")
	}
	if f.allowAll {
		names = append(names, "--all-namespaces")
	}
	switch len(names) {
	case 1:
		return names[0]
	case 2:
		return names[0] + " or " + names[1]
	}
	return strings.Join(names[:len(names)-1], ", ") + ", or " + names[len(names)-1]
}

// askClusterWide applies the one rule for a question about a namespaced
// resource with no namespace selector, to access can, access who-can and
// access explain.
// Only a collection verb on the whole resource has a cluster-wide form: a
// request with no namespace, which a ClusterRoleBinding allows and a
// RoleBinding never does. Any other verb, and any named object, needs a
// selector. It reports whether the question is the cluster-wide one; ref is
// nil for a non-resource URL, which has no namespace.
func askClusterWide(ref *ResourceRef, scope Scope, p parsedCan) (bool, error) {
	if ref == nil || !ref.Namespaced || scope.mode != scopeCluster {
		return false, nil
	}
	if p.name != "" || !isCollectionVerb(p.question.Verb) {
		return false, clierr.New(clierr.CodeValidation,
			fmt.Sprintf("%s %s needs a namespace: add %s", p.question.Verb, p.resource, p.scope.selectorAdvice()))
	}
	return true, nil
}

// scopeClause is the end of the first line of an answer: where the question
// was asked. A cluster-wide question says so, and an all-namespaces
// question (one review per namespace) says that.
func scopeClause(s Scope, clusterWide bool) string {
	where := " on " + s.Cluster
	switch {
	case s.Project != "":
		return " in project " + s.Project + where
	case s.Namespace != "":
		return " in " + s.Namespace + where
	case s.AllNamespaces:
		return " in all namespaces" + where
	case clusterWide:
		return " " + clusterWideLabel + where
	}
	return where
}

// clusterWideNote says what the answer to a cluster-wide question counts
// and how to ask in a namespace, with the selectors the command takes.
func clusterWideNote(f scopeFlags) string {
	return "this answer counts only RBAC grants made cluster-wide, through a ClusterRoleBinding, " +
		"apart from the system:masters group, which the apiserver allows before RBAC is consulted; " +
		"a RoleBinding grants in one namespace and is not counted; to ask in a namespace, add " + f.selectorAdvice()
}

// clusterWideDesc is the sentence of the three commands' descriptions about
// a question on a namespaced resource with no namespace selector.
func clusterWideDesc(f scopeFlags) string {
	return "A question about a namespaced resource with no namespace selector is asked cluster-wide: only list, watch and " +
		"deletecollection of the whole resource have that form, and the answer counts only RBAC grants made through a " +
		"ClusterRoleBinding (apart from the system:masters group, which the apiserver allows before RBAC is consulted), " +
		"never a RoleBinding in a namespace. In the JSON, for a namespaced resource, a data.scope " +
		"with no namespace, project or allNamespaces is that question. Any other verb, and a named object, needs " + f.selectorAdvice() + "."
}

// clusterWideFlagText ends the description of --namespace of a question
// command: what omitting every namespace selector means.
const clusterWideFlagText = "omit for the cluster-wide question"
