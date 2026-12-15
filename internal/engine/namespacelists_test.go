package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRefusedByKubernetesIsA403WithAKubernetesStatus asserts that only a 403
// whose body is a Kubernetes Status is the Kubernetes API's refusal.
func TestRefusedByKubernetesIsA403WithAKubernetesStatus(t *testing.T) {
	t.Parallel()
	status := func(code int) []byte {
		return fmt.Appendf(nil, `{"kind":"Status","apiVersion":"v1","status":"Failure","code":%d}`, code)
	}
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"403 with a Status", clierr.FromResponse("", http.MethodGet, http.StatusForbidden, status(403), nil), true},
		{"403 with another body", clierr.FromResponse("", http.MethodGet, http.StatusForbidden, []byte("denied"), nil), false},
		{"401", clierr.FromResponse("", http.MethodGet, http.StatusUnauthorized, status(401), nil), false},
		{"404", clierr.FromResponse("", http.MethodGet, http.StatusNotFound, status(404), nil), false},
		{"500", clierr.FromResponse("", http.MethodGet, http.StatusInternalServerError, status(500), nil), false},
		{"no status", clierr.New(clierr.CodeRBAC, "forbidden"), false},
		{"nil", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, RefusedByKubernetes(tt.err))
		})
	}
}

// TestInEachNamespaceReturnsTheResultsInTheOrderOfTheNamespaces asserts the
// order of the results does not depend on which call ends first.
func TestInEachNamespaceReturnsTheResultsInTheOrderOfTheNamespaces(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		namespaces := []string{"a", "b", "c", "d"}
		delays := map[string]time.Duration{"a": 4 * time.Second, "b": 3 * time.Second, "c": 2 * time.Second, "d": time.Second}
		got, err := InEachNamespace(t.Context(), namespaces, NewNamespaceListLimiter(), func(ctx context.Context, ns string) (string, error) {
			time.Sleep(delays[ns])
			return "read " + ns, nil
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"read a", "read b", "read c", "read d"}, got)
	})
}

// TestInEachNamespaceRunsAtMostTheLimitAtATime asserts that 12 namespaces
// never have more than NamespaceListLimit calls running, and that two callers
// that share one channel share the limit.
func TestInEachNamespaceRunsAtMostTheLimitAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		namespaces := make([]string, 12)
		for i := range namespaces {
			namespaces[i] = string(rune('a' + i))
		}
		var running, most atomic.Int32
		read := func(ctx context.Context, ns string) (string, error) {
			n := running.Add(1)
			defer running.Add(-1)
			for {
				m := most.Load()
				if n <= m || most.CompareAndSwap(m, n) {
					break
				}
			}
			time.Sleep(time.Second)
			return ns, nil
		}
		shared := NewNamespaceListLimiter()
		done := make(chan error, 2)
		for range 2 {
			go func() {
				_, err := InEachNamespace(t.Context(), namespaces, shared, read)
				done <- err
			}()
		}
		require.NoError(t, <-done)
		require.NoError(t, <-done)
		assert.Equal(t, int32(5), most.Load(), "two callers on one channel run at most 5 together")
	})
}

// TestInEachNamespaceReturnsTheErrorOfTheFirstNamespaceThatFails asserts the
// error is that of the first failing namespace in the order of the namespaces,
// not of the call that failed first.
func TestInEachNamespaceReturnsTheErrorOfTheFirstNamespaceThatFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		errB, errC := errors.New("b failed"), errors.New("c failed")
		_, err := InEachNamespace(t.Context(), []string{"a", "b", "c"}, NewNamespaceListLimiter(), func(ctx context.Context, ns string) (string, error) {
			switch ns {
			case "b":
				time.Sleep(2 * time.Second)
				return "", errB
			case "c":
				return "", errC
			}
			return ns, nil
		})
		assert.Same(t, errB, err)
	})
}

// TestInEachNamespaceStopsWaitingWhenTheContextEnds asserts that a call that
// waits for room in the channel when the context ends is never started.
func TestInEachNamespaceStopsWaitingWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		namespaces := make([]string, 12)
		for i := range namespaces {
			namespaces[i] = string(rune('a' + i))
		}
		var started atomic.Int32
		go func() {
			time.Sleep(500 * time.Millisecond)
			cancel()
		}()
		_, err := InEachNamespace(ctx, namespaces, NewNamespaceListLimiter(), func(ctx context.Context, ns string) (string, error) {
			started.Add(1)
			time.Sleep(time.Second)
			return ns, nil
		})
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, int32(5), started.Load(), "only the calls that had room started")
	})
}
