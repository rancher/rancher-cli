package engine

import (
	"context"
	"net/http"
	"sync"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// NamespaceListLimit is the most lists of a single namespace a command sends at
// a time, for all kinds together, after the Kubernetes API refuses a list
// across all namespaces.
const NamespaceListLimit = 5

// NewNamespaceListLimiter returns a channel with room for NamespaceListLimit
// calls, which InEachNamespace waits for before each call. Every command that
// lists one namespace at a time makes its channel here, and callers that must
// share the limit share one channel.
func NewNamespaceListLimiter() chan struct{} {
	return make(chan struct{}, NamespaceListLimit)
}

// RefusedByKubernetes reports whether err is the Kubernetes API's own refusal
// of a request: a 403 whose body is a Kubernetes Status. The Status reason is
// not checked; the code 403 is enough. A 403 from Rancher or a proxy, whose
// body is not a Kubernetes Status, is not one.
func RefusedByKubernetes(err error) bool {
	code, ok := clierr.HTTPStatus(err)
	return ok && code == http.StatusForbidden && !clierr.NotAKubernetesStatus(err)
}

// InEachNamespace calls read once for each of namespaces and returns the
// results in the order of namespaces. Each call first waits for room in
// inFlight and leaves it when it ends. At most cap(inFlight) calls run at a
// time, across every caller that shares inFlight. When any call fails, or ctx
// ends before a call starts, the result is the error of the first such
// namespace in the order of namespaces, and no results.
func InEachNamespace[T any](ctx context.Context, namespaces []string, inFlight chan struct{}, read func(ctx context.Context, namespace string) (T, error)) ([]T, error) {
	results := make([]T, len(namespaces))
	errs := make([]error, len(namespaces))
	var wg sync.WaitGroup
	for i, ns := range namespaces {
		wg.Go(func() {
			select {
			case inFlight <- struct{}{}:
			case <-ctx.Done():
				errs[i] = ctx.Err()
				return
			}
			defer func() { <-inFlight }()
			results[i], errs[i] = read(ctx, ns)
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return results, nil
}
