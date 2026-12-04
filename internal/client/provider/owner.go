package provider

import (
	"context"
	"net/http"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/client/kube"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
)

// TokenOwner is the user a SelfSubjectReview reported for a token.
type TokenOwner struct {
	// UserID is status.userInfo.username, the name Rancher gives the
	// request's user from the token: the Rancher user id.
	UserID string
	// LoginName is the first non-empty value of
	// status.userInfo.extra.username, as the server reports it; empty when
	// the answer carries none. Rancher fills that value from the auth
	// provider's login name or, when the provider gives none, from the
	// Rancher user name: it is display text and identifies nothing.
	LoginName string
}

// Owner is auth login's check of a pasted token: one SelfSubjectReview on
// the local cluster's path, which proves the server accepts the token and
// reports its owner. Failures map as Preflight's do.
func Owner(ctx context.Context, eff config.Effective) (TokenOwner, error) {
	ctx = kube.WithAnswers(ctx)
	rc, err := localRESTConfig(eff)
	if err != nil {
		return TokenOwner{}, err
	}
	dyn, err := kube.Dynamic(discoveryConfig(rc))
	if err != nil {
		return TokenOwner{}, clierr.From(err)
	}
	gvr, _ := engine.ReviewGVR(engine.ReviewSelfSubjectIdentity)
	review := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "authentication.k8s.io/v1", "kind": "SelfSubjectReview"}}
	created, err := dyn.Resource(gvr).Create(ctx, review, metav1.CreateOptions{FieldManager: kube.FieldManager})
	if err != nil {
		return TokenOwner{}, clierr.WrapUnlessCanceled(err, func(err error) error {
			return mapPreflightErr(ctx, http.MethodPost, eff, err)
		})
	}
	username, _, _ := unstructured.NestedString(created.Object, "status", "userInfo", "username")
	if username == "" {
		return TokenOwner{}, clierr.New(clierr.CodeGeneric, "the server's SelfSubjectReview named no user")
	}
	return TokenOwner{UserID: username, LoginName: firstLoginName(created.Object)}, nil
}

// firstLoginName is the first non-empty string of
// status.userInfo.extra.username; a value of another type is skipped.
func firstLoginName(obj map[string]any) string {
	values, _, _ := unstructured.NestedSlice(obj, "status", "userInfo", "extra", "username")
	for _, v := range values {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return ""
}
