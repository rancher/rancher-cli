package token

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/client/kube"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// pluginLoginInput is what the plugin-created login needs from the
// invocation that missed its cache.
type pluginLoginInput struct {
	server, serverID, caPEM, clusterID string
	clients                            *callClients
	authProvider, authFlow             string
	exactAuthConfig                    bool
	newIdPClient                       func() *http.Client
	openPage                           func(pageURL string) error
	wantName                           string
	ignoreCurrentContext               bool
	// shim is set for the legacy token command, which takes --cacerts.
	shim bool
	// refreshEntry is the plugin entry a 401 named; "" on first use. The
	// re-login replaces that entry's credential as an update.
	refreshEntry string
	// rejectedOverVerified says the server rejected, over a client that
	// verified it, the stored login the call read before it took the plugin
	// login lock: the sign-in verifies the server too.
	rejectedOverVerified bool
}

func (t tokenCmd) pluginInput(server, serverID, caPEM, clusterID string, clients *callClients, params runParams) pluginLoginInput {
	return pluginLoginInput{server: server, serverID: serverID, caPEM: caPEM, clusterID: clusterID, clients: clients,
		authProvider: params.AuthProvider, authFlow: params.AuthFlow, exactAuthConfig: params.exactAuthConfig(),
		newIdPClient: func() *http.Client { return httpx.NewExternal(httpx.DefaultTimeout) },
		openPage:     t.openPage,
		wantName:     params.Name, ignoreCurrentContext: params.legacyShim, shim: params.legacyShim}
}

// storeOpener opens the store the way a reader of the directory does,
// from the config the caller loaded: it probes nothing and writes no pin.
func (t tokenCmd) storeOpener() func(cfg *config.Config, dir string) (config.CredStore, error) {
	if t.openStore != nil {
		return func(cfg *config.Config, dir string) (config.CredStore, error) {
			store, _, err := t.openStore(cfg.CredentialStore, dir)
			return store, err
		}
	}
	return config.OpenStoreFor
}

// loginStoreOpener is the opener the login primitive gets. It differs
// from the read path's in one way that matters: it is called with a
// backend already resolved under the lock, so it never re-applies the
// variable and never writes a pin. The pin a login ends with is written
// by the change's own last step, after the credential commits.
func (t tokenCmd) loginStoreOpener() func(backend, dir string) (config.CredStore, string, error) {
	if t.openStore != nil {
		return t.openStore
	}
	return config.OpenResolvedStore
}

