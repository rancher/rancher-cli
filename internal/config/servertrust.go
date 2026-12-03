package config

import (
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// SetServerCAWords sets the CA of every profile at a profile's server; the
// profile follows.
const SetServerCAWords clierr.CommandWord = "auth set-server-ca"

// ServerTrust is how the CLI verifies one server: the CA (a path or a PEM;
// empty for the system roots) and, for a certificate accepted at the trust
// prompt, its fingerprint.
type ServerTrust struct {
	CA          string
	Fingerprint string
}

// SetEntryTrust writes trust for name, a profile or plugin login c holds, and
// returns the names whose trust changed, sorted. For a profile it is the CA
// of the profile's server: every profile at that canonical URL takes the CA
// and the fingerprint, and none keeps caFromEnvironment, since the saved CA
// is what each of them connects with now. A plugin login keeps a CA of its
// own: only its own changes. It is the one writer of a profile's CA: the
// login's trust step and auth set-server-ca call it, and the caller writes
// the file.
func (c *Config) SetEntryTrust(name string, trust ServerTrust) []string {
	e, ok := c.LookupEntry(name)
	if !ok {
		return nil
	}
	if IsExecLoginEntryName(name) {
		if e.CA == trust.CA && e.CAFingerprint == trust.Fingerprint && !e.CAFromEnvironment {
			return nil
		}
		e.CA, e.CAFingerprint, e.CAFromEnvironment = trust.CA, trust.Fingerprint, false
		c.SetEntry(name, e)
		return []string{name}
	}
	var changed []string
	for _, n := range c.ProfilesAtServer(e.URL) {
		p := c.Profiles[n]
		if p.CA == trust.CA && p.CAFingerprint == trust.Fingerprint && !p.CAFromEnvironment {
			continue
		}
		p.CA, p.CAFingerprint, p.CAFromEnvironment = trust.CA, trust.Fingerprint, false
		c.Profiles[n] = p
		changed = append(changed, n)
	}
	return changed
}

// TrustChangedNotice is the notice a login gives when the CA it saved for
// a server is now the CA of the other profiles at that server, others.
func TrustChangedNotice(others []string) string {
	quoted := make([]string, len(others))
	for i, n := range others {
		quoted[i] = clierr.ShellQuote(n)
	}
	return "the CA this login saved is now the CA of the other profiles at the same server: " + strings.Join(quoted, ", ")
}

// ProfilesAtServer is the names of the profiles whose URL addresses the same
// server as url, sorted.
func (c *Config) ProfilesAtServer(url string) []string {
	var names []string
	for n, p := range c.Profiles {
		if SameServerURL(p.URL, url) {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}

// ServerTrustAt is the trust of the profiles at url's server and the name of
// the first of them, sorted: the CA a login of a new profile there, or a run
// that reaches that server by its URL alone, connects with. ok is false when
// no profile is at that server. When the profiles there hold different CAs,
// err is CheckServerCA's refusal: which CA the server uses is not known.
func (c *Config) ServerTrustAt(url string) (trust ServerTrust, name string, ok bool, err error) {
	names := c.ProfilesAtServer(url)
	if len(names) == 0 {
		return ServerTrust{}, "", false, nil
	}
	if err := c.CheckServerCA(names[0]); err != nil {
		return ServerTrust{}, "", false, err
	}
	p := c.Profiles[names[0]]
	return ServerTrust{CA: p.CA, Fingerprint: p.CAFingerprint}, names[0], true, nil
}

// CheckServerCA is the refusal of the profile name when the profiles at its
// server do not all hold the same CA: every profile at one server uses one
// CA, and only a hand edit of config.yaml breaks that. It names the profiles
// and the command that sets one CA for all of them. The file still loads,
// and the profiles at other servers are not refused. It is nil for a name
// that is not a profile.
func (c *Config) CheckServerCA(name string) error {
	p, ok := c.Profiles[name]
	if !ok {
		return nil
	}
	names := c.ProfilesAtServer(p.URL)
	cas := map[string]bool{}
	for _, n := range names {
		cas[c.Profiles[n].CA] = true
	}
	if len(cas) < 2 {
		return nil
	}
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = clierr.ShellQuote(n)
	}
	set := clierr.NewCommand(SetServerCAWords).Arg(name).FlagText(CAFileFlag)
	return clierr.New(clierr.CodeValidation, clierr.Text(
		"the profiles at "+DisplayServerURL(p.URL)+" ("+strings.Join(quoted, ", ")+") have different CAs in config.yaml, "+
			"and every profile at one server uses one CA; set one CA for all of them",
		clierr.Lead(" with: "), set, "; "+CAFileMeaning))
}
