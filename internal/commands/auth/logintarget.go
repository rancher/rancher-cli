package auth

import (
	"fmt"
	neturl "net/url"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/register"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	tokencomplete "github.com/rancher/rancher-cli/internal/token/complete"
)

// loginTarget is the profile and the connection an auth login means: the
// profile's name, the server to connect to, and the CA to trust.
type loginTarget struct {
	// name is the profile: the one named, the one derived from --url's
	// host, or the default one.
	name string
	// server is the canonical --url, or the entry's URL.
	server string
	// caSelector is --cacert, or the CA the entry saves: a path or an inline
	// PEM.
	caSelector string
	// caFrom is where caSelector came from: --cacert, or the profile whose
	// saved CA it is.
	caFrom        config.CASource
	caFingerprint string
	// variable is RANCHER_CLI_CACERT where it applies to the server, "" for
	// none. The login connects with it before caSelector, and never saves it.
	variable string
	// known reports that a profile of that name exists; existing is it.
	known    bool
	existing config.Server
	// serverProfile is a profile at the server whose CA the login connects
	// with when it was given no --cacert: the profile itself when it exists,
	// else the first profile at that server; "" when no profile is there.
	serverProfile string
}

// resolveLoginTarget decides which profile and connection an auth
// login with this name, --url and --cacert means, over cfg and the
// environment, and refuses the inputs that mean none. The login and the
// completion of --auth-provider both call it.
func resolveLoginTarget(cfg *config.Config, name, url, cacert string) (loginTarget, error) {
	if url != "" {
		return urlLoginTarget(cfg, name, url, cacert)
	}

	if name != "" {
		if cacert != "" {
			// Trust changes belong to auth set-server-ca, not to a login. A
			// suggested command must be valid verbatim: only a KNOWN name
			// can receive a fully interpolated set-server-ca hint; an
			// absent/unknown name falls through to VALIDATION/NOT_FOUND
			// below with no hint at all.
			if _, ok := cfg.LookupEntry(name); ok {
				return loginTarget{}, clierr.New(clierr.CodeValidation,
					fmt.Sprintf("--cacert without --url would change the CA of the server of profile %q, which auth set-server-ca does, for every profile at that server", name)).
					WithHintCommand(clierr.NewCommand(config.SetServerCAWords).Arg(name).FlagValue("--cacert", cacert))
			}
			return loginTarget{}, loginUnknownNameError(cfg, name)
		}
		existing, ok := cfg.LookupEntry(name)
		if !ok {
			return loginTarget{}, loginUnknownNameError(cfg, name)
		}
		return entryLoginTarget(name, existing)
	}

	if cacert != "" {
		// Matches the --cacert-without-url matrix's absent-name row: body
		// guidance only, no machine hint (neither value is known here).
		return loginTarget{}, clierr.New(clierr.CodeValidation,
			clierr.Text("--cacert without --url and without a name names no profile whose server's CA it could change; "+config.CAFileMeaning+"; pass a profile name to change the CA of its server",
				clierr.Lead(" with: "), clierr.NewCommand(config.SetServerCAWords).Placeholder("<name>").FlagText(config.CAFileFlag)))
	}

	cur, srv, cerr := cfg.DefaultProfileEntry()
	if cerr == nil {
		return entryLoginTarget(cur, srv)
	}

	if cfg.EntryCount() == 0 {
		return loginTarget{}, clierr.New(clierr.CodeNotLoggedIn,
			"no profile or kubectl login is stored; create a profile with: "+clierr.Rancher+" auth login --url <url>")
	}
	// Login never selects implicitly: with entries and no default it is the
	// error every command that acts with a profile gives, and the CLI never
	// picks the one entry left.
	return loginTarget{}, cerr
}