// pluginLogin runs the plugin-created login under the per-server flock:
// re-probe (another process may have finished), the store decision,
// acquisition - which shows the plaintext disclosure, when the decision has
// one, right before the sign-in's first prompt - the cluster token that
// proves the new credential can create, then persistence through the
// shared primitive. Nothing durable exists until the credential commit
// succeeded; every failure after acquisition revokes the cluster token
// with the credential as bearer, then the credential itself. The flock is
// released before the retirement pass, which runs outside both locks.
func (t tokenCmd) pluginLogin(ctx context.Context, in pluginLoginInput, p runtime.Prompter) (Token, []string, error) {
	var (
		result   Token
		warnings []string
		entry    string
		cred     LoginCredential
		records  []config.SupersededToken
		acquired bool
		// verifiedRejection says the server rejected a stored login sent
		// over a verified connection, before the lock or by the read under
		// it: every sign-in that follows in the call verifies the server.
		verifiedRejection = in.rejectedOverVerified
	)
	ran := false
	err := config.WithPluginLoginLock(ctx, t.dir, in.serverID, func() error {
		ran = true
		cfg, err := config.LoadForPlugin(t.dir, t.anchorStamp())
		if err != nil {
			return fromBelow(err)
		}
		if !cfg.TokenReuse {
			// Turned off while this invocation waited: the caller's
			// scoped interactive login applies.
			return errNoStoredCredential
		}
		// A waiter re-reads through a freshly opened store: the exec
		// store's in-process cache would still hold a rejected value. On a
		// bare install it finds nothing, without a probe or a pin: where
		// the credential goes is this login's own decision below.
		fresh, err := t.storeOpener()(cfg, t.dir)
		if err != nil {
			return fromBelow(err)
		}
		// This load's binding is the one the login's record takes: it was
		// made before the reads below found no credential, so an entry that
		// gets a login after it has another id than the record carries.
		tok, _, lookup, perr := tokenCmd{dir: t.dir, store: fresh, anchor: t.anchor, user: t.user}.storedCredToken(ctx, in.clients, in.server, in.clusterID, in.wantName, in.ignoreCurrentContext, p)
		switch {
		case perr == nil:
			result = tok
			return nil
		case errors.Is(perr, errNoStoredCredential):
		default:
			if _, rejected := errors.AsType[*pluginCredentialRejected](perr); !rejected {
				return perr
			}
		}
		verifiedRejection = verifiedRejection || isRejectedOverVerified(perr)

		entry = in.refreshEntry
		if entry == "" {
			entry = config.ExecLoginEntryNameFor(in.serverID, t.user.userID, t.user.authConfig)
			// A call whose --name identifies a plugin login entry logs that
			// entry in, so the entry it reads next time holds the login;
			// the lookup's binding names the entry the --name identified.
			if identified := lookup.Entry(); cfg.Entry(identified).Provenance == clierr.ProvenanceExecLogin {
				entry = identified
			}
		}
		target := config.CollisionFreeName(cfg, entry, in.serverID)
		// A name the plugin would create comes from the server URL's host,
		// and a host can hold a character a terminal removes when it prints
		// a command. An entry already stored keeps refreshing its login.
		if _, exists := cfg.LookupEntry(target); !exists {
			if p, bad := config.EntryNameProblem(target); bad {
				return t.user.entryNameCharacters(cfg, p)
			}
		}
		// The credential store takes an entry name of a bounded length on
		// every operating system, and the name is known before anything is
		// signed in.
		if len(target) > config.MaxEntryNameLength {
			return t.user.entryNameTooLong(cfg, len(target))
		}
		// Checked on this load, before anything is disclosed or signed in:
		// an entry another call logged in for another user, or through
		// another auth config, while this one waited is never written over.
		// The caller signs in instead.
		if s, ok := cfg.LookupEntry(target); ok && (t.user.otherOwner(s.User.ID) || t.user.otherAuthConfig(s.AuthConfig)) {
			return errNoStoredCredential
		}
		// Decided for the entry the login will write, suffix included.
		decision, disclosure, derr := storeDecision(t.dir, cfg, target)
		if derr != nil {
			return fromBelow(derr)
		}
		// A sign-in after the server rejected a stored login sent over a
		// verified connection, by either read, verifies the server too. Any
		// other sign-in of a call that passes --skip-verify does not: the
		// entry records that and saves no CA, since the sign-in verified none.
		verifiedSignIn := verifiedRejection
		var client *http.Client
		if verifiedSignIn {
			client, err = in.clients.verified(in.clients.callRemedy())
		} else {
			client, err = in.clients.signInClient()
		}
		if err != nil {
			return err
		}
		skippedVerify := in.clients.skipVerify && !verifiedSignIn
		ca := in.caPEM
		if skippedVerify {
			ca = ""
		}
		req := LoginRequest{Server: in.server, AuthProvider: in.authProvider, ExactAuthConfig: in.exactAuthConfig,
			AuthFlow: in.authFlow, CAFlag: caFlagName(in.shim), IdPClient: in.newIdPClient(), OpenPage: in.openPage, ResponseType: "json"}
		if disclosure.text != "" {
			// Said when the sign-in is about to ask someone to act, never
			// for one refused before that. A sign-in that reaches the commit
			// without it leaves the decision undisclosed, and the commit
			// refuses a plaintext write.
			req.BeforeSignIn = func() {
				p.Notice(disclosure.text)
				decision.DisclosedPlaintextPath = disclosure.path
			}
		}
		cred, err = AcquireLoginCredential(ctx, client, req, 0, p)
		if err != nil {
			if ae, ok := errors.AsType[*AcquireError](err); ok {
				return FailAcquire(ae, entry)
			}
			return err
		}
		acquired = true
		base := kube.BaseURL(in.server)
		st := LoginStates{Config: clierr.ConfigNotWritten}
		if t.user.otherOwner(cred.UserID) {
			return FailLogin(t.user.pluginSignInRefused(cred.UserID), clierr.StageAuthentication, st, cred, entry)
		}
		if t.user.otherAuthConfig(cred.AuthConfig) {
			return FailLogin(t.user.pluginAuthConfigRefused(cred.AuthConfig), clierr.StageAuthentication, st, cred, entry)
		}
		resolved, warning, err := resolveClusterIDForCreate(ctx, client, base, cred.Token, in.clusterID)
		if err != nil {
			return FailLogin(freshCredentialError(err), clierr.StageClusterToken, st, cred, entry)
		}
		if warning != "" {
			p.Notice(warning)
		}
		ct, err := createClusterToken(ctx, client, base, cred.Token, resolved, TokenDescription(hostname(), cred.Marker))
		if err != nil {
			st.ClusterToken = clusterTokenFate(ctx, ct, cred)
			return FailLogin(freshCredentialError(missingClusterCreateError(err, resolved)), clierr.StageClusterToken, st, cred, entry)
		}
		owner := cred.UserID
		if want := t.user.want(); want != "" {
			// Both creates must name the call's user where they name an
			// owner, and one of them must: nothing is stored otherwise.
			switch {
			case t.user.otherOwner(ct.UserID):
				st.ClusterToken = clusterTokenFate(ctx, ct, cred)
				return FailLogin(t.user.pluginSignInRefused(ct.UserID), clierr.StageClusterToken, st, cred, entry)
			case ct.UserID == "" && cred.UserID == "":
				st.ClusterToken = clusterTokenFate(ctx, ct, cred)
				return FailLogin(t.user.pluginSignInRefused(""), clierr.StageClusterToken, st, cred, entry)
			}
			owner = want
			// Each create that names an auth config must name the call's, and
			// one of them must name it.
			if t.user.wantAuthConfig() != "" {
				named := cred.AuthConfig
				if named == "" {
					named = ct.AuthConfig
				}
				if named == "" || t.user.otherAuthConfig(ct.AuthConfig) {
					st.ClusterToken = clusterTokenFate(ctx, ct, cred)
					return FailLogin(t.user.pluginAuthConfigRefused(ct.AuthConfig), clierr.StageClusterToken, st, cred, entry)
				}
			}
		}
		// The login records the auth config of its own create when that
		// names one, else the cluster token's.
		recorded := cred.AuthConfig
		if recorded == "" {
			recorded = ct.AuthConfig
		}
		persist, berr := config.PersistLoginInput{
			Name: entry, CollisionSuffix: true, CanonicalURL: in.serverID, CA: ca, SignedInWithSkipVerify: skippedVerify,
			Provenance: clierr.ProvenanceExecLogin, TokenRef: cred.Ref, TokenUserID: owner, TokenAuthConfig: recorded,
			Bearer: cred.Token, ExpiresAt: cred.ExpiresAt,
			OwnsEntry: true, Decision: &decision, Reading: config.ReadForPlugin,
			Policy: decision.Policy, ObservedDeclaration: cfg.CredentialStore,
			Declaration: config.DeclarationFor(cfg.CredentialStore, "", decision.Policy),
			OpenStore:   t.loginStoreOpener(),
		}.WithRecordableServerText()
		if berr != nil {
			// A new sign-in gets the same response; the recovery does not
			// suggest a new login.
			st.ClusterToken = clusterTokenFate(ctx, ct, cred)
			st.NoLoginAgain = true
			return FailLogin(unrecordableLogin(berr), clierr.StageCommit, st, cred, entry)
		}
		out, perr := config.PersistLoginCredential(ctx, t.dir, persist)
		st.Warnings = append(st.Warnings, out.Warnings...)
		st.Config, st.Commit, st.ConfigRecovery, st.CompensationError = out.ConfigState, out.Commit, out.ConfigRecovery, out.CompensationError
		if perr != nil {
			primary := fromBelow(perr)
			switch {
			case out.Aborted != "":
				primary = withMarker(clierr.New(clierr.CodeConflict, out.Aborted).WithCause(perr), errNoFixInKubeconfig)
			case errors.Is(perr, config.ErrTokenStoreUnsupported):
				primary = withMarker(clierr.New(clierr.CodeGeneric,
					clierr.Text(fmt.Sprintf("the credential store (policy %s) cannot store a login credential (%v), and one cannot be reused across clusters; fix the store, or turn the setting off", decision.Policy, perr),
						clierr.Lead(" with: "), clierr.NewCommand(config.TokenReuseOffWords))).
					WithCause(perr), errNoFixInKubeconfig)
			}
			if cerr := ctx.Err(); cerr != nil {
				primary = cerr
			}
			st.ClusterToken = clusterTokenFate(ctx, ct, cred)
			name := out.Name
			if name == "" {
				name = entry
			}
			return FailLogin(primary, clierr.StageCommit, st, cred, name)
		}
		entry, records = out.Name, out.SupersededTokens
		// The record this invocation goes on to write is bound to what the
		// lookup above read, with the entry this login just wrote as its
		// last write wrote it - from the write itself, never a re-read.
		result = Token{Token: ct.Bearer, ExpiresAt: ct.ExpiresAt, fresh: newFreshToken(ct, client, base, cred.Token),
			binding: out.CacheBindingOver(t.cacheDir(), lookup), loginToken: cred.Token, loginClient: client, loginIsNew: true}
		warnings = append(warnings, st.Warnings...)
		// A login token that outlives the sign-in is listed with how it ends.
		loginFate := SessionTokenFate(cred)
		if w, ok := LoginTokenWarning(loginFate, func(f clierr.TokenFate) string {
			return signInLeftover(f, ct.UserID, cred.Marker)
		}); ok {
			warnings = append(warnings, w)
		}
		return nil
	})
	if verifiedRejection && errors.Is(err, errNoStoredCredential) {
		// The caller's interactive sign-in follows the same rule.
		err = &rejectedOverVerified{err: err}
	}
	if err != nil {
		if !ran {
			err = fromBelow(err)
		}
		return Token{}, nil, err
	}
	if acquired && len(records) > 0 {
		rep := RetireSuperseded(ctx, config.ReadForPlugin, t.dir, entry, in.serverID, cred, records)
		warnings = append(warnings, rep.Warnings...)
	}
	return result, warnings, nil
}

