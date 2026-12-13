package cli

import (
	"maps"
	"regexp"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// quotedCommand matches a command in backticks or single quotes, and a
// command after a colon that runs to the end of the note or to the next
// semicolon.
var quotedCommand = regexp.MustCompile("`(rancher [^`]*)`|'(rancher [^']*)'|: (rancher [^;`']*)")

// noteCommands returns the commands a note gives.
func noteCommands(note string) []string {
	var out []string
	for _, m := range quotedCommand.FindAllStringSubmatch(plainText(note), -1) {
		for _, g := range m[1:] {
			if g != "" {
				out = append(out, strings.TrimSpace(g))
			}
		}
	}
	return out
}

// TestEveryNoteCommandRunsAsWritten asserts that every command in the note
// of the create, patch and delete entries of every kind, and in the
// unknown-command text of its create and delete entries, parses against the
// registry: the command exists; a command typed with nothing after its name
// is a reference to the command, and any other has an argument or placeholder for
// each required argument, every required flag, and only flags of the command
// or global flags, each value flag with a value; a `rancher schema` command
// runs; and the create resource command of a create note has --cluster for a
// downstream row or a row whose namespace is a cluster id, and --namespace
// for a row with a plain namespace.
func TestEveryNoteCommandRunsAsWritten(t *testing.T) {
	schema, m := realSchema(t)
	globals := map[string]runtime.ArgSpec{}
	for _, g := range m.GlobalFlags {
		for name := range strings.SplitSeq(g.Name, "/") {
			globals[strings.TrimLeft(name, "-")] = runtime.ArgSpec{Name: strings.TrimLeft(name, "-"), Type: g.Type}
		}
	}
	commands := map[string]runtime.SchemaCommand{}
	for _, c := range m.Commands {
		commands[c.Name] = c
	}
	for _, sk := range m.Kinds {
		for _, verb := range []string{"create", "patch", "delete"} {
			vs := sk.Verbs[verb]
			for _, text := range []string{vs.Note, vs.NoCommandDetail} {
				for _, line := range noteCommands(text) {
					t.Run(sk.Name+" "+verb+": "+line, func(t *testing.T) {
						checkNoteCommand(t, schema, commands, globals, sk, verb, line)
					})
				}
			}
		}
	}
}

func checkNoteCommand(t *testing.T, schema runtime.ReadCommand, commands map[string]runtime.SchemaCommand, globals map[string]runtime.ArgSpec, sk runtime.SchemaKind, verb, line string) {
	t.Helper()
	words := strings.Fields(line)[1:]
	var c runtime.SchemaCommand
	n := 0
	if len(words) >= 2 {
		if found, ok := commands[words[0]+" "+words[1]]; ok {
			c, n = found, 2
		}
	}
	if n == 0 && len(words) >= 1 {
		if found, ok := commands[words[0]]; ok {
			c, n = found, 1
		}
	}
	require.NotZero(t, n, "%q is no command", line)
	rest := words[n:]
	if len(rest) == 0 {
		return
	}
	if c.Name == "schema" {
		runSchemaHint(t, schema, line)
		return
	}
	flags := map[string]runtime.ArgSpec{}
	maps.Copy(flags, globals)
	for _, f := range c.Flags {
		flags[f.Name] = f
		for _, a := range f.Aliases {
			flags[a] = f
		}
	}
	var pos []string
	seen := map[string]bool{}
	for i := 0; i < len(rest); i++ {
		w := rest[i]
		if !strings.HasPrefix(w, "-") || w == "-" {
			pos = append(pos, w)
			continue
		}
		f, ok := flags[strings.TrimLeft(w, "-")]
		if !assert.True(t, ok, "%s is a flag of %s or a global flag", w, c.Name) {
			continue
		}
		seen[f.Name] = true
		if f.Type != "bool" {
			i++
			assert.Less(t, i, len(rest), "%s has a value", w)
		}
	}
	for i, a := range c.Args {
		if a.Required {
			assert.Greater(t, len(pos), i, "%s has its argument <%s>", c.Name, a.Name)
		}
	}
	for _, f := range c.Flags {
		if f.Required {
			assert.True(t, seen[f.Name], "%s has its required flag --%s", c.Name, f.Name)
		}
	}
	if c.Name == "create resource" && verb == "create" {
		assert.Equal(t, sk.Scope == "downstream" || sk.NamespacePolicy == "cluster", seen["cluster"], "--cluster for %s", sk.Name)
		assert.Equal(t, sk.NamespacePolicy == "plain", seen["namespace"], "--namespace for %s", sk.Name)
	}
}
