package signintest

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAPageOpenedByATestFailsThePackage asserts that the opener this package
// installs records each page with the test that opened it and without its
// query, and that the check it returns turns an exit code of 0 into 1 and
// lists the pages.
func TestAPageOpenedByATestFailsThePackage(t *testing.T) {
	var installed func(string) error
	restored := false
	finish := FailOnBrowserOpen(func(open func(string) error) func() {
		installed = open
		return func() { restored = true }
	})
	require.NotNil(t, installed)
	assert.False(t, restored)

	var quiet bytes.Buffer
	assert.Equal(t, 0, finish(0, &quiet), "no page opened")
	assert.Equal(t, 3, finish(3, &quiet), "the code of a failed run stays")
	assert.Empty(t, quiet.String())

	require.NoError(t, installed("https://idp.example/authorize?code_challenge=secret"))
	var out bytes.Buffer
	assert.Equal(t, 1, finish(0, &out))
	assert.Contains(t, out.String(), "a test opened the default browser:")
	assert.Contains(t, out.String(), "https://idp.example/authorize signintest.TestAPageOpenedByATestFailsThePackage")
	assert.NotContains(t, out.String(), "secret", "the query is left out")
}
