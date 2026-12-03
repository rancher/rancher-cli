package auth

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
)

// TestSetServerCAWithAnUnreadableChangeRecordStillRuns asserts that a CA
// change touches no credential: a change record that cannot be read does
// not stop it.
func TestSetServerCAWithAnUnreadableChangeRecordStillRuns(t *testing.T) {
	dir := cmdtest.PreludeDir(t)
	cmdtest.WriteDamagedChangeRecord(t, dir, true)
	_, err := newSetServerCA(dir).Execute(t.Context(), cmdtest.Input{Flag: map[string]bool{"clear-cacert": true}, Pos: []string{"prod"}}, nil)
	require.NoError(t, err, "a change of trust alone touches no credential: no change record stops it")
}
