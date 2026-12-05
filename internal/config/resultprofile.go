package config

import "os"

// refusalStep is the step of a resolution that refused the run before its
// token read.
type refusalStep int

const (
	// refusedSelection: SelectionError refused the selection. The zero value
	// is no refusal.
	refusedSelection refusalStep = iota + 1
	// refusedURL: the URL that wins failed CheckServerURL.
	refusedURL
	// refusedServerCA: a run by RANCHER_CLI_URL alone reaches a server whose
	// profiles hold different CAs.
	refusedServerCA
	// refusedProfileCA: the selected or default profile is at a server whose
	// profiles hold different CAs.
	refusedProfileCA
)

// tokenStep is what the steps of one resolution before its token read found:
// the connection, the entry it chose and the refusal, if one of the steps
// refused the run.
type tokenStep struct {
	eff       Effective
	name      string
	entry     Server
	entryErr  error
	refusal   error
	refusedBy refusalStep
}

// beforeToken runs the steps of a resolution that come before the token
// read: the selection, the connection, the URL check and the two CA checks.
// It reads no credential, opens no store and sends nothing.
func (c *Config) beforeToken(sel Selection) tokenStep {
	if err := c.SelectionError(sel); err != nil {
		return tokenStep{refusal: err, refusedBy: refusedSelection}
	}
	eff, name, s, serverErr := c.connection(sel)
	r := tokenStep{eff: eff, name: name, entry: s, entryErr: serverErr}
	switch {
	// A refused URL ends the call before the token variable and before any
	// credential store read: a refused entry never reaches a store or an
	// exec helper.
	case eff.URLErr != nil:
		r.refusal, r.refusedBy = eff.URLErr, refusedURL
	case eff.serverCAErr != nil:
		r.refusal, r.refusedBy = eff.serverCAErr, refusedServerCA
	// A profile whose server's profiles hold different CAs is refused before
	// any credential read: which CA it should trust is not known.
	case r.atEntryServer():
		if err := c.CheckServerCA(name); err != nil {
			r.refusal, r.refusedBy = err, refusedProfileCA
		}
	}
	return r
}

// atEntryServer reports whether the run's URL is the server of the entry it
// chose.
func (r tokenStep) atEntryServer() bool {
	return r.entryErr == nil && SameServerURL(r.eff.URL, r.entry.URL)
}

// readsStoredToken reports whether a run with no RANCHER_CLI_TOKEN reads the
// entry's stored token: the URL still addresses the entry's server, and that
// server's URL has a scheme a store can be asked for.
func (r tokenStep) readsStoredToken() bool {
	return r.atEntryServer() && IsSupportedSchemeURL(r.entry.URL)
}

// RunProfile is the profile a run uses, as its config and environment say
// before any credential is read: the profile's name, the server URL in the
// display form, the user the profile records when the credential is the
// profile's stored login, the credential source (the helper's name for a
// credential helper) and how the profile was chosen. NameOnly is set when
// the selection or the connection refused the profile: only Name and
// ChosenBy are known then. PluginLogin is set when the name is a plugin
// login's.
type RunProfile struct {
	Name        string
	URL         string
	User        *User
	Source      CredentialSource
	Helper      string
	ChosenBy    string
	NameOnly    bool
	PluginLogin bool
}

// RunProfileOptions changes what RunProfileFor looks up.
type RunProfileOptions struct {
	// PluginLogins makes a name argument that no profile has resolve to the
	// plugin login of that name, for a command that acts on plugin logins
	// by name.
	PluginLogins bool
}

