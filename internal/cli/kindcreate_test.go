package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// kindVerbsWithoutACommand are the kind verbs that a spelling of a kind can
// lack a command for: get and patch are registered for every kind.
var kindVerbsWithoutACommand = []string{"create", "delete"}

// kindSpellings returns the name, the key and the aliases of k, each once.
func kindSpellings(k runtime.SchemaKind) []string {
	out := append([]string{k.Name, k.Key}, k.Aliases...)
	slices.Sort(out)
	return slices.Compact(out)
}

// registeredSelectors returns every command name of m and every
// "<verb> <alias>" form of a command alias: the arguments a schema lookup and
// the command line take for a registered command.
func registeredSelectors(m runtime.Manifest) map[string]bool {
	out := map[string]bool{}
	for _, c := range m.Commands {
		out[c.Name] = true
		if verb, _, ok := strings.Cut(c.Name, " "); ok {
			for _, a := range c.Aliases {
				out[verb+" "+a] = true
			}
		}
	}
	return out
}

// plainText removes the remedy markers from text that the CLI expands when
// it prints.
func plainText(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, clierr.RemedyMarker, ""), clierr.ProfileMarker, "")
}

// realSchema returns the schema command of the wired registry and its
// manifest.
func realSchema(t *testing.T) (runtime.ReadCommand, runtime.Manifest) {
	t.Helper()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	schema := runtime.NewSchemaCommand(wr.reg, "v-test", config.MinRancherVersion).(runtime.ReadCommand)
	return schema, wr.reg.Schema("v-test", config.MinRancherVersion)
}

// runSchemaHint runs a hint of the form "rancher schema <words>" through the
// schema command and returns the text it prints.
func runSchemaHint(t *testing.T, schema runtime.ReadCommand, hint string) string {
	t.Helper()
	words, ok := strings.CutPrefix(hint, "rancher schema ")
	require.True(t, ok, "the hint %q is a schema command", hint)
	in := cmdtest.Input{Flag: map[string]bool{}}
	for w := range strings.FieldsSeq(words) {
		if w == "--kind" {
			in.Flag["kind"] = true
			continue
		}
		in.Pos = append(in.Pos, w)
	}
	res, err := schema.Execute(t.Context(), in, nil)
	require.NoError(t, err, "the hint %q runs", hint)
	return res.Text
}

// TestEveryKindHasACreateAndDeleteEntry asserts that every kind row of the
// schema manifest has the verbs create, get, patch and delete; that a refused
// or absent verb has a note; that the create entry of a row with
// NoCreateViaManifest is refused with that note, and the create entry of every
// other row is available with a note that starts with the row's CreatedBy,
// gives the create resource command with the gates of the row (--apply --yes
// for a sensitive row, else --apply), says what the create command does beyond
// the object for a row of manifestCreatesOnlyTheObject, and ends with the row's
// CreateWarning; that the unknown-command text of a row whose name is a create
// command of other rows says what that command creates;
// and that the create and delete entries carry the text and the hint of the
// unknown-command error.
func TestEveryKindHasACreateAndDeleteEntry(t *testing.T) {
	for _, sk := range schemaManifest(t).Kinds {
		t.Run(sk.Name, func(t *testing.T) {
			k, ok := kinds.ByKey(sk.Key)
			require.True(t, ok)
			assert.ElementsMatch(t, []string{"create", "get", "patch", "delete"}, slices.Collect(maps.Keys(sk.Verbs)))
			for verb, vs := range sk.Verbs {
				if vs.State != runtime.VerbAvailable {
					assert.NotEmpty(t, vs.Note, "a %s %s has a note", vs.State, verb)
				}
			}
			create := sk.Verbs["create"]
			if k.NoCreateViaManifest != "" {
				assert.Equal(t, runtime.VerbRefused, create.State)
				assert.Equal(t, k.NoCreateViaManifest, create.Note)
			} else {
				note := plainText(create.Note)
				assert.Equal(t, runtime.VerbAvailable, create.State)
				assert.True(t, strings.HasPrefix(note, k.CreatedBy), "the note starts with CreatedBy: %s", note)
				assert.Contains(t, note, "`rancher create resource -f <file>")
				gates := "and add --apply after reading the preview"
				if k.Sensitive {
					gates = "and add --apply --yes after reading the preview"
				}
				assert.Contains(t, note, gates)
				if k.CreateWarning != "" {
					assert.True(t, strings.HasSuffix(create.Note, "; "+k.CreateWarning), "the note ends with the warning")
				}
				if also, ok := manifestCreatesOnlyTheObject[k.Key]; ok {
					assert.Contains(t, note, "; a manifest creates only the "+k.K8sKind+", while the command also "+also)
				}
				for cmd, keys := range createCommandKinds {
					if string(cmd) == "create "+k.Name && !slices.Contains(keys, k.Key) {
						assert.Contains(t, plainText(create.NoCommandDetail), "(`rancher "+string(cmd)+"` creates a ", "the text says what %s creates", cmd)
					}
				}
			}
			for _, verb := range kindVerbsWithoutACommand {
				assert.NotEmpty(t, sk.Verbs[verb].NoCommandDetail, verb)
				assert.NotEmpty(t, sk.Verbs[verb].HintCommand, verb)
			}
		})
	}
}

