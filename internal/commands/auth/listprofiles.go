package auth

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// listProfilesCmd is `auth list-profiles`: every profile and plugin login of
// the config directory, from config.yaml alone.
type listProfilesCmd struct {
	dir string
	// now is the clock the text compares an expiry with; time.Now in
	// production.
	now func() time.Time
}

// NewListProfiles builds the `auth list-profiles` command (local; reads
// config.yaml and the credential store variable, and nothing else).
func NewListProfiles(dir string) runtime.Command {
	return &listProfilesCmd{dir: dir, now: time.Now}
}

func (listProfilesCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "auth list-profiles",
		Usage: "List every profile and kubectl login with its server, user and credential",
		Desc: "Lists every profile and every kubectl login of the config directory, from config.yaml alone: no credential is read or checked and no request is sent. " +
			"Each has its name, its server URL, the user it records (its kind, id and login name; the login name is null when none is recorded, and a kubectl login records none) " +
			"and its credential, whose source is stored, helper or none, with the credential helper's name, who created the credential (provenance), the auth config, the token (its kind and name) and the recorded expiry. " +
			"defaultProfile is the default profile as config.yaml names it, the empty string for none. " +
			"To check a profile against its server, run `rancher auth status <name>`.",
		CommandType: runtime.Local,
		Examples:    []string{"rancher auth list-profiles", "rancher auth list-profiles -o json"},
		Shape:       runtime.ShapeText,
	}
}

// profileListEntry is one profile or plugin login of the list.
type profileListEntry struct {
	Name       string                  `json:"name"`
	URL        string                  `json:"url"`
	User       *config.UserReport      `json:"user"`
	Credential config.CredentialReport `json:"credential"`
}

// profileList is the JSON of the list.
type profileList struct {
	DefaultProfile string             `json:"defaultProfile"`
	Profiles       []profileListEntry `json:"profiles"`
	PluginLogins   []profileListEntry `json:"pluginLogins"`
}

func (c listProfilesCmd) Execute(_ context.Context, _ runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	cfg, err := config.Load(config.FilePath(c.dir))
	if err != nil {
		return runtime.Result{}, err
	}
	// A declared store the variable contradicts is a warning here, as in
	// config status: the list reads no credential and shows the declared
	// helper.
	policy, _, conflict := config.EffectivePolicyWithSource(cfg.CredentialStore)
	var warnings []string
	if conflict != nil {
		warnings = append(warnings, conflict.Error())
	}
	if cfg.DefaultProfile != "" && !cfg.HasProfile(cfg.DefaultProfile) {
		head := "config.yaml sets the default profile to " + clierr.ShellQuote(cfg.DefaultProfile) + ", and no profile has that name"
		if len(cfg.Profiles) == 0 {
			warnings = append(warnings, clierr.Text(head,
				clierr.Lead("; clear it with: "), clierr.NewCommand("auth set-default-profile").Flag("--clear")))
		} else {
			warnings = append(warnings, clierr.Text(head+"; <name> stands for a profile in the list",
				clierr.Lead("; set the default profile with: "), clierr.NewCommand("auth set-default-profile").Placeholder("<name>")))
		}
	}
	entries := func(m map[string]config.Server) []profileListEntry {
		out := make([]profileListEntry, 0, len(m))
		for _, name := range slices.Sorted(maps.Keys(m)) {
			s := m[name]
			out = append(out, profileListEntry{Name: name, URL: config.DisplayServerURL(s.URL), User: config.ReportUser(s), Credential: config.ReportCredential(s, policy)})
		}
		return out
	}
	list := profileList{DefaultProfile: cfg.DefaultProfile, Profiles: entries(cfg.Profiles), PluginLogins: entries(cfg.PluginLogins)}
	text := renderProfileList(list, c.now())
	res := runtime.Result{Kind: "ProfileList", Data: list, Text: text.Marked()}
	res.Warnings = warnings
	return res, nil
}