// RunProfileFor is the profile object of a run of c with sel. It runs the
// steps EffectiveFor runs before its token read, and the one check of the
// store policy the lazy store makes at the first credential call, from the
// variable and config.yaml and never the pin; it reads no file, opens no
// store and sends nothing. It is nil when the run resolves no profile and
// names none: no default profile, no URL, a run by RANCHER_CLI_URL alone
// refused by the CAs of the profiles at that server, or a URL with no
// credential to send to it.
func (c *Config) RunProfileFor(sel Selection, opts RunProfileOptions) *RunProfile {
	if opts.PluginLogins && sel.Source == SelectedByArgument && !c.HasProfile(sel.Name) {
		if _, ok := c.PluginLogins[sel.Name]; ok {
			return &RunProfile{Name: sel.Name, ChosenBy: chosenBy(sel.Source), NameOnly: true, PluginLogin: true}
		}
	}
	r := c.beforeToken(sel)
	switch r.refusedBy {
	case refusedSelection:
		return nameOnlyProfile(sel.Name, sel.Source)
	case refusedServerCA:
		return nil
	case refusedURL, refusedProfileCA:
		return nameOnlyProfile(r.eff.ServerName, sel.Source)
	}
	if r.eff.URL == "" {
		return nil
	}
	policy, conflict := EffectivePolicy(c.CredentialStore)
	fromToken := os.Getenv(EnvToken) != ""
	if !fromToken && r.readsStoredToken() && conflict != nil {
		return nameOnlyProfile(r.eff.ServerName, sel.Source)
	}
	p := &RunProfile{Name: r.eff.ServerName, URL: DisplayServerURL(r.eff.URL)}
	if p.Name != "" {
		p.ChosenBy = chosenBy(sel.Source)
	}
	switch {
	case fromToken:
		p.Source = TokenCredentialReport().Source
	case r.atEntryServer():
		p.Source = ReportCredential(r.entry, policy).Source
		if p.Source == CredentialHelper {
			p.Helper, _ = execHelperName(policy)
		}
		if u := ReportUser(r.entry); u != nil && p.Source == CredentialStored {
			p.User = &User{Kind: u.Kind, ID: u.ID}
		}
	default:
		// RANCHER_CLI_URL names another server and no token is set: the run
		// has no credential to send.
		return nil
	}
	return p
}

// NamedProfileFor is the name-only profile object of a run of c with sel for
// a command that acts on a profile's own record by its name: the profile sel
// names, else the default profile of c. It runs none of the steps of a
// connection: such a command acts on the profile by its name, whatever
// server RANCHER_CLI_URL names. It is nil when the run names no profile and
// the default names none. With opts.PluginLogins, a name argument that is a
// plugin login's and no profile's names that plugin login.
func (c *Config) NamedProfileFor(sel Selection, opts RunProfileOptions) *RunProfile {
	if sel.Selected() {
		p := nameOnlyProfile(sel.Name, sel.Source)
		if p != nil && opts.PluginLogins && sel.Source == SelectedByArgument && !c.HasProfile(sel.Name) {
			_, p.PluginLogin = c.PluginLogins[sel.Name]
		}
		return p
	}
	if c.DefaultProfile == "" || !c.HasProfile(c.DefaultProfile) {
		return nil
	}
	return nameOnlyProfile(c.DefaultProfile, SelectedByDefault)
}

// WithoutStoredToken is p after the token read found no token for the
// profile's stored login: the credential source is none and the user is not
// known.
func (p *RunProfile) WithoutStoredToken() *RunProfile {
	if p == nil || p.NameOnly {
		return p
	}
	out := *p
	out.Source, out.Helper, out.User = CredentialNone, "", nil
	return &out
}

// nameOnlyProfile is the object of a refused profile: its name and how it
// was chosen, nil when there is no name.
func nameOnlyProfile(name string, source SelectionSource) *RunProfile {
	if name == "" {
		return nil
	}
	return &RunProfile{Name: name, ChosenBy: chosenBy(source), NameOnly: true}
}

// chosenBy is the word the profile object says how the profile was chosen
// with.
func chosenBy(source SelectionSource) string {
	switch source {
	case SelectedByFlag:
		return "flag"
	case SelectedByVariable:
		return "variable"
	case SelectedByArgument:
		return "argument"
	case SelectedByDefault:
		return "default"
	}
	return ""
}