// entryNameCharacters is the refusal of a plugin-created login whose entry
// name, built from the server URL's host, would print as another name. The
// remedy is a login under a name of the operator's own, which needs no
// terminal. The refused URL never goes into the command: the printer removes
// the characters, so a command that held the URL would name another host.
// The operator fills in <url>.
func (u userCheck) entryNameCharacters(cfg *config.Config, p config.NameProblem) *clierr.Error {
	login := NoTerminalLogin(cfg, "", u.clusterID, "<url>", u.caSource, u.caFrom, false)
	piped := "pipe an API token"
	if u.userID != "" {
		piped += " of " + clierr.ShellQuote(u.userID)
	}
	remedy := login.Instruction("to log in under a name of your own, " + piped)
	if u.authConfig != "" {
		piped += " made through auth config " + clierr.ShellQuote(u.authConfig)
		remedy = login.InstructionSignIn("to log in under a name of your own, sign in", u.authConfig, piped)
	}
	why := "the server URL's host is not valid UTF-8"
	if !p.InvalidUTF8 {
		why = fmt.Sprintf("the server URL's host holds U+%04X, which is removed when a name is printed", p.Rune)
	}
	return withMarker(clierr.New(clierr.CodeValidation, why+"; the exec plugin cannot create a kubectl login for it; <url> stands for the server's address; "+remedy), errNoFixInKubeconfig)
}