// kindsWithACreatedBy are the rows whose create note starts with a sentence
// that says what creates their objects.
var kindsWithACreatedBy = []string{
	"node", "bundle", "bundledeployment", "fleetcluster", "capicluster",
	"capimachine", "capimachineset", "capimachinedeployment", "setting",
	"feature", "event", "clusterregistrationtoken", "nodedriver",
}

// TestOnlyTheReviewedRowsHaveACreatedBySentence asserts that a row has a
// CreatedBy sentence exactly when kindsWithACreatedBy lists it, and that the
// create note of each listed row starts with its sentence.
func TestOnlyTheReviewedRowsHaveACreatedBySentence(t *testing.T) {
	m := schemaManifest(t)
	for _, key := range kindsWithACreatedBy {
		_, ok := kinds.ByKey(key)
		require.True(t, ok, "%s is a kind row", key)
	}
	for _, sk := range m.Kinds {
		t.Run(sk.Name, func(t *testing.T) {
			k, ok := kinds.ByKey(sk.Key)
			require.True(t, ok)
			listed := slices.Contains(kindsWithACreatedBy, k.Key)
			assert.Equal(t, listed, k.CreatedBy != "", "%s has a CreatedBy sentence exactly when it is listed", k.Key)
			if listed {
				assert.Equal(t, runtime.VerbAvailable, sk.Verbs["create"].State)
				assert.True(t, strings.HasPrefix(plainText(sk.Verbs["create"].Note), k.CreatedBy+"; "))
			}
		})
	}
}

// TestUnknownCreateCommandSaysWhetherACommandHasThatName asserts the words
// that start the unknown-command text of every kind with an available
// create: "no create command has that name" for a kind that a create command
// creates and for a kind named like a registered create command, "<name> has
// no create command" for every other kind, and for the management cluster
// row, named like the command that creates provisioning clusters, the text
// that says what that command creates. Only the management cluster row is
// named like a create command of another kind.
func TestUnknownCreateCommandSaysWhetherACommandHasThatName(t *testing.T) {
	m := schemaManifest(t)
	registered := registeredSelectors(m)
	for _, sk := range m.Kinds {
		t.Run(sk.Name, func(t *testing.T) {
			create := sk.Verbs["create"]
			if create.State != runtime.VerbAvailable {
				return
			}
			text := plainText(create.NoCommandDetail)
			_, hasCommand := kindCreateCommand(sk.Key)
			named := registered["create "+sk.Name]
			switch {
			case sk.Key == "managementcluster":
				assert.True(t, strings.HasPrefix(text, "the cluster kind (a management cluster) has no create command of that name (`rancher create cluster` creates a provisioning cluster) - "), text)
			case hasCommand || named:
				assert.True(t, strings.HasPrefix(text, "no create command has that name - "), text)
			default:
				assert.True(t, strings.HasPrefix(text, sk.Name+" has no create command - "), text)
			}
		})
	}
}

// TestOnlyTheManagementClusterRowIsDescribedBeyondItsName asserts that
// kindPlainNames has the management cluster row only, that its kind is
// described as "a management cluster" in the unknown-command text of a
// delete, and that every other kind with no delete command is named by its
// name there.
func TestOnlyTheManagementClusterRowIsDescribedBeyondItsName(t *testing.T) {
	assert.Equal(t, map[string]string{"managementcluster": "management cluster"}, kindPlainNames)
	for _, sk := range schemaManifest(t).Kinds {
		t.Run(sk.Name, func(t *testing.T) {
			del := sk.Verbs["delete"]
			if del.State != runtime.VerbAbsent {
				return
			}
			want := sk.Name + " cannot be deleted"
			if sk.Key == "managementcluster" {
				want = "a management cluster cannot be deleted"
			}
			assert.True(t, strings.HasPrefix(plainText(del.NoCommandDetail), want), plainText(del.NoCommandDetail))
		})
	}
}

