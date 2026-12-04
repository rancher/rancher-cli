package projects

import (
	"fmt"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// QualifiedID writes a project's id in the form Rancher uses for it in the
// projectName field of a ProjectRoleTemplateBinding and in the
// field.cattle.io/projectId annotation of a namespace:
// <cluster id>:<project id>. It is the one place the form is written.
func QualifiedID(clusterID, projectID string) string {
	return clusterID + ":" + projectID
}

// ParseQualifiedID reads a value in the form QualifiedID writes,
// <cluster id>:<project id>, such as one a user typed or the project annotation
// of a namespace. ok is false when either part is empty or the second part
// cannot be a project id.
func ParseQualifiedID(s string) (clusterID, projectID string, ok bool) {
	clusterID, projectID, found := strings.Cut(s, ":")
	if !found || clusterID == "" || projectID == "" || strings.Contains(projectID, ":") {
		return "", "", false
	}
	return clusterID, projectID, true
}

// ReadStoredProjectName reads projectName as Rancher's controllers read it.
// found is false when s has no colon. Only the code that reads bindings
// calls it.
func ReadStoredProjectName(s string) (clusterID, project string, found bool) {
	return strings.Cut(s, ":")
}

// StoredInCluster reports whether the projectName s, read by
// ReadStoredProjectName, names the cluster clusterID.
func StoredInCluster(s, clusterID string) bool {
	cluster, _, found := ReadStoredProjectName(s)
	return found && cluster == clusterID
}

// OtherClusterError is the VALIDATION error for a typed value of the form
// <cluster id>:<project id> whose cluster id is not clusterID, the cluster the
// command acts on. It is nil for a value that does not have the form and for
// one that names clusterID.
func OtherClusterError(typed, clusterID string) *clierr.Error {
	cluster, _, ok := ParseQualifiedID(typed)
	if !ok || cluster == clusterID {
		return nil
	}
	return clierr.New(clierr.CodeValidation, fmt.Sprintf(
		"the project %s names cluster %s, but --cluster names cluster %s; give the same cluster id in the project and in --cluster, or give only the project id",
		clierr.ShellQuote(typed), clierr.ShellQuote(cluster), clierr.ShellQuote(clusterID)))
}