// unrecordableLogin is the refusal of a sign-in by the exec plugin whose user
// id, auth config, token name or token expiry config.yaml cannot record: the
// text of config.RecordableServerTextError, then how to get kubectl a token
// for this server until the server returns a value that can be recorded.
// With token reuse off the plugin signs in for each cluster and records none
// of them in config.yaml.
func unrecordableLogin(err error) error {
	ce := clierr.From(err)
	return withMarker(ce.WithMessage(clierr.Text(ce.Message+"; to use kubectl with this server until the administrator fixes it, turn token reuse off",
		clierr.Lead(" with: "), clierr.NewCommand(config.TokenReuseOffWords))), errNoFixInKubeconfig)
}

// freshCredentialError names a rejection of the credential this login just
// created: a 401 here is not a stale credential to refresh but a hard
// failure, and a 403 is the permission error it always is.
func freshCredentialError(err error) error {
	switch {
	case errors.Is(err, errCredentialUnauthorized):
		return withMarker(clierr.New(clierr.CodeAuth, "the server rejected the login credential it just issued: "+clierr.From(err).Message).WithCause(err), errNoFixInKubeconfig)
	case errors.Is(err, errCredentialForbidden):
		return withMarker(clierr.New(clierr.CodeRBAC, "the login credential cannot create tokens: "+clierr.From(err).Message).WithCause(err), errNoFixInKubeconfig)
	}
	return err
}