// TestEveryCreatingCommandDeclaresItsKinds asserts that every registered
// create command, and grant, has a row in createCommandKinds or in
// createCommandsWithoutAKind with a reason, and no row is for a command that
// is not registered; that every key of createCommandKinds is a kind row and
// every key of manifestCreatesOnlyTheObject is a key of createCommandKinds; and
// that the create note of each kind in the table gives each command the table
// has for it and no other command of the table.
func TestEveryCreatingCommandDeclaresItsKinds(t *testing.T) {
	m := schemaManifest(t)
	registered := map[string]bool{}
	for _, c := range m.Commands {
		if strings.HasPrefix(c.Name, "create ") || c.Name == "grant" {
			registered[c.Name] = true
			_, with := createCommandKinds[clierr.CommandWord(c.Name)]
			reason, without := createCommandsWithoutAKind[clierr.CommandWord(c.Name)]
			assert.True(t, with != without, "%s has a row in exactly one of createCommandKinds and createCommandsWithoutAKind", c.Name)
			if without {
				assert.NotEmpty(t, reason, "%s has a reason", c.Name)
			}
		}
	}
	rowOf := map[string]clierr.CommandWord{}
	for cmd, keys := range createCommandKinds {
		assert.True(t, registered[string(cmd)], "%s in createCommandKinds is a registered command", cmd)
		for _, key := range keys {
			_, ok := kinds.ByKey(key)
			assert.True(t, ok, "%s: %s is a kind row key", cmd, key)
			prev, twice := rowOf[key]
			assert.False(t, twice, "%s is in the rows of %s and %s", key, prev, cmd)
			rowOf[key] = cmd
		}
	}
	for key := range manifestCreatesOnlyTheObject {
		_, ok := rowOf[key]
		assert.True(t, ok, "%s in manifestCreatesOnlyTheObject is a key of createCommandKinds", key)
	}
	for cmd := range createCommandsWithoutAKind {
		assert.True(t, registered[string(cmd)], "%s in createCommandsWithoutAKind is a registered command", cmd)
	}
	refers := func(note string, cmd clierr.CommandWord) bool {
		w := "rancher " + string(cmd)
		return strings.Contains(note, w+" ") || strings.Contains(note, w+"`") || strings.Contains(note, w+"'")
	}
	for _, sk := range m.Kinds {
		own, ok := rowOf[sk.Key]
		if !ok {
			continue
		}
		note := plainText(sk.Verbs["create"].Note)
		for cmd := range createCommandKinds {
			assert.Equal(t, cmd == own, refers(note, cmd), "the create note of %s and %s: %s", sk.Name, cmd, note)
		}
	}
}

// TestSchemaVerbKindWithoutACommandSaysHowToCreateOrDelete asserts, for every
// spelling of every kind and the verbs create and delete, that
// `rancher schema <verb> <spelling>` shows the card of the command when
// `<verb> <spelling>` is one, and otherwise fails VALIDATION with the
// message `unknown command "<verb> <spelling>"; ` followed by the entry's
// NoCommandDetail, which contains the entry's note, and with the entry's
// HintCommand as the hint; that the hint of a refused or absent entry is the
// kind card (`rancher schema --kind <name>`) and runs; and that with --kind
// the lookup is the kind-only error.
func TestSchemaVerbKindWithoutACommandSaysHowToCreateOrDelete(t *testing.T) {
	schema, m := realSchema(t)
	registered := registeredSelectors(m)
	for _, sk := range m.Kinds {
		for _, spelling := range kindSpellings(sk) {
			for _, verb := range kindVerbsWithoutACommand {
				sel := verb + " " + spelling
				t.Run(sel, func(t *testing.T) {
					vs := sk.Verbs[verb]
					_, err := schema.Execute(t.Context(), cmdtest.Input{Pos: []string{verb, spelling}}, nil)
					if registered[sel] {
						require.NoError(t, err, "a registered command shows its card")
						return
					}
					ce, ok := errors.AsType[*clierr.Error](err)
					require.True(t, ok, "%v", err)
					assert.Equal(t, clierr.CodeValidation, ce.Code)
					assert.Equal(t, fmt.Sprintf("unknown command %q; %s", sel, vs.NoCommandDetail), ce.Message)
					if vs.Note != "" {
						assert.Contains(t, ce.Message, vs.Note, "the message has the entry's note")
					}
					assert.Equal(t, vs.HintCommand, ce.Hint)
					text := runSchemaHint(t, schema, ce.Hint)
					if vs.State != runtime.VerbAvailable {
						assert.Equal(t, "rancher schema --kind "+sk.Name, ce.Hint)
						assert.True(t, strings.HasPrefix(text, "kind: "+sk.Name+"\n"), "the hint shows the kind card")
					}
					_, err = schema.Execute(t.Context(), cmdtest.Input{Pos: []string{verb, spelling}, Flag: map[string]bool{"kind": true}}, nil)
					require.ErrorContains(t, err, fmt.Sprintf("unknown kind %q", sel))
				})
			}
		}
	}
}