// entryLoginTarget is the target of a login to a profile already saved:
// its URL and saved CA, and RANCHER_CLI_CACERT where it applies to that URL.
// An entry whose stored URL is unusable (it holds userinfo or an @ after the
// host, or does not parse; only a hand-edited config.yaml can make one) is
// refused, naming the entry and never the URL.
func entryLoginTarget(name string, entry config.Server) (loginTarget, error) {
	if err := config.CheckServerURL(entry.URL); err != nil {
		return loginTarget{}, config.EntryOrigin(name).Refusal(err)
	}
	return loginTarget{name: name, server: entry.URL, caSelector: entry.CA, caFrom: config.CASource{Kind: config.CASourceEntry, Entry: name},
		caFingerprint: entry.CAFingerprint, variable: config.EnvCACertFor(entry.URL), known: true, existing: entry, serverProfile: name}, nil
}

// urlLoginTarget is the target of a login given --url: a profile it
// renews, or one it creates after its sign-in.
func urlLoginTarget(cfg *config.Config, name, url, cacert string) (loginTarget, error) {
	// canonical is resolved once and reused to derive an absent name from
	// the URL's host, to detect a collision with an existing entry under
	// that name below, and as register.Prepare's input - so a --url
	// login parses the URL exactly once, and an invalid or
	// unsupported-scheme URL is refused before any other work.
	canonical, canonErr := register.CanonicalizeServerURL(url, "")
	if canonErr != nil {
		return loginTarget{}, canonErr
	}

	derived := false
	if name == "" {
		// canonical already round-tripped through url.Parse inside
		// CanonicalServerURL, so this reparse cannot fail.
		u, _ := neturl.Parse(canonical)
		name = u.Hostname()
		derived = true
		// An IPv6 literal survives Hostname() with its colons - only the
		// brackets are stripped - and a colon-bearing entry name reads as
		// a URL fragment everywhere a name is printed or quoted, so
		// derivation refuses it instead of coining one.
		if strings.Contains(name, ":") {
			return loginTarget{}, clierr.New(clierr.CodeValidation,
				clierr.Text("a profile name cannot be derived from an IPv6 address; pass an explicit name",
					clierr.Lead(": "), clierr.NewCommand("auth login").Placeholder("<new-name>").FlagText(" --url <url>")))
		}
		// With colons refused above, a derived name cannot land in the
		// legacy: or user-id: namespace, but a host can begin with
		// exec-login-; the check refuses that, and keeps a future
		// derivation change from producing reserved names unchecked.
		if ce := config.ValidateEntryName(name); ce != nil {
			return loginTarget{}, ce
		}
	}

	existing, known := cfg.LookupEntry(name)
	// An entry already stored under a name that prints as another name keeps
	// working; a name that is not an entry yet is refused, before any request.
	if !known {
		if ce := config.CheckNewEntryName(name); ce != nil {
			return loginTarget{}, ce
		}
	}
	// A known name whose canonicalized URL disagrees is a different server
	// hiding behind a trusted name - refuse before any network call, rather
	// than let a hijacking or a typo silently re-point the entry (or dial
	// the wrong host first and only then fail deep inside the login).
	// existing.URL is compared as stored: a login only ever stores it
	// canonical.
	if known && canonical != existing.URL {
		return loginTarget{}, nameCollisionError(name, existing.URL, canonical, derived)
	}

	// Known name, --cacert absent: prepare with the EXISTING entry's
	// effective selector - the flag's absence is never treated as a switch
	// to system roots (that would silently strip a private CA on a plain
	// re-login-with-add spelling).
	//
	// A new name with --cacert absent: the profiles at that server share one
	// CA, and the login connects with it and saves it, with its fingerprint,
	// so no profile at one server holds a second CA.
	caSelector, caFingerprint, serverProfile := cacert, "", ""
	caFrom := config.CASource{Kind: config.CASourceLoginFlag}
	switch {
	case known:
		serverProfile = name
		if cacert == "" {
			caSelector, caFrom = existing.CA, config.CASource{Kind: config.CASourceEntry, Entry: name}
		}
	case cacert != "":
	default:
		trust, first, ok, err := cfg.ServerTrustAt(canonical)
		if err != nil {
			return loginTarget{}, err
		}
		if ok {
			caSelector, caFingerprint, serverProfile = trust.CA, trust.Fingerprint, first
			caFrom = config.CASource{Kind: config.CASourceEntry, Entry: first}
		}
	}
	// With no --cacert the login connects with RANCHER_CLI_CACERT where it
	// applies to this URL. The variable is never saved, so the profile keeps
	// caSelector, and a failure of that connection is the variable's, not
	// the profile's: no trust prompt, and no message that points to a plain
	// login of the saved profile.
	variable := ""
	if cacert == "" {
		variable = config.EnvCACertFor(canonical)
	}
	return loginTarget{name: name, server: canonical, caSelector: caSelector, caFrom: caFrom, caFingerprint: caFingerprint, variable: variable,
		known: known, existing: existing, serverProfile: serverProfile}, nil
}

