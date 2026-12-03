package config

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// SelectionSource says how a run chose its profile.
type SelectionSource int

const (
	// SelectedByDefault is a run that named no profile: the default applies.
	SelectedByDefault SelectionSource = iota
	// SelectedByFlag is a run given --profile.
	SelectedByFlag
	// SelectedByVariable is a run with RANCHER_CLI_PROFILE set.
	SelectedByVariable
)

// Selection is the profile one run uses, as typed: --profile, else
// RANCHER_CLI_PROFILE, else none (the default applies). It lives outside
// Config and is never written: Config.Write marshals the whole struct, and a
// field here would make a run's choice the default of every other process on
// the directory.
type Selection struct {
	Name   string
	Source SelectionSource
}

// NewSelection builds the selection of a run from the value of --profile and
// whether it was typed. It is the one place that reads RANCHER_CLI_PROFILE,
// which an empty value leaves unset. flagEmpty is true for a typed value that
// is empty or only blanks: the caller refuses it.
func NewSelection(flagValue string, flagTyped bool) (sel Selection, flagEmpty bool) {
	if flagTyped {
		if strings.TrimSpace(flagValue) == "" {
			return Selection{}, true
		}
		return Selection{Name: flagValue, Source: SelectedByFlag}, false
	}
	if v := os.Getenv(EnvProfile); v != "" {
		return Selection{Name: v, Source: SelectedByVariable}, false
	}
	return Selection{}, false
}

// Selected reports whether the run named a profile.
func (s Selection) Selected() bool { return s.Source != SelectedByDefault }

// Where is the flag or variable the name came from, for a message.
func (s Selection) Where() string {
	if s.Source == SelectedByVariable {
		return EnvProfile
	}
	return "--profile"
}

// typed is the name as the message says the run typed it.
func (s Selection) typed() string {
	if s.Source == SelectedByVariable {
		return EnvProfile + "=" + clierr.ShellQuote(s.Name)
	}
	return "--profile " + clierr.ShellQuote(s.Name)
}

// profileNames is the names of the profiles, sorted.
func (c *Config) profileNames() []string {
	return slices.Sorted(maps.Keys(c.Profiles))
}

// ProfileNames is the names --profile accepts, sorted.
func (c *Config) ProfileNames() []string { return c.profileNames() }

// HasProfile reports whether name is a profile, the entries --profile can
// name.
func (c *Config) HasProfile(name string) bool {
	_, ok := c.Profiles[name]
	return ok
}

// ErrUnknownProfile is the NOT_FOUND of a selection that names no entry,
// with the entries that can be named as candidates.
func (c *Config) ErrUnknownProfile(sel Selection) *clierr.Error {
	names := c.profileNames()
	msg := fmt.Sprintf("no profile named %s (given with %s)", clierr.ShellQuote(sel.Name), sel.Where())
	if len(names) == 0 {
		login := clierr.NewCommand(LoginWords).Placeholder("<name>").FlagText(" --url <url>")
		has := "the config directory has no profile yet"
		if len(c.PluginLogins) > 0 {
			has = "the config directory has only kubectl logins"
		}
		return clierr.New(clierr.CodeNotFound, clierr.Text(msg+"; "+has+"; <name> stands for a name of your choice and <url> for the address of your Rancher server",
			clierr.Lead("; create one with: "), login))
	}
	cands := make([]clierr.Candidate, 0, len(names))
	for _, n := range names {
		cands = append(cands, clierr.Candidate{ID: n, Name: n})
	}
	shown := names[:min(len(names), clierr.CandidateLimit)]
	msg += "; the profiles are " + strings.Join(shown, ", ")
	if len(names) > len(shown) {
		msg += fmt.Sprintf(" and %d more", len(names)-len(shown))
	}
	list := clierr.NewCommand("config status")
	return clierr.New(clierr.CodeNotFound, clierr.Text(msg, clierr.Lead("; list them with: "), list)).
		WithCandidatesCut(cands, clierr.CandidateLimit).WithHintCommand(list)
}

// selectedEntry is the profile the selection names, or the NOT_FOUND error
// of a name that no profile has.
func (c *Config) selectedEntry(sel Selection) (string, Server, error) {
	if !c.HasProfile(sel.Name) {
		return "", Server{}, c.ErrUnknownProfile(sel)
	}
	return sel.Name, c.Profiles[sel.Name], nil
}

// SelectionError is the refusal of a run whose selection by flag or variable
// cannot be used: a name that no profile has (NOT_FOUND, reported before the
// variables below; a set RANCHER_CLI_URL does not hide it), then
// RANCHER_CLI_URL for another server and RANCHER_CLI_TOKEN set (VALIDATION:
// the token may belong to another user than the profile's). A run that named
// no profile has none.
func (c *Config) SelectionError(sel Selection) error {
	if !sel.Selected() {
		return nil
	}
	_, s, err := c.selectedEntry(sel)
	if err != nil {
		return err
	}
	if v := os.Getenv(EnvURL); v != "" && !SameServerURL(v, s.URL) {
		return clierr.New(clierr.CodeValidation,
			sel.typed()+" is a profile at the server "+clierr.ShellQuote(s.URL)+", and "+EnvURL+" is "+clierr.ShellQuote(v)+
				"; two sources disagree: unset "+EnvURL+", or use a profile for that server")
	}
	if os.Getenv(EnvToken) != "" {
		return clierr.New(clierr.CodeValidation,
			sel.typed()+" conflicts with "+EnvToken+", which may be another user's; remove "+sel.Where()+" or unset "+EnvToken+", or use "+EnvURL+" with the token")
	}
	return nil
}
