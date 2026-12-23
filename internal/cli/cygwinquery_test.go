package cli

import (
	"bytes"
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// signInAskCmd asks its prompter whether a person can see a sign-in page
// `asks` times, the way a command does before a browser sign-in.
type signInAskCmd struct {
	asks int
}

func (signInAskCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{Name: "sign-in-ask", CommandType: runtime.ReadOnly, Shape: runtime.ShapeTabular}
}

func (c signInAskCmd) Execute(_ context.Context, _ runtime.Input, p runtime.Prompter) (runtime.Result, error) {
	for range c.asks {
		p.CanShowSignInPage()
	}
	return runtime.Result{Kind: "Echo", Data: emptyTabularData{}}, nil
}

// TestTheCygwinPipeQueryRunsOnlyWhenACommandAsksForASignInPage asserts that
// the query of the pipes of stdin and stderr, which can wait on a pipe that
// another process holds, is not made by a command that never asks whether a
// person can see a sign-in page; that it is made once for stdin and once for
// stderr by a command that asks, however often it asks; and that it is not
// made when stdin or stderr is a terminal or --no-input is set.
func TestTheCygwinPipeQueryRunsOnlyWhenACommandAsksForASignInPage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		asks    int
		args    []string
		queries int32
	}{
		{"a command that never signs in", 0, nil, 0},
		{"a command that asks once", 1, nil, 2},
		{"a command that asks twice", 2, nil, 2},
		{"a command that asks, with --no-input", 1, []string{"--no-input"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var queries atomic.Int32
			reg := runtime.NewRegistry(runtime.MapResolver(provider.NewResolver()))
			root := link(&Command{
				Name:   "rancher",
				Writer: &bytes.Buffer{}, ErrWriter: &bytes.Buffer{}, Reader: strings.NewReader(""),
				Flags:    GlobalFlags(),
				Commands: []*Command{Adapt(reg, signInAskCmd{asks: tc.asks})},
			})
			root.cygwinPipe = func(any) bool {
				queries.Add(1)
				return false
			}
			require.NoError(t, root.Run(t.Context(), append([]string{"rancher", "sign-in-ask"}, tc.args...)))
			assert.Equal(t, tc.queries, queries.Load())
		})
	}
}