// loginByProfile reports whether auth login takes its profile from the
// selection (--profile, else RANCHER_CLI_PROFILE) instead of from its name
// argument. It does when there is no name argument and there is a selection.
// It refuses the name the login would use (the name argument, else the
// selection's) when that name is in a reserved namespace and is the name
// argument or comes with --url, because none of those can be a profile. The
// reserved namespaces are the legacy token shim's cache slots (legacy:), the
// exec plugin's cache slots of calls with --user-id (user-id:) and its own
// login entries (exec-login-). It reads no config. The login and the
// completion of --auth-provider both call it.
func loginByProfile(arg string, sel config.Selection, url string) (byProfile bool, err error) {
	name := arg
	if name == "" && sel.Selected() {
		name, byProfile = sel.Name, true
	}
	if name != "" && (!byProfile || url != "") {
		if ce := config.ValidateEntryName(name); ce != nil {
			return false, ce
		}
	}
	return byProfile, nil
}

// checkSelectedProfile refuses a name that came from the selection when
// --url is absent and no profile has that name. A kubectl login is not a
// profile, and with --url the login creates the profile. The login and the
// completion of --auth-provider both call it, after loginByProfile.
func checkSelectedProfile(cfg *config.Config, name string, byProfile bool, url string, sel config.Selection) error {
	if byProfile && url == "" && !cfg.HasProfile(name) {
		return cfg.ErrUnknownProfile(sel)
	}
	return nil
}

// LiveSource implements completion.Completer: --auth-provider completes
// the names of the server's auth configs.
func (loginCmd) LiveSource() completion.Source { return tokencomplete.AuthConfigSource() }

// CompletionTarget is the server and CA auth login would connect with for
// the line being completed: the server at --url, else that of the profile the
// name argument, --profile or RANCHER_CLI_PROFILE (sel) selects, else the
// default profile's, with the CA that choice trusts (--cacert,
// RANCHER_CLI_CACERT where it applies, else the profile's saved CA). A line
// the command refuses gives none. The target decides the profile with the
// functions the command itself calls, and refuses a blank name argument and a
// typed --profile that differs from the name argument, as the command does
// before it runs.
func (loginCmd) CompletionTarget(cfg *config.Config, sel config.Selection, req completion.Request) (server, caPEM string, ok bool) {
	arg := ""
	if len(req.Positionals) > 0 {
		arg = req.Positionals[0]
		if strings.TrimSpace(arg) == "" || sel.Source == config.SelectedByFlag && sel.Name != arg {
			return "", "", false
		}
	}
	url := strings.TrimSpace(completion.TailFlag(req.Tail, "url"))
	byProfile, err := loginByProfile(arg, sel, url)
	name := arg
	if byProfile {
		name = sel.Name
	}
	if err != nil || checkSelectedProfile(cfg, name, byProfile, url, sel) != nil {
		return "", "", false
	}
	target, err := resolveLoginTarget(cfg, name, url, completion.TailFlag(req.Tail, "cacert"))
	if err != nil {
		return "", "", false
	}
	selector := target.caSelector
	if target.variable != "" {
		selector = target.variable
	}
	caPEM, err = register.ResolveCA(target.server, selector, config.CASource{})
	if err != nil {
		return "", "", false
	}
	return target.server, caPEM, true
}
