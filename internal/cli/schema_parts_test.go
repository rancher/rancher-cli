package cli

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// schemaPartRoute names how one top-level part of the schema manifest is read
// without --all: the arguments of the command that prints it and the key it
// prints it under. A row with sameAsAll set must print the same JSON as the
// part of `schema --all`. A row without it (commands, kinds and groups, which
// are printed as a card, a list of names and a summary) must print the part
// under its own key, or carry the reason it prints another key.
type schemaPartRoute struct {
	part      string
	args      []string
	key       string
	sameAsAll bool
	reason    string
}

// schemaPartRoutes has one row for every top-level key of the manifest. A new
// key fails TestEveryManifestPartIsReadWithoutAll until it has a row.
var schemaPartRoutes = []schemaPartRoute{
	{part: "cliVersion", args: []string{"schema"}, key: "cliVersion", sameAsAll: true},
	{part: "minRancherVersion", args: []string{"schema"}, key: "minRancherVersion", sameAsAll: true},
	{part: "outputApiVersion", args: []string{"schema"}, key: "outputApiVersion", sameAsAll: true},
	{part: "readOnly", args: []string{"schema"}, key: "readOnly", sameAsAll: true},
	{part: "readOnlySources", args: []string{"schema"}, key: "readOnlySources", sameAsAll: true},
	{part: "errorCodes", args: []string{"schema", "--common"}, key: "errorCodes", sameAsAll: true},
	{part: "exitCodes", args: []string{"schema"}, key: "globalExitCodes", sameAsAll: true},
	{part: "globalFlags", args: []string{"schema", "--common"}, key: "globalFlags", sameAsAll: true},
	{part: "envVars", args: []string{"schema", "--common"}, key: "envVars", sameAsAll: true},
	{part: "effectSchema", args: []string{"schema"}, key: "effectSchema", sameAsAll: true},
	{part: "telemetry", args: []string{"schema", "--common"}, key: "telemetry", sameAsAll: true},
	{part: "experiments", args: []string{"schema", "--common"}, key: "experiments", sameAsAll: true},
	{part: "commands", args: []string{"schema", "get", "pod"}, key: "name",
		reason: "the card of one command is that command's entry with its fields at the top level; its name proves the card is of one command"},
	{part: "kinds", args: []string{"schema"}, key: "kinds"},
	{part: "groups", args: []string{"schema"}, key: "groups"},
	{part: "shellCompletion", args: []string{"schema", "--common"}, key: "shellCompletion", sameAsAll: true},
}

// manifestTags lists the JSON key of every field of the manifest.
func manifestTags(t *testing.T) []string {
	t.Helper()
	var tags []string
	typ := reflect.TypeFor[runtime.Manifest]()
	for f := range typ.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		require.NotEmpty(t, name, "field %s of the manifest has no JSON key", f.Name)
		tags = append(tags, name)
	}
	return tags
}

// isAllFlag reports whether a command-line word is the schema flag --all in
// any spelling the parser reads: --all, -all, and either with =value.
func isAllFlag(word string) bool {
	if !strings.HasPrefix(word, "-") {
		return false
	}
	name, _, _ := strings.Cut(strings.TrimLeft(word, "-"), "=")
	return name == "all"
}

