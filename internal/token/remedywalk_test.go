package token

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/client/tlstrust"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/remedytest"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/ui"
)

// execPluginRemedyTexts is the text of every remedy the exec plugin can
// print, built by the code that prints it: its own errors and notices, and
// the shared ones it relays, including those that reach it through a
// builder whose output also fills other commands' result data.
func execPluginRemedyTexts(t *testing.T) map[string]string {
	t.Helper()
	cfg := &config.Config{
		DefaultProfile: "prod",
		Profiles: map[string]config.Server{
			"prod":    {URL: "https://r.example.com"},
			"staging": {URL: "https://r.example.com"},
		},
		PluginLogins: map[string]config.Server{
			"exec-login-r.ex":  {URL: "https://r.example.com", Provenance: clierr.ProvenanceExecLogin},
			"exec-login-r.ex2": {URL: "https://r.example.com", Provenance: clierr.ProvenanceExecLogin},
		},
	}
	texts := map[string]string{}
	add := func(name string, err error) {
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, name)
		if strings.Contains(ce.Message, "rancher") {
			texts[name+" message"] = clierr.FlattenBreak(ce.Message)
		}
		if ce.Hint != "" {
			texts[name+" hint"] = ce.Hint
		}
	}
	pluginNames := []string{"exec-login-r.ex", "exec-login-r.ex2"}
	owner := userCheck{userID: "u-abc12", clusterID: "c-1", serverID: "https://r.example.com", caSource: "/etc/rancher/ca.pem"}
	add("several plugin login entries", pluginEntriesError("https://r.example.com", pluginNames, cfg, "", userCheck{}))
	add("several plugin login entries of one user", pluginEntriesError("https://r.example.com", pluginNames, cfg, "prod", owner))
	add("several plugin login entries of one user, no entry named", pluginEntriesError("https://r.example.com", pluginNames, cfg, "", owner))
	elsewhere := func(current string, here bool, extra map[string]config.Server) *config.Config {
		c := &config.Config{DefaultProfile: current, Profiles: map[string]config.Server{"prod": {URL: "https://other.example.com"}}}
		if here {
			setEntry(c, "staging", config.Server{URL: "https://r.example.com"})
		}
		withEntries(c, extra)
		return c
	}
	add("an entry at another URL", entryOnOtherServerError(elsewhere("prod", false, nil), "prod", "https://r.example.com", "c-1"))
	add("an entry at another URL with one here", entryOnOtherServerError(elsewhere("staging", true, nil), "prod", "https://r.example.com", "c-1"))
	plugin := map[string]config.Server{"exec-login-o": {URL: "https://other.example.com", CA: "/etc/rancher/other-ca.pem", Provenance: clierr.ProvenanceExecLogin}}
	add("a plugin login entry at another URL", entryOnOtherServerError(elsewhere("prod", false, plugin), "exec-login-o", "https://r.example.com", "c-1"))
	add("a plugin login entry at another URL with one here", entryOnOtherServerError(elsewhere("staging", true, plugin), "exec-login-o", "https://r.example.com", "c-1"))
	misread := map[string]config.Server{
		"prod":         {URL: "https://admin:1234/pwzq7@x"},
		"exec-login-o": {URL: "https://admin:1234/pwzq7@x", Provenance: clierr.ProvenanceExecLogin},
		"exec-login-b": {URL: "https://hostzq7:abc", Provenance: clierr.ProvenanceExecLogin},
	}
	add("an entry with an at sign after the host", entryOnOtherServerError(elsewhere("prod", false, misread), "prod", "https://r.example.com", "c-1"))
	add("an entry with an at sign after the host, one here", entryOnOtherServerError(elsewhere("staging", true, misread), "prod", "https://r.example.com", "c-1"))
	add("a plugin login entry with an at sign after the host", entryOnOtherServerError(elsewhere("prod", false, misread), "exec-login-o", "https://r.example.com", "c-1"))
	add("a plugin login entry with an at sign after the host, one here", entryOnOtherServerError(elsewhere("staging", true, misread), "exec-login-o", "https://r.example.com", "c-1"))
	add("a plugin login entry with a bad port, one here", entryOnOtherServerError(elsewhere("staging", true, misread), "exec-login-b", "https://r.example.com", "c-1"))
	add("not logged in, blank", config.ErrNotLoggedInFor(nil, nil, nil))
	add("not logged in, one entry", config.ErrNotLoggedInFor(map[string]string{"prod": "https://r.example.com"}, nil, nil))
	add("not logged in, several entries", config.ErrNotLoggedInFor(map[string]string{"prod": "a", "staging": "b"}, nil, nil))
	add("not logged in, the one entry a plugin login entry", config.ErrNotLoggedInFor(nil, map[string]string{"exec-login-r.ex": "https://[2001:db8::1]:8443"}, nil))

	dir := t.TempDir()
	nt := tokenCmd{dir: dir}
	add("no terminal", nt.withNoTerminalRemedies(interactiveLoginRequired("local", false),
		noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: "https://r.example.com"}))
	add("no terminal, no --name", nt.withNoTerminalRemedies(interactiveLoginRequired("local", false),
		noTerminalCall{clusterID: "c-1", serverURL: "https://r.example.com"}))
	choice := clierr.New(clierr.CodeAmbiguousSelection, "x").WithCause(&providerChoiceNeedsTerminal{
		configs: []string{"local", "okta"}, browserSignIn: []clierr.Candidate{{ID: "okta", Name: "okta"}}})
	add("no terminal, a provider choice", nt.withNoTerminalRemedies(choice,
		noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: "https://r.example.com", keepsLogin: true}))
	none := clierr.New(clierr.CodeAmbiguousSelection, "x").WithCause(&providerChoiceNeedsTerminal{
		configs: []string{"local", "openldap"}})
	add("no terminal, a provider choice no provider can answer", nt.withNoTerminalRemedies(none,
		noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: "https://r.example.com", keepsLogin: true}))

	unsupported := clierr.New(clierr.CodeCapabilityUnsupported, "x").WithCause(&unsupportedConfigRefused{config: unsupportedAuthConfig{ID: "corp-gh", Type: "githubProvider"}})
	add("an auth config this CLI cannot sign in with", nt.withNoTerminalRemedies(unsupported,
		noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: "https://r.example.com"}))
	add("an auth config this CLI cannot sign in with, no --name", nt.withNoTerminalRemedies(unsupported,
		noTerminalCall{clusterID: "c-1", serverURL: "https://r.example.com", caCert: "/etc/rancher/ca.pem"}))

	for name, record := range map[string]string{
		"no terminal, a store change unfinished":        "version: 2\nid: 0123456789abcdef0123456789abcdef\nsteps:\n- kind: pin\n  target: file\n",
		"no terminal, a store change record unreadable": "not: [yaml",
	} {
		changed := filepath.Join(t.TempDir(), "rancher")
		require.NoError(t, os.MkdirAll(changed, 0o700))
		require.NoError(t, os.WriteFile(config.TransitionPath(changed), []byte(record), 0o600))
		c := &config.Config{CredentialStore: "file", CredentialTransitionID: "0123456789abcdef0123456789abcdef"}
		c.SetPath(config.FilePath(changed))
		require.NoError(t, c.Write())
		add(name, tokenCmd{dir: changed}.withNoTerminalRemedies(interactiveLoginRequired("local", false),
			noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: "https://r.example.com"}))
	}

	// A directory whose current server holds the user's login at the
	// call's server: create kubeconfig is offered.
	logged := t.TempDir()
	lc := &config.Config{DefaultProfile: "prod", Profiles: map[string]config.Server{"prod": {URL: "https://r.example.com", User: config.UserByID("u-abc12")}}}
	lc.SetPath(config.FilePath(logged))
	require.NoError(t, lc.Write())
	require.NoError(t, config.NewFileStore(logged).SetToken(config.ServerRef{Name: "prod", URL: "https://r.example.com"}, "id:secret"))
	add("no terminal, the current server's login serves the call", tokenCmd{dir: logged, store: config.NewFileStore(logged)}.withNoTerminalRemedies(
		interactiveLoginRequired("local", false), noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: "https://r.example.com", userID: "u-abc12"}))
	add("no terminal, a --name of a plugin login entry", tokenCmd{dir: logged, store: config.NewFileStore(logged)}.withNoTerminalRemedies(
		interactiveLoginRequired("local", false), noTerminalCall{name: "exec-login-r.ex-c-1", clusterID: "c-1", serverURL: "https://r.example.com", caCert: "/etc/rancher/ca.pem"}))
	add("no terminal, --user-id without --name", nt.withNoTerminalRemedies(interactiveLoginRequired("local", false),
		noTerminalCall{clusterID: "c-1", serverURL: "https://r.example.com", userID: "u-abc12", caCert: "/etc/rancher/ca.pem", keepsLogin: true}))
	add("no terminal, --user-id without --name, token reuse off", nt.withNoTerminalRemedies(interactiveLoginRequired("local", false),
		noTerminalCall{clusterID: "c-1", serverURL: "https://r.example.com", userID: "u-abc12"}))
	add("no terminal, --user-id without --cluster", nt.withNoTerminalRemedies(interactiveLoginRequired("local", false),
		noTerminalCall{serverURL: "https://r.example.com", userID: "u-abc12", keepsLogin: true}))
	add("no terminal, --user-id without --cluster, token reuse off", tokenCmd{dir: logged, store: config.NewFileStore(logged)}.withNoTerminalRemedies(
		interactiveLoginRequired("local", false), noTerminalCall{serverURL: "https://r.example.com", userID: "u-abc12"}))

	// Two profiles at the call's server: the kubeconfig remedy keeps the
	// placeholder <name> and a line says which profiles it stands for.
	several := t.TempDir()
	sc := &config.Config{DefaultProfile: "prod", Profiles: map[string]config.Server{
		"prod":    {URL: "https://r.example.com", User: config.UserByID("u-abc12")},
		"staging": {URL: "https://r.example.com", User: config.UserByID("u-abc12")},
	}}
	sc.SetPath(config.FilePath(several))
	require.NoError(t, sc.Write())
	add("no terminal, several profiles at the server", tokenCmd{dir: several}.withNoTerminalRemedies(
		interactiveLoginRequired("local", false), noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: "https://r.example.com", userID: "u-abc12"}))
	add("no terminal, a provider choice, --user-id without --name", nt.withNoTerminalRemedies(choice,
		noTerminalCall{clusterID: "c-1", serverURL: "https://r.example.com", userID: "u-abc12", keepsLogin: true}))
	add("no terminal, with --user-id", nt.withNoTerminalRemedies(interactiveLoginRequired("local", false),
		noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: "https://r.example.com", userID: "u-abc12"}))
	add("no terminal, with --user-id and an auth config", nt.withNoTerminalRemedies(interactiveLoginRequired("local", false),
		noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: "https://r.example.com", userID: "u-abc12", authConfig: "corp-ldap"}))
	add("no terminal, --user-id and an auth config without --name", nt.withNoTerminalRemedies(interactiveLoginRequired("local", false),
		noTerminalCall{clusterID: "c-1", serverURL: "https://r.example.com", userID: "u-abc12", authConfig: "corp-ldap", caCert: "/etc/rancher/ca.pem", keepsLogin: true}))
	add("no terminal, the current server's login serves the call through the auth config", tokenCmd{dir: logged, store: config.NewFileStore(logged)}.withNoTerminalRemedies(
		interactiveLoginRequired("local", false), noTerminalCall{name: "prod-c-1", clusterID: "c-1", serverURL: "https://r.example.com", userID: "u-abc12", authConfig: "corp-ldap"}))
	add("a plugin login entry name too long", userCheck{userID: "u-abc12", clusterID: "c-1", serverID: "https://r.example.com", caSource: "/etc/rancher/ca.pem"}.entryNameTooLong(cfg, config.MaxEntryNameLength+1))
	add("a plugin login entry name too long, with an auth config", userCheck{userID: "u-abc12", authConfig: "corp-ldap", clusterID: "c-1", serverID: "https://r.example.com", caSource: "/etc/rancher/ca.pem"}.entryNameTooLong(cfg, config.MaxEntryNameLength+1))
	add("a plugin login entry named from a server URL host with an invisible character", userCheck{userID: "u-abc12", clusterID: "c-1", serverID: "https://r.example.com", caSource: "/etc/rancher/ca.pem"}.entryNameCharacters(cfg, config.NameProblem{Rune: rune(0x200b)}))
	add("a plugin login entry named from a server URL host with an invisible character, with an auth config", userCheck{userID: "u-abc12", authConfig: "corp-ldap", clusterID: "c-1", serverID: "https://r.example.com", caSource: "/etc/rancher/ca.pem"}.entryNameCharacters(cfg, config.NameProblem{Rune: rune(0x200b)}))
	inlineCA := "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----\n"
	add("a plugin login entry named from a server URL host with an invisible character, an inline CA of the exec entry", userCheck{userID: "u-abc12", clusterID: "c-1", serverID: "https://r.example.com", caSource: inlineCA}.entryNameCharacters(cfg, config.NameProblem{Rune: rune(0x200b)}))
	add("a plugin login entry named from a server URL host with an invisible character, an inline CA of a server entry", userCheck{userID: "u-abc12", clusterID: "c-1", serverID: "https://r.example.com", caSource: inlineCA, caFrom: config.CASource{Kind: config.CASourceEntry, Entry: "prod"}}.entryNameCharacters(cfg, config.NameProblem{Rune: rune(0x200b)}))
	add("several plugin login entries of one user and an auth config", pluginEntriesError("https://r.example.com", pluginNames, cfg, "prod", userCheck{userID: "u-abc12", authConfig: "corp-ldap", clusterID: "c-1", serverID: "https://r.example.com"}))
	add("several plugin login entries of one user and an auth config, no entry named", pluginEntriesError("https://r.example.com", pluginNames, cfg, "", userCheck{userID: "u-abc12", authConfig: "corp-ldap", clusterID: "c-1", serverID: "https://r.example.com"}))
	for name, ca := range map[string]string{"": "", ", a CA path": "/etc/rancher/ca.pem", ", an inline CA": "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----\n"} {
		u := userCheck{userID: "u-abc12", clusterID: "c-1", serverID: "https://r.example.com", caSource: ca}
		add("another owner's login in a user entry"+name, u.entryOwnerRefused(cfg, "prod", "u-other", false, true))
		add("another owner's plugin login entry"+name, u.entryOwnerRefused(cfg, "exec-login-r.ex", "u-other", true, true))
		add("another owner recorded by a plugin login entry"+name, u.entryOwnerRefused(cfg, "exec-login-r.ex", "u-other", true, false))
		created := CreateResult{Outcome: CreateKnown, Kind: TokenKindExt, Ref: &TokenRef{Kind: TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}, UserID: "u-other"}
		gone := &freshToken{create: created, cleanup: func(context.Context) RevokeOutcome { return RevokeOutcome{Result: ResultFailed, Error: "500"} }}
		add("a created token of another owner"+name, u.checkCreatedOwner(t.Context(), cfg, created, gone,
			storedCredential{name: "prod", entry: cfg.Entry("prod")}))
		add("a created token of another owner, from a plugin login entry"+name, u.checkCreatedOwner(t.Context(), cfg, created, gone,
			storedCredential{name: "exec-login-r.ex", entry: cfg.Entry("exec-login-r.ex")}))
		through := userCheck{userID: "u-abc12", authConfig: "corp-ldap", clusterID: "c-1", serverID: "https://r.example.com", caSource: ca}
		add("another owner's login in a user entry, through an auth config"+name, through.entryOwnerRefused(cfg, "prod", "u-other", false, true))
		add("another owner's plugin login entry, through an auth config"+name, through.entryOwnerRefused(cfg, "exec-login-r.ex", "u-other", true, true))
		add("another auth config's login in a user entry"+name, through.entryAuthConfigRefused(cfg, "prod", "openldap", false, true))
		add("another auth config's plugin login entry"+name, through.entryAuthConfigRefused(cfg, "exec-login-r.ex", "openldap", true, true))
		add("another auth config recorded by a plugin login entry"+name, through.entryAuthConfigRefused(cfg, "exec-login-r.ex", "openldap", true, false))
		other := CreateResult{Outcome: CreateKnown, Kind: TokenKindExt, Ref: &TokenRef{Kind: TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}, UserID: "u-abc12", AuthConfig: "openldap"}
		otherGone := &freshToken{create: other, cleanup: func(context.Context) RevokeOutcome { return RevokeOutcome{Result: ResultFailed, Error: "500"} }}
		add("a created token of another auth config"+name, through.refuseOtherAuthConfig(t.Context(), cfg, other, otherGone, storedCredential{name: "prod", entry: cfg.Entry("prod")}))
		add("a created token of another auth config, from a plugin login entry"+name, through.refuseOtherAuthConfig(t.Context(), cfg, other, otherGone,
			storedCredential{name: "exec-login-r.ex", entry: cfg.Entry("exec-login-r.ex")}))
		add("a created token that names no auth config"+name, through.refuseNoAuthConfig(t.Context(), other, otherGone, storedCredential{name: "prod", entry: cfg.Entry("prod")}))
		unscoped := userCheck{userID: "u-abc12", serverID: "https://r.example.com", caSource: ca}
		add("another owner's login in a user entry, no cluster"+name, unscoped.entryOwnerRefused(cfg, "prod", "u-other", false, true))
		add("another owner's plugin login entry, no cluster"+name, unscoped.entryOwnerRefused(cfg, "exec-login-r.ex", "u-other", true, true))
	}

	// These refusals carry a hint with no command; the rows take the message
	// alone, and each message names a command, the one that turns token reuse
	// off or the one that revokes a token the failed revoke left behind.
	addMessage := func(name string, err error) {
		ce, ok := errors.AsType[*clierr.Error](err)
		require.True(t, ok, name)
		require.Contains(t, ce.Message, "rancher", name)
		texts[name+" message"] = ce.Message
	}
	long := strings.Repeat("c", 300)
	addMessage("a kubectl login refused for a user id config.yaml cannot record", unrecordableLogin(config.RecordableServerTextError("user id", long)))
	addMessage("a kubectl login refused for a token name config.yaml cannot record", unrecordableLogin(config.RecordableServerTextError("token name", long)))
	addMessage("a kubectl login refused for a token expiry config.yaml cannot record", unrecordableLogin(config.RecordableServerTextError("token expiry", long)))
	unrecordable := CreateResult{Outcome: CreateKnown, Kind: TokenKindExt, Ref: &TokenRef{Kind: TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}, UserID: "u-abc12", AuthConfig: long}
	unrecordableGone := &freshToken{create: unrecordable, cleanup: func(context.Context) RevokeOutcome { return RevokeOutcome{Result: ResultFailed, Error: "500"} }}
	recorded := userCheck{userID: "u-abc12", authConfig: "corp-ldap", clusterID: "c-1", serverID: "https://r.example.com"}
	addMessage("a created token whose auth config config.yaml cannot record", recorded.refuseUnrecordableAuthConfig(t.Context(), unrecordable, unrecordableGone))
	addMessage("a created token made through an auth config config.yaml cannot record, an entry that records one",
		recorded.refuseOtherAuthConfig(t.Context(), cfg, unrecordable, unrecordableGone, storedCredential{name: "prod", entry: cfg.Entry("prod")}))

	addMessage("a kubectl login's removal after its stored login was refused",
		storedLoginRefusedError(Token{storedName: config.ExecLoginPrefix + "r.ex", storedEntry: config.Server{Provenance: clierr.ProvenanceLegacySession}}, config.AnswerUnauthorized))

	rec := config.SupersededToken{Ref: clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}}
	texts["a superseded token that was kept"] = keptWarning(rec, "https://r.example.com", "the server refused")
	text, hint := ResidualRecovery(clierr.TokenFate{Ref: &clierr.TokenRef{Kind: clierr.TokenKindV3, Name: "token-v3"}}, "prod", "m", true)
	require.Empty(t, hint, "the administrator's delete is not valid verbatim for every caller")
	texts["a v3 token left behind, stored"] = text
	text, hint = ResidualRecovery(clierr.TokenFate{Ref: &clierr.TokenRef{Kind: clierr.TokenKindV3, Name: "token-v3"}}, "prod", "m", false)
	require.Empty(t, hint)
	texts["a v3 token left behind, not stored"] = text
	text, hint = ResidualRecovery(clierr.TokenFate{Ref: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-ext", UID: "uid-token-ext"}}, "prod", "m", true)
	texts["a token left behind, stored"], texts["a token left behind, stored, hint"] = text, hint.String()
	text, _ = ResidualRecovery(clierr.TokenFate{Ref: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "t", UID: "uid-t"}}, "prod", "m", false)
	texts["a token left behind, not stored"] = text
	text, _ = ResidualRecovery(clierr.TokenFate{Marked: true}, "prod", "m", false)
	texts["a marked token of unknown kind"] = text
	text, _ = ResidualRecovery(clierr.TokenFate{Search: &clierr.UnmarkedTokenSearch{AuthProvider: "saml"}}, "prod", "m", true)
	texts["a SAML kubeconfig token the CLI cannot name"] = text
	for name, f := range signInLeftoverFates() {
		texts["a sign-in token left behind, "+name+", user known"] = signInLeftover(f, "u-abc12", "m")
		texts["a sign-in token left behind, "+name+", user unknown"] = signInLeftover(f, "", "m")
	}
	text, hint = reLogin("prod")
	texts["a sign-in again"], texts["a sign-in again, hint"] = text, hint.String()
	texts["the regenerate steps"] = RegenerateSteps(clierr.NewCommand, "prod", "c-1").String()
	texts["a login with no entry named"] = clierr.NewCommand(config.LoginWords).String()
	texts["a logout"] = config.LogoutHintFor("prod").String()
	texts["a profile's removal"] = clierr.NewCommand(config.DeleteProfileWords).Arg("prod").String()
	texts["a kubectl login's removal"] = config.PluginLoginRemoval(config.ExecLoginPrefix + "r.ex").String()
	texts["a save of the server's CA"] = clierr.NewCommand(config.SetServerCAWords).Arg("prod").FlagText(config.CAFileFlag).String()
	texts["token reuse off"] = clierr.NewCommand(config.TokenReuseOffWords).String()
	texts["the status report"] = clierr.NewCommand(config.StatusWords).String()
	texts["a timed-out read"] = clierr.NewCommand("inspect cluster").Arg("c-1").String()
	for name, entry := range map[string]config.Server{
		"a pasted token":                          {Provenance: clierr.ProvenanceUserSupplied},
		"a login through an auth config":          {Provenance: clierr.ProvenanceDerived, AuthConfig: "corp-ldap"},
		"a login with no auth config":             {Provenance: clierr.ProvenanceDerived},
		"an entry with no provenance":             {},
		"a legacy session through an auth config": {Provenance: clierr.ProvenanceLegacySession, AuthConfig: "corp-ldap"},
	} {
		login, ok := config.RefusedLoginHint("prod", entry)
		require.True(t, ok, name)
		texts["a refused request, "+name] = login.Field()
	}
	texts["a missing --cluster"] = engine.ClusterRequiredHint.String()
	for _, kind := range []string{"cluster", "pod"} {
		k, ok := kinds.Lookup(kind)
		require.True(t, ok)
		add("a "+kind+" not found", kinds.NotFoundCurated(k, "x", "c-1"))
	}
	var rejected bytes.Buffer
	_ = tokenCmd{}.classifyRejection(errCredentialUnauthorized, storedCredential{name: "prod", entry: cfg.Entry("prod")}, "", true,
		ui.New(&rejected, nil, true, false))
	texts["a stored login rejected"] = strings.TrimSuffix(rejected.String(), "\n")
	st := LoginStates{Commit: &config.CommitOutcome{Backend: clierr.BackendKeyring, State: config.CommitPossiblyCommitted}}
	texts["the local credential"] = credentialRecoveryFor(st, "prod").Command
	userCred := storedCredential{name: "prod", entry: cfg.Entry("prod")}
	pluginCred := storedCredential{name: "exec-login-r.ex", entry: cfg.Entry("exec-login-r.ex")}
	variable, flag := config.CASource{Kind: config.CASourceVariable}, config.CASource{Kind: config.CASourceFlag}
	for name, c := range map[string]struct {
		sc      storedCredential
		from    config.CASource
		caEntry string
	}{
		"a user entry for a server whose certificate does not verify":                                         {userCred, config.CASource{}, ""},
		"a user entry for a server whose certificate does not verify, the CA from RANCHER_CLI_CACERT":         {userCred, variable, ""},
		"a user entry for a server whose certificate does not verify, the CA from --cacerts":                  {userCred, flag, ""},
		"a user entry for a server whose certificate does not verify, the CA of another entry":                {userCred, config.CASource{Kind: config.CASourceEntry, Entry: "staging"}, ""},
		"a user entry for a server whose certificate does not verify, another entry read with no CA":          {userCred, config.CASource{}, "staging"},
		"a plugin login entry for a server whose certificate does not verify":                                 {pluginCred, config.CASource{}, ""},
		"a plugin login entry for a server whose certificate does not verify, the CA from RANCHER_CLI_CACERT": {pluginCred, variable, ""},
		"a plugin login entry for a server whose certificate does not verify, the CA from --cacerts":          {pluginCred, flag, ""},
	} {
		lead, r := (&callClients{caFrom: c.from, shim: true, skipVerify: true}).storedLoginRefusal(c.sc, c.caEntry)
		add(name, withLead(clierr.New(clierr.CodeTLSTrust, tlstrust.Message(tlstrust.Details{Kind: tlstrust.KindUnknownAuthority}, "r.example.com", r)), lead))
	}
	return texts
}

