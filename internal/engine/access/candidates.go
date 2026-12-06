package access

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
)

// The Kubernetes RBAC bindings who-can reads its candidates from. They are
// not kind-table rows: who-can reads them as a candidate source, never as
// an operator-facing resource.
var (
	roleBindingGVR        = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"}
	clusterRoleBindingGVR = schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"}
)

// mastersGroup is included independently of bindings: the apiserver
// authorizes it before RBAC is consulted, so it is asked about on every
// question whether or not a binding names it.
const mastersGroup = "system:masters"

// candidate is one distinct binding subject, kept byte for byte. Name is
// what Kubernetes sees: the username, the group name, or
// system:serviceaccount:<namespace>:<name> for a ServiceAccount subject.
type candidate struct {
	Kind  SubjectKind
	Name  string
	Fixed bool // the system:masters row, not read from a binding
	// Namespaces lists, sorted and once each, the namespace of every
	// RoleBinding read for the scope that names the candidate itself
	// (see reviewMatchKey). A ClusterRoleBinding adds none.
	Namespaces []string
}

// candidateKey orders and deduplicates candidates by kind, then name. The
// separator cannot occur in a Kubernetes name.
func candidateKey(c candidate) string { return string(c.Kind) + "\x00" + c.Name }

// reviewMatchKey is what the Kubernetes RBAC authorizer matches a binding
// subject against in a review about a candidate (appliesToUser): a User or
// ServiceAccount subject applies when its user name is the review's user, a
// Group subject when its name is one of the review's groups. A subject, as
// candidateFromSubject converts it, names candidate c itself exactly when
// the two keys are equal. A review about a group carries that group and no
// user; a review about a user or a service account carries its user name,
// and its groups are not matched here: a binding that names one of them
// names the group, not the user. The separator cannot occur in a
// Kubernetes name.
func reviewMatchKey(c candidate) string {
	if c.Kind == KindGroup {
		return "group\x00" + c.Name
	}
	return "user\x00" + c.Name
}

// candidateSourceFor is the candidateSource every result states.
func candidateSourceFor(clusterID string) string {
	return fmt.Sprintf("rolebindings and clusterrolebindings on %s (+ %s)", clusterID, mastersGroup)
}

