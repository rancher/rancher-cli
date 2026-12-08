package projects

import (
	"fmt"

	"github.com/rancher/rancher-cli/internal/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The namespace annotations Rancher's resource quota controllers read and
// write: the namespace's own resource quota and its default container
// resource limits.
const (
	resourceQuotaKey                 = "field.cattle.io/resourceQuota"
	containerDefaultResourceLimitKey = "field.cattle.io/containerDefaultResourceLimit"
)

// resourceQuotaWarning is the preview warning of a command that writes ns into
// target when a resource quota or default container resource limits apply:
// the target project sets resourceQuota or containerDefaultResourceLimit, or
// the namespace carries its own resource quota or default container resource
// limit annotation. project add-namespace and project move-namespace add it to
// their preview when ns is not already in target. ok is false when none
// applies.
func resourceQuotaWarning(ns *unstructured.Unstructured, nsName string, target runtime.Project) (string, bool) {
	annotations := ns.GetAnnotations()
	_, ownQuota := annotations[resourceQuotaKey]
	_, ownLimit := annotations[containerDefaultResourceLimitKey]
	if !target.ResourceQuota && !target.ContainerDefaultResourceLimit && !ownQuota && !ownLimit {
		return "", false
	}
	return fmt.Sprintf(
		"Rancher can create, change or delete %s's ResourceQuota and can create or change its LimitRange: each is built from %s's defaults, and a value in %s's field.cattle.io/resourceQuota or field.cattle.io/containerDefaultResourceLimit annotation, which can still contain the defaults of a project %s was in, takes precedence; Rancher deletes the ResourceQuota unless %s sets a resource quota and a default resource quota for namespaces",
		nsName, target.ID, nsName, nsName, target.ID), true
}

// createResourceQuotaWarning is the preview warning of create namespace
// --project when the target project sets resourceQuota or
// containerDefaultResourceLimit. The namespace does not exist yet. It has no
// ResourceQuota, no LimitRange and no annotation of its own: Rancher creates
// the ResourceQuota and the LimitRange from the target's defaults.
// ok is false when neither applies.
func createResourceQuotaWarning(nsName string, target runtime.Project) (string, bool) {
	if !target.ResourceQuota && !target.ContainerDefaultResourceLimit {
		return "", false
	}
	return fmt.Sprintf(
		"Rancher can create %s's ResourceQuota and LimitRange from %s's defaults: the ResourceQuota when %s sets a resource quota and a default resource quota for namespaces, the LimitRange when %s sets default container resource limits",
		nsName, target.ID, target.ID, target.ID), true
}
