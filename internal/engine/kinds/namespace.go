package kinds

import (
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// namespaceProjectKey is the key of the project label and of the project
// annotation of a namespace.
const namespaceProjectKey = "field.cattle.io/projectId"

// namespaceFleetWarningSuffix follows the name of a Fleet namespace in the
// warning of a write that changes its project fields. It says what the write
// changes and that this command, unlike two project commands, does not refuse
// a Fleet namespace.
const namespaceFleetWarningSuffix = " is a Fleet namespace. This write sets, changes or removes its field.cattle.io/projectId label or annotation. Unlike project add-namespace and project move-namespace, this command does not refuse a Fleet namespace."

// IsFleetNamespace reports whether ns is a Fleet namespace: it is fleet-local,
// fleet-default or cattle-fleet-clusters-system, or carries the label
// fleet.cattle.io/managed with the value "true".
func IsFleetNamespace(ns *unstructured.Unstructured) bool {
	switch ns.GetName() {
	case "fleet-local", "fleet-default", "cattle-fleet-clusters-system":
		return true
	}
	return ns.GetLabels()["fleet.cattle.io/managed"] == "true"
}

// namespaceCreateCheck warns when the manifest of a Fleet namespace sets the
// project label or the project annotation, with any value. Either field
// triggers the warning. It never refuses.
func namespaceCreateCheck(obj *unstructured.Unstructured) Verdict {
	if !IsFleetNamespace(obj) {
		return Verdict{}
	}
	_, inLabels := obj.GetLabels()[namespaceProjectKey]
	_, inAnnotations := obj.GetAnnotations()[namespaceProjectKey]
	if !inLabels && !inAnnotations {
		return Verdict{}
	}
	name := obj.GetName()
	if name == "" {
		name = obj.GetGenerateName() + "*"
	}
	return Verdict{Warnings: []string{name + namespaceFleetWarningSuffix}}
}

// namespacePatchCheck warns when a patch changes the project label or the
// project annotation of a Fleet namespace. Either field triggers the warning.
// A value that stays as it is, or a field that stays absent, is no change.
// The patched object decides whether the namespace is a Fleet namespace. It
// never refuses.
func namespacePatchCheck(orig, patched *unstructured.Unstructured) Verdict {
	if !IsFleetNamespace(patched) {
		return Verdict{}
	}
	if !fieldChanged(orig.GetAnnotations(), patched.GetAnnotations()) &&
		!fieldChanged(orig.GetLabels(), patched.GetLabels()) {
		return Verdict{}
	}
	return Verdict{Warnings: []string{patched.GetName() + namespaceFleetWarningSuffix}}
}

// fieldChanged reports whether the project key differs between two maps in
// its value or in whether it is present.
func fieldChanged(before, after map[string]string) bool {
	b, bok := before[namespaceProjectKey]
	a, aok := after[namespaceProjectKey]
	return b != a || bok != aok
}