// TestEveryManifestPartIsReadWithoutAll asserts each top-level part of the
// schema manifest is printed by a command that does not take --all, under the
// key its row names, in less output than `schema --all` prints, and that the
// part equals the one `schema --all` prints. It fails on a manifest key with
// no row, on a row that names no key, on a row with any spelling of --all, on a
// row that prints the whole manifest, on a row that prints a part under another
// key without a reason, and on a part that differs from the same part of
// `schema --all`.
func TestEveryManifestPartIsReadWithoutAll(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	t.Setenv("RANCHER_CLI_READONLY", "1")
	dir := t.TempDir()

	type output struct {
		data map[string]json.RawMessage
		size int
	}
	outputs := map[string]output{}
	run := func(args ...string) output {
		id := strings.Join(args, " ")
		if got, ok := outputs[id]; ok {
			return got
		}
		root, err := BuildRoot("golden")
		require.NoError(t, err)
		var out bytes.Buffer
		root.Writer = &out
		require.NoError(t, root.Run(t.Context(), slices.Concat([]string{"rancher", "--config", dir}, args, []string{"-o", "json"})))
		var env struct {
			Data map[string]json.RawMessage `json:"data"`
		}
		require.NoError(t, json.Unmarshal(out.Bytes(), &env))
		outputs[id] = output{data: env.Data, size: out.Len()}
		return outputs[id]
	}

	var routed []string
	for _, r := range schemaPartRoutes {
		routed = append(routed, r.part)
	}
	assert.ElementsMatch(t, manifestTags(t), routed,
		"every key of the manifest needs one row in schemaPartRoutes, and every row must name a key of the manifest")

	all := run("schema", "--all")
	for _, r := range schemaPartRoutes {
		assert.False(t, slices.ContainsFunc(r.args, isAllFlag), "part %s must be read without --all", r.part)
		assert.True(t, slices.Contains(r.args, "schema"), "part %s: the arguments must be a schema command", r.part)
		if !r.sameAsAll {
			assert.True(t, r.key == r.part || r.reason != "",
				"part %s is printed under the key %s: the row needs a reason", r.part, r.key)
		}
		got := run(r.args...)
		assert.Less(t, got.size, all.size, "part %s: %s prints as much as schema --all", r.part, strings.Join(r.args, " "))
		require.Contains(t, got.data, r.key, "part %s: %s does not print the key %s", r.part, strings.Join(r.args, " "), r.key)
		if r.sameAsAll {
			assert.JSONEq(t, string(all.data[r.part]), string(got.data[r.key]), "part %s differs from schema --all", r.part)
		}
	}
}

// schemaSelectorSiteFlagReasons names the flags of schema that leave the
// selector site to the schema command's own candidates, with the reason.
var schemaSelectorSiteFlagReasons = map[string]string{
	"kind": "the selector must then name a kind, and the site offers the kind names",
}

// TestCompletionOffersNoSelectorAfterAnySchemaFlagThatRefusesOne asserts that
// completion offers no selector after a flag of schema that makes the command
// refuse one. It types a bool flag alone, and a flag that takes a value as
// --name=value, as --name= with an empty value and as two words: Execute
// refuses a selector after each of these, and refuses the empty value. A flag
// that does not refuse a selector needs a row in schemaSelectorSiteFlagReasons.
// Not parallel: it sets the process environment and the captured command line.
func TestCompletionOffersNoSelectorAfterAnySchemaFlagThatRefusesOne(t *testing.T) {
	restoreRawArgv(t)
	extraArgsEnv(t)
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	schema := runtime.NewSchemaCommand(wr.reg, "v-test", config.MinRancherVersion)

	complete := func(words ...string) []string {
		scriptArgs := append(append([]string{protoSentinel}, words...), curPrefix, "--generate-shell-completion")
		CaptureArgv(scriptArgs)
		root, err := BuildRoot("v-test")
		require.NoError(t, err)
		var out bytes.Buffer
		root.Writer = &out
		root.ErrWriter = &out
		_ = root.Run(t.Context(), append([]string{"rancher"}, scriptArgs...))
		return strings.Fields(out.String())
	}

	require.NotEmpty(t, complete("schema"), "without a flag the site offers selectors")
	for _, f := range schema.Describe().Flags {
		if _, ok := schemaSelectorSiteFlagReasons[f.Name]; ok {
			continue
		}
		spelling := "--" + f.Name
		if f.Type == "bool" {
			assert.Empty(t, complete("schema", spelling), "rancher schema %s <TAB> offers a selector that the command refuses", spelling)
			continue
		}
		value := "v"
		if len(f.Enum) > 0 {
			value = f.Enum[0]
		}
		joined := spelling + "=" + value
		assert.Empty(t, complete("schema", joined), "rancher schema %s <TAB> offers a selector that the command refuses", joined)
		empty := spelling + "="
		assert.Empty(t, complete("schema", empty), "rancher schema %s <TAB> offers a selector that the command refuses", empty)
		assert.Empty(t, complete("schema", spelling, value), "rancher schema %s %s <TAB> offers a selector that the command refuses", spelling, value)
	}
	for name := range schemaSelectorSiteFlagReasons {
		assert.True(t, slices.ContainsFunc(schema.Describe().Flags, func(f runtime.ArgSpec) bool { return f.Name == name }),
			"the row for the flag %s names no flag of schema", name)
		assert.NotEmpty(t, schemaSelectorSiteFlagReasons[name])
	}
}
