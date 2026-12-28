package clierr

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// TestLocalProxyRefusedOnlyFor403WithNoReasonOfTheLocalManagementGroup asserts
// that LocalProxyRefused is true only for a 403 that gave no reason, for a
// request through the local cluster's proxy in group management.cattle.io:
// an empty body, a JSON body that is not a Status, a Status with an empty
// message, a text body that is only whitespace and client-go's "unknown". A
// request with no verb is one of them. A text body, a Status with a message,
// an admission text, another cluster, another group, a 401 and a 404 are not.
func TestLocalProxyRefusedOnlyFor403WithNoReasonOfTheLocalManagementGroup(t *testing.T) {
	t.Parallel()
	local := &Request{Verb: "update", Group: "management.cattle.io", Resource: "clusters", Name: "c-m-x", Cluster: "local"}
	other := func(change func(*Request)) *Request {
		q := *local
		change(&q)
		return &q
	}
	clusters := schema.GroupResource{Group: "management.cattle.io", Resource: "clusters"}
	emptyStatus := func(code int32, reason metav1.StatusReason) *apierrors.StatusError {
		return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Reason: reason, Code: code}}
	}
	unknown := emptyStatus(http.StatusForbidden, metav1.StatusReasonForbidden)
	unknown.ErrStatus.Message = unknownMessage
	response := func(status int, body string, req *Request) error {
		return FromResponse("", http.MethodPut, status, []byte(body), req)
	}
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"an empty body", response(http.StatusForbidden, "", local), true},
		{"a JSON body that is not a Status", response(http.StatusForbidden, `{"type":"error"}`, local), true},
		{"a 403 Status with an empty message", FromStatus(emptyStatus(http.StatusForbidden, metav1.StatusReasonForbidden), local), true},
		{"a text body that is only whitespace", response(http.StatusForbidden, " \n\t ", local), true},
		{"client-go's unknown", FromStatus(unknown, local), true},
		{"wrapped in another error", fmt.Errorf("plan: %w", response(http.StatusForbidden, "", local)), true},
		{"a text body", response(http.StatusForbidden, "forbidden by the proxy", local), false},
		{"a 403 Status with a message", FromStatus(apierrors.NewForbidden(clusters, "c-m-x", errors.New("user cannot update")), local), false},
		{"an admission 403", FromStatus(apierrors.NewForbidden(clusters, "c-m-x", errors.New("exceeded quota: q, requested: pods=1, used: pods=1, limited: pods=1")), local), false},
		{"a 403 on a downstream cluster", response(http.StatusForbidden, "", other(func(q *Request) { q.Cluster = "c-m-x" })), false},
		{"a 403 on another group", response(http.StatusForbidden, "", other(func(q *Request) { q.Group = "provisioning.cattle.io" })), false},
		{"a 403 with no verb", response(http.StatusForbidden, "", other(func(q *Request) { q.Verb = "" })), true},
		{"a 403 with no request", response(http.StatusForbidden, "", nil), false},
		{"a 401", response(http.StatusUnauthorized, "", local), false},
		{"a 404", response(http.StatusNotFound, "", local), false},
		{"an error that is no status", errors.New("connection reset"), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, LocalProxyRefused(tc.err))
		})
	}
}

// TestLocalProxyRefusedSurvivesANewMessage asserts that an error whose message
// a caller replaces with WithMessage keeps what LocalProxyRefused reads, its
// code and its cause.
func TestLocalProxyRefusedSurvivesANewMessage(t *testing.T) {
	t.Parallel()
	local := &Request{Verb: "update", Group: "management.cattle.io", Resource: "clusters", Name: "c-m-x", Cluster: "local"}
	ce := FromResponse("", http.MethodPut, http.StatusForbidden, nil, local)
	changed := ce.WithMessage(ce.Message + ". More text.")
	assert.True(t, LocalProxyRefused(changed))
	assert.Equal(t, CodeRBAC, changed.Code)
	status, ok := HTTPStatus(changed)
	assert.True(t, ok)
	assert.Equal(t, http.StatusForbidden, status)
}

// TestLocalProxyRefusedLeavesTheMessageOfA403WithNoVerb asserts that the
// message of a 403 with no reason, through the local cluster's proxy in group
// management.cattle.io, is the generic text when the request has no verb, and
// ends with the text about the local cluster's proxy when it has one.
func TestLocalProxyRefusedLeavesTheMessageOfA403WithNoVerb(t *testing.T) {
	t.Parallel()
	noVerb := &Request{Group: "management.cattle.io", Resource: "clusters", Name: "c-m-x", Cluster: "local"}
	ce := FromResponse("", http.MethodPut, http.StatusForbidden, nil, noVerb)
	assert.Equal(t, "the server refused the request (403) and gave no reason", ce.Message)
	withVerb := *noVerb
	withVerb.Verb = "update"
	ce = FromResponse("", http.MethodPut, http.StatusForbidden, nil, &withVerb)
	assert.True(t, strings.HasSuffix(ce.Message, localManagementRefusal), ce.Message)
}