// TestEveryExecPluginRemedyIsWrittenForTheInvocation asserts every command
// in the exec plugin's remedies opens with the marker - none is left
// plain for the invocation to miss - and that each one names the
// directory once expanded, for the default directory and any other.
func TestEveryExecPluginRemedyIsWrittenForTheInvocation(t *testing.T) {
	t.Parallel()
	texts := execPluginRemedyTexts(t)
	words, err := remedytest.DirectoryCommandWords("../cli/testdata/schema.golden.json")
	require.NoError(t, err)
	plainCommandRE := regexp.MustCompile(`(?:^|[^A-Za-z0-9_-])rancher (?:` + words + `)(?:[^A-Za-z0-9_-]|$)`)
	for name, s := range texts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.True(t, clierr.HasRemedy(s), "%q names no command", s)
			left := strings.ReplaceAll(strings.ReplaceAll(s, clierr.Rancher, ""), clierr.RancherOwnProfile, "")
			assert.NotRegexp(t, plainCommandRE, left, "a command written without the marker")
			for _, dir := range []string{"/home/u/.config/rancher", "/tmp/acct dir", `C:\Users\u\AppData\Roaming\rancher`} {
				got := runtime.IO{RemedyDir: dir}.ExpandText(s)
				want := "rancher --config " + clierr.ShellQuote(dir) + " "
				assert.Equal(t, strings.Count(s, clierr.Rancher)+strings.Count(s, clierr.RancherOwnProfile), strings.Count(got, want), got)
				assert.NotContains(t, got, clierr.RemedyMarker)
			}
		})
	}
}

