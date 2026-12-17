package cli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/secret"
)

var errWaitFlagsClientUsed = errors.New("a client was used before the flags were validated")

// failingClients and failingRoots fail every use, so a command that reaches a
// client before refusing its flags shows up as a non-VALIDATION error.
type failingClients struct{}

func (failingClients) Cluster(context.Context, string) (engine.ClusterClient, error) {
	return nil, errWaitFlagsClientUsed
}

func (failingClients) ImpersonatedCluster(context.Context, string, engine.Impersonation) (engine.ClusterClient, error) {
	return nil, errWaitFlagsClientUsed
}

func (failingClients) ResolveCluster(context.Context, string) (string, error) {
	return "", errWaitFlagsClientUsed
}

type failingRoots struct{}

func (failingRoots) Root() (engine.RootClient, error) { return nil, errWaitFlagsClientUsed }

// waitFlagInput is an Input with string flags only and no positional
// argument, the shape of a get that names no object.
type waitFlagInput map[string]string

func (in waitFlagInput) String(name string) string     { return in[name] }
func (in waitFlagInput) Bool(string) bool              { return false }
func (in waitFlagInput) Strings(string) []string       { return nil }
func (in waitFlagInput) IsSet(name string) bool        { _, ok := in[name]; return ok }
func (in waitFlagInput) Secrets(string) []secret.Value { return nil }
func (in waitFlagInput) Args() []string                { return nil }

// declaredFlags lists the flag names a command declares.
func declaredFlags(c runtime.Command) []string {
	var out []string
	for _, f := range c.Describe().Flags {
		out = append(out, f.Name)
	}
	return out
}

// commandsDeclaringForWithoutWait names the commands that declare --for and
// not --wait: a --for that starts a wait belongs to a command that waits.
func commandsDeclaringForWithoutWait(cmds []runtime.Command) []string {
	var out []string
	for _, c := range cmds {
		flags := declaredFlags(c)
		if slices.Contains(flags, "for") && !slices.Contains(flags, "wait") {
			out = append(out, c.Describe().Name)
		}
	}
	return out
}

type stubCommand struct {
	name  string
	flags []string
}

func (s stubCommand) Describe() runtime.Descriptor {
	d := runtime.Descriptor{Name: s.name}
	for _, f := range s.flags {
		d.Flags = append(d.Flags, runtime.ArgSpec{Name: f, Type: "string"})
	}
	return d
}

// TestForWithoutWaitCheckFindsACommandDeclaringOnlyFor asserts the check
// reports a command that declares --for without --wait and passes one that
// declares both.
func TestForWithoutWaitCheckFindsACommandDeclaringOnlyFor(t *testing.T) {
	t.Parallel()
	only := stubCommand{name: "only for", flags: []string{"for", "timeout"}}
	both := stubCommand{name: "both", flags: []string{"wait", "for", "timeout"}}
	neither := stubCommand{name: "neither", flags: []string{"timeout"}}
	assert.Equal(t, []string{"only for"}, commandsDeclaringForWithoutWait([]runtime.Command{only, both, neither}))
	assert.Empty(t, commandsDeclaringForWithoutWait([]runtime.Command{both, neither}))
}

// wantGetWaitCommands is the get commands that declare --wait: the get of
// every kind but clusterregistrationtoken, whose get never waits.
func wantGetWaitCommands() []string {
	var want []string
	for _, k := range kinds.All() {
		if k.Name != "clusterregistrationtoken" {
			want = append(want, "get "+k.Name)
		}
	}
	return want
}

// TestOnlyGetDeleteAppAndNodeActionsDeclareTheWaitFlags asserts that the
// commands declaring --wait are exactly the generic gets, every delete,
// app install, app uninstall and app upgrade, and node drain and node
// stop-drain; and create cloud-credential, which declares --wait and no
// --timeout; that patch and the
// clusterregistrationtoken get do not offer a flag they ignore or refuse;
// that every delete declares --wait and --timeout and no --for, since a
// delete waits for the object to be gone and for nothing else; that no patch
// declares any of the three; and that every command declaring --for declares
// --wait. The --timeout of the access and oidc-client commands is a time
// limit, not a wait, and those commands declare no --wait. App install, app
// uninstall and app upgrade declare --wait and --timeout for their wait of
// Helm's run. Node drain and node stop-drain declare them for their wait of
// Rancher's drain. Create cloud-credential declares --wait for its wait until the
// new credential is readable, with a fixed limit. Create k3k-cluster declares
// --wait and --timeout for its wait until the k3k controller reports the new
// k3k Cluster ready. Create virtual-cluster declares them for its wait until
// the Rancher cluster is Active.
func TestOnlyGetDeleteAppAndNodeActionsDeclareTheWaitFlags(t *testing.T) {
	t.Parallel()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	cmds := wr.reg.Commands()

	var got, deletes []string
	for _, c := range cmds {
		name := c.Describe().Name
		flags := declaredFlags(c)
		if slices.Contains(flags, "wait") {
			got = append(got, name)
		}
		switch {
		case strings.HasPrefix(name, "delete "):
			deletes = append(deletes, name)
			assert.Contains(t, flags, "wait", name)
			assert.Contains(t, flags, "timeout", name)
			assert.NotContains(t, flags, "for", name)
		case strings.HasPrefix(name, "patch "):
			for _, flag := range []string{"wait", "for", "timeout"} {
				assert.NotContains(t, flags, flag, name)
			}
		}
	}
	require.NotEmpty(t, deletes)
	want := slices.Concat(wantGetWaitCommands(), deletes, []string{"app install", "app uninstall", "app upgrade", "extension install", "extension upgrade", "extension uninstall", "cluster upgrade", "cluster save-etcd-snapshot", "cluster restore-etcd-snapshot", "cluster rotate-certificates", "cluster rotate-encryption-keys", "node drain", "node stop-drain", "create cloud-credential", "create k3k-cluster", "create virtual-cluster"})
	assert.ElementsMatch(t, want, got)
	assert.Empty(t, commandsDeclaringForWithoutWait(cmds))
}

// TestEveryGetRefusesTheWaitFlagsWithoutAName asserts that, for every command
// declaring --wait, --for alone and --timeout alone start the wait and so
// refuse a missing resource argument as a VALIDATION error naming the flag,
// before the command reaches a client.
func TestEveryGetRefusesTheWaitFlagsWithoutAName(t *testing.T) {
	t.Parallel()
	want := wantGetWaitCommands()
	deps := runDeps{clients: failingClients{}, roots: failingRoots{}}
	seen := map[string]bool{}
	for _, e := range buildEntries() {
		name := e.make(runDeps{}).Describe().Name
		if !slices.Contains(want, name) {
			continue
		}
		seen[name] = true
		cmd, ok := e.make(deps).(runtime.ReadCommand)
		require.True(t, ok, name)
		for _, row := range []struct{ flag, value string }{{"for", "state=x"}, {"timeout", "1s"}} {
			t.Run(name+" "+row.flag, func(t *testing.T) {
				_, err := cmd.Execute(t.Context(), waitFlagInput{row.flag: row.value}, nil)
				var ce *clierr.Error
				require.ErrorAs(t, err, &ce)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Regexp(t, ` requires the (id|name) argument$`, ce.Message)
				require.ErrorContains(t, err, "--"+row.flag)
			})
		}
	}
	for _, name := range want {
		assert.True(t, seen[name], "no entry builds %s", name)
	}
}