// plaintextDisclosure is the warning for a login that will commit to the
// plaintext file store: the text to show and the credentials file it names.
// Both are empty for any other store.
type plaintextDisclosure struct{ text, path string }

// storeDecision records the backend the credential will reach, decided
// before the interactive login, and the disclosure to give when that
// backend is the plaintext file. It is the login's own answer - the same
// check `auth login` runs before its sign-in, with the probe the login
// pays anyway - so a login that will commit to the file store has its
// disclosure ready before the sign-in, and one the directory's own
// state refuses, such as a change record that cannot be read, is refused
// here: this login has a terminal only sometimes, and a refusal after the
// sign-in would have cost a server-issued token for a login that was never
// going to be accepted. Steps an earlier change left are not refused here:
// the commit replays them under the lock and decides then. The commit
// revalidates it. The decision does not record the disclosure as given;
// the sign-in's hook does, when it shows the text.
func storeDecision(dir string, cfg *config.Config, entry string) (config.StoreDecision, plaintextDisclosure, error) {
	policy, err := config.EffectivePolicy(cfg.CredentialStore)
	if err != nil {
		return config.StoreDecision{}, plaintextDisclosure{}, err
	}
	if err := config.CheckOrphanCredentials(dir, cfg, entry); err != nil {
		return config.StoreDecision{}, plaintextDisclosure{}, err
	}
	// The orphan check reads no record for an entry that exists: the record
	// of a plugin login this login refreshes is read here, and one another
	// version of the CLI wrote refuses the login before its sign-in.
	if _, exists := cfg.LookupEntry(entry); exists {
		if err := config.CheckIdentityRecordVersion(dir, entry); err != nil {
			return config.StoreDecision{}, plaintextDisclosure{}, err
		}
	}
	backend, err := config.LoginStoreChange(dir, cfg, entry, policy, config.DeclarationFor(cfg.CredentialStore, "", policy))
	if err != nil {
		return config.StoreDecision{}, plaintextDisclosure{}, err
	}
	d := config.StoreDecision{RequireSetting: true, Policy: policy}
	if backend != "file" {
		return d, plaintextDisclosure{}, nil
	}
	path := config.CredentialsFilePath(dir)
	return d, plaintextDisclosure{
		text: fmt.Sprintf("token reuse is on and the credential store is the plaintext file %s: the login credential this sign-in creates (unscoped, reusable across clusters) will be written there", path),
		path: path,
	}, nil
}

// clusterTokenFate projects the cluster token's create onto its fate and
// revokes it when it is named, with the login credential as bearer: the
// unscoped credential reaches the management plane, which the cluster
// token's own scope would not.
func clusterTokenFate(ctx context.Context, ct CreateResult, cred LoginCredential) *clierr.TokenFate {
	if ct.Outcome == "" || ct.Outcome == CreateNotAttempted {
		return nil
	}
	f := &clierr.TokenFate{Outcome: ct.Outcome, Kind: ct.Kind, Ref: ct.Ref, Marked: ct.Marked, CreatedAt: ct.CreatedAt, ExpiresAt: ct.ExpiresAt}
	if ct.Outcome == CreateKnown && ct.Ref != nil {
		out := cred.RevokeCreated(ctx, *ct.Ref)
		f.Cleanup = &out
	} else {
		f.Cleanup = &clierr.RevokeOutcome{Result: ResultNotAttempted}
	}
	return f
}
