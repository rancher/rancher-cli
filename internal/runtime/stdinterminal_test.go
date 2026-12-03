package runtime

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestStdinIsTerminal asserts that an Input is a terminal only when it carries
// the pipeline's stdin flag and the flag is set, and that another wrapper
// around it hides the flag.
func TestStdinIsTerminal(t *testing.T) {
	t.Parallel()
	inner := mapInput{}
	assert.False(t, StdinIsTerminal(inner), "an Input without the flag is not a terminal")
	assert.False(t, StdinIsTerminal(stdinInput{Input: inner, terminal: false}))
	assert.True(t, StdinIsTerminal(stdinInput{Input: inner, terminal: true}))
	assert.False(t, StdinIsTerminal(textTableInput{Input: stdinInput{Input: inner, terminal: true}}), "the flag is not visible through another wrapper")
}
