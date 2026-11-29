package cli_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestCompletionOfASecondProjectFlagMakesNoRequest asserts that a line that
// types --project once and gives the word being completed as a second
// --project joined to its value with "=" gets no candidates and makes no
// request to the server, while the first --project joined that way completes
// the projects of the cluster from the server. Not parallel: it sets the
// process environment and the captured command line.
func TestCompletionOfASecondProjectFlagMakesNoRequest(t *testing.T) {
	hits := completionServer(t, true)
	base := []string{"get", "pods", "--cluster", "c-abc"}

	hits.Store(0)
	got := runNameLikeCompletion(t, base, "--project=")
	assert.Contains(t, got, "p-xyz", "the first --project completes the projects")
	assert.Positive(t, hits.Load(), "the first --project makes a request")

	for _, typed := range [][]string{
		append(append([]string{}, base...), "--project", "p-xyz"),
		append(append([]string{}, base...), "-project", "p-xyz"),
		append([]string{"--project=p-xyz"}, base...),
	} {
		for _, current := range []string{"--project=", "-project="} {
			hits.Store(0)
			got := runNameLikeCompletion(t, typed, current)
			assert.Empty(t, extractTokens(got), "rancher %v %s<TAB>", typed, current)
			assert.Zero(t, hits.Load(), "rancher %v %s<TAB> makes no request", typed, current)
		}
	}
}