// AssertCommandsEndTheirSentenceForTest hands assertCommandsEndTheirSentence
// to the external test package, which gives it the text of a remedy as an
// invocation with a config directory prints it.
func AssertCommandsEndTheirSentenceForTest(t *testing.T, text string) {
	t.Helper()
	assertCommandsEndTheirSentence(t, text)
}

// DashedNameRemediesForTest is, for each text a builder writes about a name
// that starts with a dash, the command paths its commands must reach in order,
// for the external test package, which runs each command through the real
// command tree. Every text comes from the production builder that writes it.
func DashedNameRemediesForTest(t *testing.T) map[string][]string {
	t.Helper()
	const dashed, url = "-x", "https://r.example.com"
	ext := TokenRef{Kind: TokenKindExt, Name: dashed, UID: "uid-" + dashed}
	v3 := TokenRef{Kind: TokenKindV3, Name: dashed}
	deleteToken, deleteManagementToken := clierr.Revoke(ext).String(), clierr.Revoke(v3).String()

	owned := withEntries(&config.Config{}, map[string]config.Server{dashed: {URL: url, User: config.UserByID("u-abc12")}})
	item := &revocationItem{source: sourceCache, ref: &ext, server: config.CanonicalServerIdentity(url), owner: "u-abc12", entry: dashed, trust: dashed,
		reason: reasonFailed, tlsErr: clierr.New(clierr.CodeTLSTrust, "x"), cert: &tlstrust.Details{Kind: tlstrust.KindUnknownAuthority}}
	d := &Deletion{cfg: owned, view: owned, removed: map[string]bool{}, clients: map[string]revokeClient{dashed: {}}, items: []*revocationItem{item}}
	warnings := d.Warnings()
	require.Len(t, warnings, 1)

	u := userCheck{userID: "u-abc12", clusterID: "c-1", serverID: url}
	relogin, _ := u.relogin(owned, dashed, true)

	refusals := &callClients{shim: true, skipVerify: true}
	_, userRefusal := refusals.storedLoginRefusal(storedCredential{name: dashed, entry: config.Server{URL: url}}, "")
	_, pluginRefusal := refusals.storedLoginRefusal(storedCredential{name: dashed, entry: config.Server{URL: url, Provenance: clierr.ProvenanceExecLogin}}, "")
	_, variableRefusal := (&callClients{caFrom: config.CASource{Kind: config.CASourceVariable}, shim: true, skipVerify: true}).storedLoginRefusal(storedCredential{name: dashed, entry: config.Server{URL: url}}, "")
	_, flagRefusal := (&callClients{caFrom: config.CASource{Kind: config.CASourceFlag}, shim: true, skipVerify: true}).storedLoginRefusal(storedCredential{name: dashed, entry: config.Server{URL: url}}, dashed)

	dashedLogin, _ := config.LoginHintFor(dashed)
	return map[string][]string{
		dashedLogin.String():                  {"auth login"},
		config.LogoutHintFor(dashed).String(): {"auth logout"},
		d.revokeTLSRemedy(item).CA:            {string(config.SetServerCAWords)},
		warnings[0]:                           {"auth login", string(config.SetServerCAWords)},
		relogin:                               {"auth delete-profile", "auth login"},
		signInLeftover(clierr.TokenFate{Ref: &ext}, "u-abc12", "m"): {"get token", "delete token"},
		clierr.CheckToken(ext).String():                             {"get token"},
		clierr.PreviewRevoke(ext).String():                          {"delete token"},
		deleteToken:                                                 {"delete token"},
		deleteManagementToken:                                       {"delete management-token"},
		v3AdminRemedy(v3, ""):                                       {"delete management-token"},
		userRefusal.CA:                                              {string(config.SetServerCAWords)},
		pluginRefusal.CA:                                            {string(config.SetServerCAWords), "auth delete-profile"},
		variableRefusal.CA:                                          {string(config.SetServerCAWords)},
		flagRefusal.CA:                                              {string(config.SetServerCAWords)},
	}
}

