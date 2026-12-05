package cli

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// TestEveryCommandHasAProfileObjectForm asserts the form the results of
// every command of the manifest carry the profile object in: full for a
// mutating command, short for a read-only one, the form of the table of
// local commands for a local command that acts with a profile, and none for
// the commands that act with no profile (the exec plugin commands, the
// commands that read no directory and the ones that only warn).
func TestEveryCommandHasAProfileObjectForm(t *testing.T) {
	restoreRawArgv(t)
	counts := map[string]int{}
	for _, c := range profileCommands(t) {
		form, ok := profileResultForm(c.desc)
		want, wantOK := output.ProfileForm(0), false
		switch {
		case c.class != profileChecked && c.class != profileSelfChecked:
		case c.desc.CommandType == runtime.Mutating:
			want, wantOK = output.ProfileFull, true
		case c.desc.CommandType == runtime.ReadOnly:
			want, wantOK = output.ProfileShort, true
		default:
			want, wantOK = localProfileForms[c.name]
		}
		assert.Equal(t, wantOK, ok, "%s carries an object", c.name)
		assert.Equal(t, want, form, "%s", c.name)
		label := "none"
		if ok {
			label = map[output.ProfileForm]string{output.ProfileFull: "full", output.ProfileShort: "short", output.ProfileNameOnly: "name-only"}[form]
		}
		counts[label]++
	}
	for _, name := range []string{"auth login", "auth logout", "auth delete-profile", "auth set-default-profile", "auth set-server-ca"} {
		assert.Equal(t, output.ProfileNameOnly, localProfileForms[name], name)
	}
	assert.Equal(t, output.ProfileShort, localProfileForms["auth status"])
	assert.Equal(t, output.ProfileFull, localProfileForms["kubeconfig"])
	t.Logf("forms: %v", counts)
}

// TestEveryLocalCommandThatActsWithAProfileHasAForm asserts that every
// local command whose class says it acts with a profile has a row in the
// table of local forms, and that every row names such a command.
func TestEveryLocalCommandThatActsWithAProfileHasAForm(t *testing.T) {
	restoreRawArgv(t)
	acting := map[string]bool{}
	for _, c := range profileCommands(t) {
		if c.desc.CommandType != runtime.Local || c.class != profileChecked && c.class != profileSelfChecked {
			continue
		}
		acting[c.name] = true
		_, ok := localProfileForms[c.name]
		assert.True(t, ok, "%s acts with a profile and has no form", c.name)
	}
	for name := range localProfileForms {
		assert.True(t, acting[name], "the form of %s names no local command that acts with a profile", name)
	}
	assert.Len(t, acting, 7)
}

// TestOnlyLogoutAllAndClearOfTheDefaultNameNoProfile asserts that a line
// names no profile to act on for --all only on auth logout and for --clear
// only on auth set-default-profile: another command that declares a flag of
// either name and is given it still carries the object.
func TestOnlyLogoutAllAndClearOfTheDefaultNameNoProfile(t *testing.T) {
	leaf := &Command{Name: "x", Flags: []*Flag{{Name: "all", Kind: boolFlag}, {Name: "clear", Kind: boolFlag}, {Name: "url", Kind: stringFlag}}}
	root := link(&Command{Name: "rancher", Version: "v-test", Commands: []*Command{leaf}})
	p := parseLine(root, []string{"x", "--all", "--clear"})
	in := &Input{p: &p, level: p.end.level}
	flags := []runtime.ArgSpec{{Name: "all"}, {Name: "clear"}, {Name: "url"}}
	for name, want := range map[string]bool{
		"auth logout":              true,
		"auth set-default-profile": true,
		"auth login":               false,
		"auth delete-token":        false,
		"delete namespace":         false,
		"get cluster":              false,
	} {
		d := runtime.Descriptor{Name: name, CommandType: runtime.Mutating, Flags: flags}
		assert.Equal(t, want, namesNoProfile(d, in, profileRun{}), name)
	}
}

// TestSetDefaultProfileNamesNoProfileWithoutANameOrClear asserts that
// auth set-default-profile names no profile to act on when the line has no
// name and no --clear (its refusal lists the profiles), and names one when
// the line gives a name.
func TestSetDefaultProfileNamesNoProfileWithoutANameOrClear(t *testing.T) {
	leaf := &Command{Name: "x", Flags: []*Flag{{Name: "clear", Kind: boolFlag}}}
	root := link(&Command{Name: "rancher", Version: "v-test", Commands: []*Command{leaf}})
	d := runtime.Descriptor{Name: "auth set-default-profile", CommandType: runtime.Local,
		Args: []runtime.ArgSpec{{Name: "name"}}, Flags: []runtime.ArgSpec{{Name: "clear"}}}
	for name, tc := range map[string]struct {
		words []string
		want  bool
	}{
		"no name, no --clear": {[]string{"x"}, true},
		"--clear":             {[]string{"x", "--clear"}, true},
		"an empty name":       {[]string{"x", ""}, true},
		"a name":              {[]string{"x", "prod"}, false},
	} {
		p := parseLine(root, tc.words)
		in := &Input{p: &p, level: p.end.level}
		assert.Equal(t, tc.want, namesNoProfile(d, in, profileRun{}), name)
	}
}
