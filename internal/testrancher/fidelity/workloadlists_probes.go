package fidelity

import "net/http"

// workloadListProbes records the responses of the downstream cluster's
// Kubernetes API to the lists inspect project sends, sent as the project
// member of the Default project: the lists of pods, apps deployments and
// metrics.k8s.io pods across all namespaces, which the Kubernetes API refuses
// (403), and the lists of pods and apps deployments in the member's namespace
// default. The probe first reads the member's user id and records it as
// {userid}. Each refusal records the API server's message whole, with that id
// in it. The items of a list are not recorded, only that the list was
// returned. The pod metrics list in the namespace default is not recorded:
// the pinned k3s downstream serves no metrics.k8s.io API; a list there would
// record a 404.
func workloadListProbes() []Probe {
	const (
		downstream = "/k8s/clusters/{downstream}"
		whoBody    = `{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview"}`
	)
	observations := []Observation{
		{Name: "whoami", Request: RequestSpec{Method: http.MethodPost, Path: downstreamWhoami, Body: whoBody, Identity: IdentityMember},
			Captures: map[string]Capture{"userid": {Path: "status.userInfo.username"}}},
	}
	for _, api := range []struct {
		name, prefix, resource string
		inNamespace            bool
	}{
		{"pods", "/api/v1", "pods", true},
		{"deployments", "/apis/apps/v1", "deployments", true},
		{"pod-metrics", "/apis/metrics.k8s.io/v1beta1", "pods", false},
	} {
		observations = append(observations,
			Observation{Name: api.name + "-across-all-namespaces", Request: RequestSpec{Method: http.MethodGet, Path: downstream + api.prefix + "/" + api.resource, Identity: IdentityMember}})
		if api.inNamespace {
			observations = append(observations,
				Observation{Name: api.name + "-in-own-namespace", Request: RequestSpec{Method: http.MethodGet, Path: downstream + api.prefix + "/namespaces/default/" + api.resource, Identity: IdentityMember}})
		}
	}
	return []Probe{
		{
			Name:               "namespaces-downstream/member-workload-lists",
			Downstream:         true,
			SubstituteCaptures: true,
			Observations:       observations,
			Normalize: []NormalizeRule{
				{Path: "status.userInfo.extra", Replace: "<extra>"},
				{Path: "status.userInfo.groups", KeepPrefix: "system:"},
				{Path: "metadata", Replace: ""},
				{Path: "items", Replace: "<items>"},
			},
		},
	}
}
