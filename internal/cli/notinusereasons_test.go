package cli

import (
	"testing"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEveryNotInUseReasonIsNamedByTheCommandsThatReportIt asserts that the
// schema description of auth list-tokens and of config status, the two
// commands that report why a cached kubectl credential is not in use, names
// every value of the reason, and that each value has a meaning.
func TestEveryNotInUseReasonIsNamedByTheCommandsThatReportIt(t *testing.T) {
	t.Parallel()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	descs := map[string]string{}
	for _, c := range wr.reg.Commands() {
		d := c.Describe()
		if d.Name == "auth list-tokens" || d.Name == "config status" {
			descs[d.Name] = d.Desc
		}
	}
	require.Len(t, descs, 2)
	reasons := config.NotInUseReasons()
	require.NotEmpty(t, reasons)
	for _, r := range reasons {
		assert.NotEmpty(t, r.Meaning, "%s has a meaning", r.Reason)
		for name, desc := range descs {
			assert.Contains(t, desc, string(r.Reason)+" ("+r.Meaning+")", "the description of %s names %s", name, r.Reason)
		}
	}
}