// TestSchemaGetCommandSaysWhichCommandToLookUp asserts, for every registered command
// and named group N for which `get N` is no command, that `rancher schema
// get N` (as separate arguments and as one quoted argument) fails VALIDATION,
// says that N is a command, or a command group when N is only a group, and
// gives `rancher schema N` as the hint, which runs.
func TestSchemaGetCommandSaysWhichCommandToLookUp(t *testing.T) {
	schema, m := realSchema(t)
	registered := registeredSelectors(m)
	names := map[string]string{}
	for _, g := range m.Groups {
		if g.Name != "" {
			names[g.Name] = "command group"
		}
	}
	for _, c := range m.Commands {
		names[c.Name] = "command"
	}
	for name, noun := range names {
		if registered["get "+name] {
			continue
		}
		t.Run(name, func(t *testing.T) {
			sel := "get " + name
			for _, pos := range [][]string{strings.Fields(sel), {sel}} {
				_, err := schema.Execute(t.Context(), cmdtest.Input{Pos: pos}, nil)
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Equal(t, fmt.Sprintf("unknown command %q; %s is a %s: to see it, run: rancher schema %s", sel, name, noun, name), ce.Message)
				assert.Equal(t, "rancher schema "+name, ce.Hint)
				runSchemaHint(t, schema, ce.Hint)
			}
		})
	}
}

// TestEveryKindVerbWithoutACommandPrintsItsNote asserts, for every spelling
// of every kind and the verbs create and delete with no command of that
// spelling, that `rancher <verb> <spelling>` fails VALIDATION with the text
// and the hint of `rancher schema <verb> <spelling>`: the message
// `unknown command "<spelling>"; ` followed by the entry's NoCommandDetail,
// which contains the note the schema manifest has for that kind and verb,
// and the hint HintCommand. Not parallel: run sets the captured command line
// and the test sets the process environment.
func TestEveryKindVerbWithoutACommandPrintsItsNote(t *testing.T) {
	exitEnv(t)
	m := schemaManifest(t)
	registered := registeredSelectors(m)
	dir := t.TempDir()
	root, err := BuildRoot("v-test")
	require.NoError(t, err)
	for _, sk := range m.Kinds {
		for _, spelling := range kindSpellings(sk) {
			for _, verb := range kindVerbsWithoutACommand {
				if registered[verb+" "+spelling] {
					continue
				}
				t.Run(verb+" "+spelling, func(t *testing.T) {
					vs := sk.Verbs[verb]
					var out, errOut strings.Builder
					root.Writer, root.ErrWriter = &out, &errOut
					got := run(t.Context(), root, []string{"rancher", "--config", dir, "-o", "json", verb, spelling})
					require.NotNil(t, got.err, "stderr: %s", errOut.String())
					assert.Equal(t, clierr.CodeValidation, got.err.Code)
					assert.Equal(t, fmt.Sprintf("unknown command %q; %s", spelling, vs.NoCommandDetail), got.err.Message)
					if vs.Note != "" {
						assert.Contains(t, got.err.Message, vs.Note, "the message has the note of the schema manifest")
					}
					assert.Equal(t, vs.HintCommand, got.err.Hint)
					var env errEnvelope
					require.NoError(t, json.Unmarshal([]byte(errOut.String()), &env))
					assert.Equal(t, vs.HintCommand, env.Data.Error.Hint)
				})
			}
		}
	}
}

// TestEveryKindCardPrintsEveryVerb asserts that the text card of every kind
// (`rancher schema --kind <name>`) prints one line for each entry of its
// verbs, in the order create, get, patch, delete, and that each line has
// the entry's note.
func TestEveryKindCardPrintsEveryVerb(t *testing.T) {
	schema, m := realSchema(t)
	for _, sk := range m.Kinds {
		t.Run(sk.Name, func(t *testing.T) {
			res, err := schema.Execute(t.Context(), cmdtest.Input{Pos: []string{sk.Name}, Flag: map[string]bool{"kind": true}}, nil)
			require.NoError(t, err)
			_, verbs, ok := strings.Cut(res.Text, "\nverbs:\n")
			require.True(t, ok, res.Text)
			var lines []string
			for line := range strings.SplitSeq(verbs, "\n") {
				if strings.HasPrefix(line, "  ") {
					lines = append(lines, line)
				}
			}
			require.Len(t, lines, len(sk.Verbs), res.Text)
			for i, verb := range []string{"create", "get", "patch", "delete"} {
				assert.True(t, strings.HasPrefix(lines[i], "  "+verb+": "), "line %d is the %s entry: %s", i, verb, lines[i])
				if note := sk.Verbs[verb].Note; note != "" {
					assert.True(t, strings.HasSuffix(lines[i], " - "+note), "the %s line ends with its note", verb)
				}
			}
		})
	}
}