// ExecPluginRemedyTextsForTest hands execPluginRemedyTexts to the external
// test package, which runs each command through the real command tree.
func ExecPluginRemedyTextsForTest(t *testing.T) map[string]string {
	t.Helper()
	return execPluginRemedyTexts(t)
}

// TestPluginLoginEntryRemediesNeverLogInAndRemoveOnlyALoginThatCannotAnswer
// asserts no remedy names auth login on a plugin login entry, whose name
// auth login refuses, and none names auth logout or auth delete-profile
// on one unless it is the refusal of a call whose --name identifies that
// entry (or that chose it by its recorded owner) when the entry holds
// another user's login, or one made through another auth config than the
// call's: the entry cannot answer the call, and removing it is the way to
// the call's own. A plugin login entry whose login cannot be sent over a
// connection that verifies the server, and whose login did not come from a
// sign-in that skipped verification, cannot answer a call with --skip-verify
// either; removing it is the way to a new sign-in. The removal of a kubectl
// login is the text that names its logout. Every other remedy leaves a plugin
// login entry alone, since it may be another user's login that their
// kubeconfigs use.
func TestPluginLoginEntryRemediesNeverLogInAndRemoveOnlyALoginThatCannotAnswer(t *testing.T) {
	t.Parallel()
	loginRE := regexp.MustCompile(`rancher auth login '?` + regexp.QuoteMeta(config.ExecLoginPrefix))
	removeRE := regexp.MustCompile(`rancher (?:auth logout|auth delete-profile) '?` + regexp.QuoteMeta(config.ExecLoginPrefix))
	removes := func(name string) bool {
		return strings.HasPrefix(name, "another owner") || strings.HasPrefix(name, "another auth config") ||
			strings.HasPrefix(name, "a created token of another owner, from a plugin login entry") ||
			strings.HasPrefix(name, "a created token of another auth config, from a plugin login entry") ||
			strings.HasPrefix(name, "a plugin login entry for a server whose certificate does not verify") ||
			strings.HasPrefix(name, "a kubectl login's removal")
	}
	for name, s := range execPluginRemedyTexts(t) {
		expanded := clierr.ExpandRemedies(s, "")
		assert.NotRegexp(t, loginRE, expanded, name)
		if !removes(name) {
			assert.NotRegexp(t, removeRE, expanded, name)
		}
	}
}