// renderProfileList is the text of the list: the profiles, then the plugin
// logins under their own heading, each a table. Every value from the file
// goes through the output filter; a user id is shown as IDText shows it.
func renderProfileList(l profileList, now time.Time) clierr.Filtered {
	var b clierr.Builder
	if len(l.Profiles) == 0 {
		b.WriteString(clierr.Text("no profiles; <new-name> stands for a name of your choice and <url> for the address of your Rancher server",
			clierr.Lead("; log in with: "), clierr.NewCommand(config.LoginWords).Placeholder("<new-name>").FlagText(" --url <url>")) + "\n")
	} else {
		writeProfileTable(&b, l.Profiles, true, l.DefaultProfile, now)
	}
	if len(l.PluginLogins) > 0 {
		b.WriteString("\nKUBECTL LOGINS\n")
		writeProfileTable(&b, l.PluginLogins, false, "", now)
	}
	return b.Filtered()
}

// writeProfileTable writes rows of e as a table with the columns of the
// list; with withDefault the first column is DEFAULT, which marks the row
// named def. A kubectl login cannot be the default profile, so its table has
// no DEFAULT column.
func writeProfileTable(b *clierr.Builder, e []profileListEntry, withDefault bool, def string, now time.Time) {
	var header []clierr.Filtered
	if withDefault {
		header = append(header, clierr.Plain("DEFAULT"))
	}
	header = append(header, clierr.Plain("NAME"), clierr.Plain("SERVER"), clierr.Plain("USER"), clierr.Plain("AUTH CONFIG"), clierr.Plain("CREDENTIAL"))
	rows := [][]clierr.Filtered{header}
	for _, p := range e {
		authConfig := clierr.Plain("none recorded")
		if p.Credential.AuthConfig != nil {
			authConfig = output.FilterValue(*p.Credential.AuthConfig)
		}
		var row []clierr.Filtered
		if withDefault {
			mark := ""
			if def != "" && p.Name == def {
				mark = "*"
			}
			row = append(row, clierr.Plain(mark))
		}
		row = append(row, output.FilterValue(p.Name), output.FilterValue(p.URL), listUser(p.User), authConfig, listCredential(p.Credential, now))
		rows = append(rows, row)
	}
	widths := make([]int, len(rows[0]))
	for _, r := range rows {
		for i, cell := range r {
			widths[i] = max(widths[i], cell.Width())
		}
	}
	for _, r := range rows {
		var line clierr.Filtered
		for i, cell := range r {
			if i > 0 {
				line = line.AppendString("  ")
			}
			line = line.Append(cell)
			if i < len(r)-1 {
				line = line.AppendString(strings.Repeat(" ", widths[i]-cell.Width()))
			}
		}
		b.Write(line.TrimRight(" "))
		b.WriteString("\n")
	}
}

// listUser is the USER cell: the login name and the user id, the login name
// alone when there is no id, the id marked "no login name recorded" when
// there is no name, or "none recorded".
func listUser(u *config.UserReport) clierr.Filtered {
	switch {
	case u == nil || (u.ID == "" && u.Name == nil):
		return clierr.Plain("none recorded")
	case u.Name != nil && u.ID == "":
		return output.FilterValue(*u.Name)
	case u.Name != nil:
		return output.FilterValue(*u.Name).AppendString(" (" + clierr.IDText(u.ID) + ")")
	default:
		return clierr.Plain(clierr.IDText(u.ID) + " (no login name recorded)")
	}
}

// listCredential is the CREDENTIAL cell: the helper's executable, none, or
// the recorded expiry, "expired <time>" when it is before now and
// "expires <time>" otherwise; an expiry that is not a time is shown as
// recorded after "expires".
func listCredential(c config.CredentialReport, now time.Time) clierr.Filtered {
	switch c.Source {
	case config.CredentialHelper:
		if c.Helper != nil {
			return clierr.Plain("helper ").Append(output.FilterValue(*c.Helper))
		}
		return clierr.Plain("helper")
	case config.CredentialNone:
		return clierr.Plain("none")
	}
	if c.ExpiresAt == nil {
		return clierr.Plain(string(c.Source))
	}
	label := "expires "
	if t, err := time.Parse(time.RFC3339, *c.ExpiresAt); err == nil && t.Before(now) {
		label = "expired "
	}
	return clierr.Plain(label).Append(output.FilterValue(*c.ExpiresAt))
}
