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
// Any verb on the whole resource has a cluster-wide form: a review with no
// namespace, which Kubernetes reads as every namespace at once and which a
// ClusterRoleBinding allows and a RoleBinding never does (the question
// kubectl auth can-i --all-namespaces asks). A named object is in one
// namespace and needs a selector. It reports whether the question is the
// cluster-wide one; ref is nil for a non-resource URL, which has no
// namespace.
func askClusterWide(ref *ResourceRef, scope Scope, p parsedCan) (bool, error) {
	if ref == nil || !ref.Namespaced || scope.mode != scopeCluster {
		return false, nil
	}
	if p.name != "" {
		return false, clierr.New(clierr.CodeValidation,
			fmt.Sprintf("%s %s/%s needs a namespace: a named object is in one namespace; add %s", p.question.Verb, p.resource, p.name, p.scope.selectorAdvice()))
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

// withClusterWideNote adds the note of a cluster-wide question to the JSON
// note of its answer, after any other note and separated from it by "; ": the
// JSON of the answer must say what was counted, as the text line does.
func withClusterWideNote(note string, f scopeFlags) string {
	if note == "" {
		return clusterWideNote(f)
	}
	return note + "; " + clusterWideNote(f)
}

// clusterWideDesc is the sentence of the three commands' descriptions about
// a question on a namespaced resource with no namespace selector.
func clusterWideDesc(f scopeFlags) string {
	return "A question about a namespaced resource with no namespace selector is asked cluster-wide, whatever the verb: one " +
		"review with no namespace, as kubectl auth can-i --all-namespaces asks it, and the answer counts only RBAC grants made through a " +
		"ClusterRoleBinding (apart from the system:masters group, which the apiserver allows before RBAC is consulted), " +
		"never a RoleBinding in a namespace. In the JSON, for a namespaced resource, a data.scope " +
		"with no namespace, project or allNamespaces is that question. A named object needs " + f.selectorAdvice() + "."
}

// clusterWideFlagText ends the description of --namespace of a question
// command: what omitting every namespace selector means.
const clusterWideFlagText = "omit for the cluster-wide question"
