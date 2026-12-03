package auth

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

func writeProfiles(t *testing.T, dir string, current string, names ...string) {
	t.Helper()
	servers := map[string]config.Server{}
	for _, n := range names {
		servers[n] = config.Server{URL: "https://" + n + ".example.com"}
	}
	cfg := cmdtest.WithEntries(&config.Config{DefaultProfile: current}, servers)
	cfg.SetPath(config.FilePath(dir))
	require.NoError(t, cfg.Write())
}

func profileIDs(cands []clierr.Candidate) []string {
	ids := make([]string, 0, len(cands))
	for _, c := range cands {
		ids = append(ids, c.ID)
	}
	return ids
}

func runSetDefault(t *testing.T, dir string, sel config.Selection, clear bool, args ...string) (runtime.Result, error) {
	t.Helper()
	in := cmdtest.Input{Pos: args, Flag: map[string]bool{"clear": clear}}
	return NewSetDefaultProfileFor(dir, sel).(runtime.ReadCommand).Execute(t.Context(), in, ui.Discard())
}

func defaultOnDisk(t *testing.T, dir string) string {
	t.Helper()
	cfg, err := config.Load(config.FilePath(dir))
	require.NoError(t, err)
	return cfg.DefaultProfile
}

// TestSetDefaultProfileSetsTheDefaultAndRendersText asserts the result words
// of auth set-default-profile: kind DefaultProfileSet, data defaultProfile,
// the text "default profile set to <name>", and that --clear leaves none.
func TestSetDefaultProfileSetsTheDefaultAndRendersText(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeProfiles(t, dir, "acme", "acme", "beta")

	res, err := runSetDefault(t, dir, config.Selection{}, false, "beta")
	require.NoError(t, err)
	assert.Equal(t, "DefaultProfileSet", res.Kind)
	assert.Equal(t, map[string]string{"defaultProfile": "beta"}, res.Data)
	assert.Equal(t, "default profile set to beta\n", res.Text)
	assert.Equal(t, "beta", defaultOnDisk(t, dir))

	res, err = runSetDefault(t, dir, config.Selection{}, true)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"defaultProfile": ""}, res.Data)
	assert.Equal(t, "default profile cleared\n", res.Text)
	assert.Empty(t, defaultOnDisk(t, dir), "--clear leaves none")
}

// TestSetDefaultProfileCompleteArgsOffersTheProfileNames asserts the argument
// completes from the entry names without the exec plugin's own login entries.
func TestSetDefaultProfileCompleteArgsOffersTheProfileNames(t *testing.T) {
	t.Parallel()
	view := cmdtest.View{Servers: []string{"acme", config.ExecLoginPrefix + "x", "beta"}}
	got := setDefaultProfileCmd{}.CompleteArgs(t.Context(), view, nil)
	assert.Equal(t, []string{"acme", "beta"}, got)
}

// TestSetDefaultProfileUnknownNameListsProfiles asserts an unknown name, or
// the name of a plugin login entry, is NOT_FOUND with the profiles as
// candidates in name order, and the default is left alone.
func TestSetDefaultProfileUnknownNameListsProfiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	want := []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf", "hotel"}
	writeProfiles(t, dir, "alpha", append(slicesClone(want), config.ExecLoginPrefix+"x")...)

	for _, name := range []string{"nope", config.ExecLoginPrefix + "x"} {
		_, err := runSetDefault(t, dir, config.Selection{}, false, name)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok)
		assert.Equal(t, clierr.CodeNotFound, ce.Code)
		assert.Equal(t, want, profileIDs(ce.Candidates))
		assert.Equal(t, "alpha", defaultOnDisk(t, dir))
	}
}

func slicesClone(s []string) []string { return append([]string(nil), s...) }

// TestSetDefaultProfileWithoutANameIsAmbiguousWhateverProfileTheRunNames asserts
// that neither --profile nor RANCHER_CLI_PROFILE makes the command act: with no
// argument and no --clear it is AMBIGUOUS_SELECTION with the candidates.
func TestSetDefaultProfileWithoutANameIsAmbiguousWhateverProfileTheRunNames(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeProfiles(t, dir, "alpha", "alpha", "bravo")
	for _, sel := range []config.Selection{{}, {Name: "bravo", Source: config.SelectedByFlag}, {Name: "bravo", Source: config.SelectedByVariable}} {
		_, err := runSetDefault(t, dir, sel, false)
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok)
		assert.Equal(t, clierr.CodeAmbiguousSelection, ce.Code)
		assert.Equal(t, []string{"alpha", "bravo"}, profileIDs(ce.Candidates))
		assert.Equal(t, "alpha", defaultOnDisk(t, dir))
	}
}

// TestSetDefaultProfileRefusesNameWithClearAndAProfileThatDiffers asserts the
// that a name with --clear, --profile with --clear, and a --profile that
// differs from the name argument are VALIDATION; the variable is ignored.
func TestSetDefaultProfileRefusesNameWithClearAndAProfileThatDiffers(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeProfiles(t, dir, "alpha", "alpha", "bravo")
	flag := func(name string) config.Selection { return config.Selection{Name: name, Source: config.SelectedByFlag} }
	for name, call := range map[string]func() (runtime.Result, error){
		"name and --clear":                              func() (runtime.Result, error) { return runSetDefault(t, dir, config.Selection{}, true, "bravo") },
		"--profile and --clear":                         func() (runtime.Result, error) { return runSetDefault(t, dir, flag("bravo"), true) },
		"--profile that differs from the name argument": func() (runtime.Result, error) { return runSetDefault(t, dir, flag("alpha"), false, "bravo") },
		"--profile that names none":                     func() (runtime.Result, error) { return runSetDefault(t, dir, flag("gone"), false, "bravo") },
	} {
		_, err := call()
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, name)
		assert.Equal(t, clierr.CodeValidation, ce.Code, name)
		assert.Equal(t, "alpha", defaultOnDisk(t, dir), name)
	}
	_, err := runSetDefault(t, dir, config.Selection{Name: "alpha", Source: config.SelectedByVariable}, false, "bravo")
	require.NoError(t, err, "the variable is ignored when an argument is given")
	assert.Equal(t, "bravo", defaultOnDisk(t, dir))
	_, err = runSetDefault(t, dir, flag("bravo"), false, "bravo")
	require.NoError(t, err, "a --profile equal to the name argument is accepted")
}
