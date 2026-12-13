package cli

import (
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSchemaCreateStateFollowsTheRow asserts the schema's create verb state
// for every row: a row with NoCreateViaManifest has a refused create with that
// note, and every other row has an available create with the row's contract
// and stability, whose note ends with the row's CreateWarning when it has one.
// It also asserts the managedchart row has a CreateWarning.
func TestSchemaCreateStateFollowsTheRow(t *testing.T) {
	t.Parallel()
	m := schemaManifest(t)
	byKey := map[string]runtime.SchemaKind{}
	for _, k := range m.Kinds {
		byKey[k.Key] = k
	}
	warned := 0
	for _, row := range kinds.All() {
		sk, ok := byKey[row.Key]
		require.True(t, ok, row.Key)
		create, has := sk.Verbs["create"]
		require.True(t, has, "%s has a create state", row.Key)
		assert.Equal(t, string(row.Binding.Contract), create.Contract, row.Key)
		assert.Equal(t, string(row.Binding.Stability), create.Stability, row.Key)
		if row.NoCreateViaManifest != "" {
			assert.Equal(t, runtime.VerbRefused, create.State, row.Key)
			assert.Equal(t, row.NoCreateViaManifest, create.Note, row.Key)
			continue
		}
		assert.Equal(t, runtime.VerbAvailable, create.State, row.Key)
		if row.CreateWarning != "" {
			warned++
			assert.True(t, strings.HasSuffix(create.Note, "; "+row.CreateWarning), row.Key)
		}
	}
	assert.Positive(t, warned)
	mc, ok := kinds.ByKey("managedchart")
	require.True(t, ok)
	assert.NotEmpty(t, mc.CreateWarning)
}