// listCandidates reads the cluster's ClusterRoleBindings and the
// RoleBindings the scope reaches with the caller's client and returns the
// distinct subjects plus the fixed system:masters row (fixed even when a
// binding names that group as well), sorted by kind then name, each with
// the namespaces of the RoleBindings kept that name it. A namespace scope
// lists RoleBindings in that namespace; a project scope lists them
// cluster-wide and keeps those in the project's namespaces; every other
// scope keeps them all. A ServiceAccount subject of a RoleBinding with no
// namespace is the service account of the RoleBinding's namespace, as the
// authorizer reads it. Subjects of a kind outside User, Group, and
// ServiceAccount are skipped and counted in one warning per kind. A
// forbidden LIST is a refusal naming the two permissions who-can needs;
// any other failure keeps its mapped error. The RoleBindings come as one
// list of the whole scope or as an error, never in part.
func listCandidates(ctx context.Context, client engine.ClusterClient, scope Scope) ([]candidate, []string, error) {
	crbs, err := client.List(ctx, clusterRoleBindingGVR, "", "")
	if err != nil {
		return nil, nil, candidateListError(err, scope.Cluster)
	}
	rbNamespace := ""
	if scope.mode == scopeNamespace {
		rbNamespace = scope.Namespace
	}
	rbs, err := client.List(ctx, roleBindingGVR, rbNamespace, "")
	if err != nil {
		return nil, nil, candidateListError(err, scope.Cluster)
	}
	seen := map[string]bool{}
	skipped := map[string]int{}
	var out []candidate
	add := func(c candidate) {
		k := candidateKey(c)
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, c)
	}
	// The fixed row goes in first: Kubernetes' own cluster-admin binding
	// names system:masters too, and the first candidate for a key wins, so
	// the row keeps Fixed and its note whatever the bindings say.
	add(candidate{Kind: KindGroup, Name: mastersGroup, Fixed: true})
	// The namespaces of the RoleBindings that name each subject, by the
	// subject's reviewMatchKey: a ServiceAccount subject names the same
	// candidates as a User subject with its user name.
	named := map[string]map[string]bool{}
	collect := func(list *unstructured.UnstructuredList, roleBindings bool, keep func(namespace string) bool) {
		for i := range list.Items {
			b := &list.Items[i]
			if !keep(b.GetNamespace()) {
				continue
			}
			bindingNamespace := ""
			if roleBindings {
				bindingNamespace = b.GetNamespace()
			}
			subjects, _, _ := unstructured.NestedSlice(b.Object, "subjects")
			for _, s := range subjects {
				m, ok := s.(map[string]any)
				if !ok {
					continue
				}
				kind, _, _ := unstructured.NestedString(m, "kind")
				name, _, _ := unstructured.NestedString(m, "name")
				namespace, _, _ := unstructured.NestedString(m, "namespace")
				c, ok := candidateFromSubject(kind, name, namespace, bindingNamespace)
				if !ok {
					skipped[kind]++
					continue
				}
				add(c)
				if roleBindings {
					k := reviewMatchKey(c)
					if named[k] == nil {
						named[k] = map[string]bool{}
					}
					named[k][bindingNamespace] = true
				}
			}
		}
	}
	collect(crbs, false, func(string) bool { return true })
	collect(rbs, true, func(namespace string) bool {
		return scope.mode != scopeProject || slices.Contains(scope.targets, namespace)
	})
	for i := range out {
		if ns := named[reviewMatchKey(out[i])]; len(ns) > 0 {
			out[i].Namespaces = slices.Sorted(maps.Keys(ns))
		}
	}
	slices.SortFunc(out, func(a, b candidate) int { return strings.Compare(candidateKey(a), candidateKey(b)) })
	var warnings []string
	for _, kind := range slices.Sorted(maps.Keys(skipped)) {
		warnings = append(warnings, fmt.Sprintf("%d binding subject(s) of kind %q skipped: %s", skipped[kind], kind, skippedReason(kind)))
	}
	return out, warnings, nil
}

// skippedReason says why candidateFromSubject refused the subjects of a
// kind; the API server's validation refuses each such subject too.
func skippedReason(kind string) string {
	switch kind {
	case "User", "Group":
		return "no name"
	case "ServiceAccount":
		return "no name, or no namespace in a ClusterRoleBinding"
	}
	return "not a User, Group, or ServiceAccount"
}

// candidateFromSubject converts one RBAC subject tuple to the output kind
// set, the only place the title-case kinds are read. Names are kept byte
// for byte; a ServiceAccount becomes the username Kubernetes authenticates
// it as. bindingNamespace is the namespace of the RoleBinding the subject
// is read from, "" for a ClusterRoleBinding: a ServiceAccount subject with
// no namespace is the service account of that namespace, as the authorizer
// reads it. A subject without a name, or a service account without a
// namespace in a ClusterRoleBinding, is not a candidate.
func candidateFromSubject(kind, name, namespace, bindingNamespace string) (candidate, bool) {
	switch kind {
	case "User":
		return candidate{Kind: KindUser, Name: name}, name != ""
	case "Group":
		return candidate{Kind: KindGroup, Name: name}, name != ""
	case "ServiceAccount":
		if namespace == "" {
			namespace = bindingNamespace
		}
		if name == "" || namespace == "" {
			return candidate{}, false
		}
		return candidate{Kind: KindServiceAccount, Name: serviceAccountPrefix + namespace + ":" + name}, true
	default:
		return candidate{}, false
	}
}

// candidateListError maps a failed binding LIST: forbidden names the two
// rights who-can needs, everything else keeps its mapped error.
func candidateListError(err error, clusterID string) error {
	if ce, ok := errors.AsType[*clierr.Error](err); ok && ce.Code == clierr.CodeRBAC {
		return clierr.New(clierr.CodeRBAC, fmt.Sprintf("who-can needs list on rolebindings and clusterrolebindings on cluster %s", clusterID))
	}
	return err
}
