package auth

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestTheLoginAndItsCompletionRefuseAProfileNameTheSameWay asserts that
// loginByProfile and checkSelectedProfile, which the login and the completion
// of --auth-provider both call, tell whether the login takes its profile from
// the selection and refuse the name as each row says, over a name argument, a
// selection, --url and a config. Every row that is refused also runs Execute,
// which refuses before any request, with the same code and message.
func TestTheLoginAndItsCompletionRefuseAProfileNameTheSameWay(t *testing.T) {
	t.Parallel()
	dir, store := cmdtest.FilePolicyDir(t)
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	cmdtest.SetEntry(cfg, "prod", config.Server{URL: "https://prod.example.com"})
	cmdtest.SetEntry(cfg, "qa", config.Server{URL: "https://qa.example.com"})
	cmdtest.SetEntry(cfg, "exec-login-x", config.Server{URL: "https://x.example.com", Provenance: clierr.ProvenanceExecLogin})
	require.NoError(t, cfg.Write())

	flag := func(name string) config.Selection { return config.Selection{Name: name, Source: config.SelectedByFlag} }
	variable := func(name string) config.Selection {
		return config.Selection{Name: name, Source: config.SelectedByVariable}
	}
	const (
		validation = clierr.CodeValidation
		notFound   = clierr.CodeNotFound
	)
	rows := []struct {
		name      string
		arg       string
		sel       config.Selection
		url       string
		byProfile bool
		refused   string
	}{
		{name: "no name and no selection"},
		{name: "a name argument", arg: "prod"},
		{name: "--profile", sel: flag("prod"), byProfile: true},
		{name: "the variable", sel: variable("prod"), byProfile: true},
		{name: "a name argument over the variable", arg: "prod", sel: variable("qa")},
		{name: "a name argument over the selection made from it", arg: "prod", sel: config.NewArgumentSelection("prod")},
		{name: "an unknown --profile, no --url", sel: flag("nope"), refused: notFound},
		{name: "an unknown profile in the variable, no --url", sel: variable("nope"), refused: notFound},
		{name: "an unknown --profile, with --url", sel: flag("nope"), url: "https://new.example.com", byProfile: true},
		{name: "a reserved name as the argument", arg: "exec-login-x", refused: validation},
		{name: "a legacy slot as the argument", arg: "legacy:x", refused: validation},
		{name: "a reserved name as --profile with --url", sel: flag("exec-login-x"), url: "https://x.example.com", refused: validation},
		{name: "a kubectl login as --profile, no --url", sel: flag("exec-login-x"), refused: notFound},
		{name: "a kubectl login as the variable, no --url", sel: variable("exec-login-x"), refused: notFound},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			byProfile, err := loginByProfile(row.arg, row.sel, row.url)
			if err == nil {
				name := row.arg
				if byProfile {
					name = row.sel.Name
				}
				err = checkSelectedProfile(cfg, name, byProfile, row.url, row.sel)
			}
			if row.refused == "" {
				require.NoError(t, err)
				assert.Equal(t, row.byProfile, byProfile)
				return
			}
			got, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "got %v", err)
			assert.Equal(t, row.refused, got.Code)

			cmd := newPlainLoginCmd(dir, store)
			cmd.selection = row.sel
			in := cmdtest.Input{Str: map[string]string{"url": row.url}}
			if row.arg != "" {
				in.Pos = []string{row.arg}
			}
			_, runErr := cmd.Execute(t.Context(), in, ui.Discard())
			ran, ok := errors.AsType[*clierr.Error](runErr)
			require.True(t, ok, "Execute gave %v", runErr)
			assert.Equal(t, got.Code, ran.Code)
			assert.Equal(t, got.Message, ran.Message)
		})
	}
}

// TestALoginRefusesAReservedNameBeforeItReadsTheConfig asserts a reserved
// name typed as the argument is refused as VALIDATION even when config.yaml
// cannot be read: the refusal depends on the input alone and comes first.
func TestALoginRefusesAReservedNameBeforeItReadsTheConfig(t *testing.T) {
	t.Parallel()
	dir, store := cmdtest.FilePolicyDir(t)
	require.NoError(t, os.WriteFile(config.FilePath(dir), []byte("profiles: [not a map\n"), 0o600))
	cmd := newPlainLoginCmd(dir, store)
	_, err := cmd.Execute(t.Context(), cmdtest.Input{Pos: []string{"exec-login-x"}}, ui.Discard())
	got, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	assert.Equal(t, clierr.CodeValidation, got.Code)
	assert.Contains(t, got.Message, "reserved for kubectl logins")
}

// TestACompletionTargetRefusesABlankNameArgument asserts a name argument that
// is empty or only white space gives no target, with or without --url, as
// the command refuses it before it runs.
func TestACompletionTargetRefusesABlankNameArgument(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{DefaultProfile: "prod", Profiles: map[string]config.Server{"prod": {URL: "https://prod.example.com"}}}
	for _, blank := range []string{"", " ", "  "} {
		for _, tail := range [][]string{{blank}, {blank, "--url", "https://x.example.com"}} {
			req := completion.Request{Flag: "auth-provider", Positionals: []string{blank}, Tail: tail}
			_, _, ok := loginCmd{}.CompletionTarget(cfg, config.Selection{}, req)
			assert.False(t, ok, "name argument %q, line %q", blank, tail)
		}
	}
	req := completion.Request{Flag: "auth-provider", Positionals: []string{"prod"}, Tail: []string{"prod"}}
	server, _, ok := loginCmd{}.CompletionTarget(cfg, config.Selection{}, req)
	require.True(t, ok)
	assert.Equal(t, "https://prod.example.com", server)
}