// signInLeftoverFates is one token fate for each way the exec plugin's
// sign-in can leave a token behind: an ext token and a v3 token with a
// name, a marked token of ext, v3 and unknown kind with none, and an
// unmarked token found only through the SAML handoff.
func signInLeftoverFates() map[string]clierr.TokenFate {
	return map[string]clierr.TokenFate{
		"ext with a name":      {Ref: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}, ExpiresAt: "2026-10-12T12:00:00Z"},
		"ext, no expiry":       {Ref: &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}},
		"v3 with a name":       {Ref: &clierr.TokenRef{Kind: clierr.TokenKindV3, Name: "token-v3"}, ExpiresAt: "2026-10-12T12:00:00Z"},
		"marked ext":           {Marked: true, Kind: clierr.TokenKindExt},
		"marked v3":            {Marked: true, Kind: clierr.TokenKindV3},
		"marked, unknown":      {Marked: true},
		"the SAML handoff":     {Search: &clierr.UnmarkedTokenSearch{AuthProvider: "keycloakSAML", HandoffAt: "2026-10-12T10:00:00Z", PollEndedAt: "2026-10-12T10:15:00Z"}},
		"the SAML with an end": {Search: &clierr.UnmarkedTokenSearch{AuthProvider: "keycloakSAML", HandoffAt: "2026-10-12T10:00:00Z", PollEndedAt: "2026-10-12T10:15:00Z", RequestExpiresAt: "2026-10-12T10:30:00Z"}},
	}
}
