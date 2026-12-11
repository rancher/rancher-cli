package token

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/rancher/rancher-cli/internal/client/kube"
	"github.com/rancher/rancher-cli/internal/client/tlstrust"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// userCheck is what a call with --user-id checks its tokens against, and
// what its remedies are filled in with: the user id ("" for a call
// without --user-id), the call's auth config (its --auth-provider with
// --user-id, "" for none), the call's cluster, its canonical server URL, and
// the CA it resolved (a path or an inline PEM). A call without --user-id
// whose --name identifies an entry that records a user is checked against
// that user, and against the auth config the entry records when it records
// one, which entry, entryUser and entryAuthConfig carry: a separate input,
// since a user id would also turn on the lookup by owner across entries.
type userCheck struct {
	userID, authConfig, clusterID, serverID, caSource string
	// caFrom is where caSource came from: --cacert, RANCHER_CLI_CACERT or a
	// profile, whose name the remedy gives for an inline CA.
	caFrom config.CASource
	// entry is the entry the call's --name identified, entryUser the user it
	// records and entryAuthConfig the auth config it records. All are empty
	// for a call that identifies no entry; entryUser and entryAuthConfig are
	// empty for an entry that records none, and for a plugin login entry
	// while token reuse is off, which no call reads.
	entry, entryUser, entryAuthConfig string
}

// want is the user every token the call hands kubectl must belong to: the
// call's --user-id, else the user the identified entry records, "" for none.
func (u userCheck) want() string {
	if u.userID != "" {
		return u.userID
	}
	return u.entryUser
}

// otherOwner reports whether a recorded owner is known and is not the
// user the call is checked against.
func (u userCheck) otherOwner(recorded string) bool {
	w := u.want()
	return w != "" && recorded != "" && recorded != w
}

// differsFromEntry reports whether the call's --user-id and the user the
// identified entry records are both known and differ.
func (u userCheck) differsFromEntry() bool {
	return u.userID != "" && u.entryUser != "" && u.userID != u.entryUser
}

// entryUserMismatch is the refusal of a call whose --user-id is not the user
// its identified entry records, made before any request: a stored login of the
// entry, if it has one, is no answer, and nothing is signed in for a user the
// entry does not record. The exec block's own arguments come first.
func (u userCheck) entryUserMismatch(cfg *config.Config) *clierr.Error {
	msg := config.EntryLabel(u.entry) + " records Rancher user " + clierr.ShellQuote(clierr.IDText(u.entryUser)) +
		", and this exec block names user " + clierr.ShellQuote(u.userID) + " with --user-id; set --user-id " + clierr.ShellQuote(u.entryUser) +
		" in the exec block, or give --name of a profile or kubectl login that records " + clierr.ShellQuote(u.userID)
	return withMarker(clierr.New(clierr.CodeAuth, clierr.NoteOnce(clierr.Text(msg, clierr.Lead("; or regenerate the kubeconfig with: "), kubeconfigRemedy("", u.clusterID)))).WithCause(errLookupRefused), errFixInKubeconfig)
}

// differsFromEntryAuthConfig reports whether the call's --auth-provider and the
// auth config the identified entry records are both known and differ.
func (u userCheck) differsFromEntryAuthConfig() bool {
	return u.authConfig != "" && u.entryAuthConfig != "" && u.authConfig != u.entryAuthConfig
}

// entryAuthConfigMismatch is the refusal of a call whose --auth-provider is not
// the auth config its identified entry records, made before any request, like
// entryUserMismatch. The exec block's own arguments come first.
func (u userCheck) entryAuthConfigMismatch(cfg *config.Config) *clierr.Error {
	msg := config.EntryLabel(u.entry) + " records auth config " + clierr.ShellQuote(u.entryAuthConfig) +
		", and this exec block names auth config " + clierr.ShellQuote(u.authConfig) + " with --auth-provider; set --auth-provider " +
		clierr.ShellQuote(u.entryAuthConfig) + " in the exec block or leave it out, or give --name of a profile or kubectl login that records " + clierr.ShellQuote(u.authConfig)
	return withMarker(clierr.New(clierr.CodeAuth, clierr.NoteOnce(clierr.Text(msg, clierr.Lead("; or regenerate the kubeconfig with: "), kubeconfigRemedy("", u.clusterID)))).WithCause(errLookupRefused), errFixInKubeconfig)
}

// wantAuthConfig is the auth config every token the call hands kubectl must be
// made through: the call's --auth-provider, else the one the identified entry
// records when the entry's user is the user the call is checked against; ""
// for none.
func (u userCheck) wantAuthConfig() string {
	if u.authConfig != "" {
		return u.authConfig
	}
	if u.entryUser != "" && (u.userID == "" || u.userID == u.entryUser) {
		return u.entryAuthConfig
	}
	return ""
}

// authConfigSource says, after the auth config a refusal names as the one
// expected, where the call got it from: the exec block's --auth-provider, or
// the profile or kubectl login its --name identifies.
func (u userCheck) authConfigSource() string {
	if u.authConfig == "" && u.entryAuthConfig != "" {
		return ", the auth config that " + config.EntryLabel(u.entry) + " records and this exec block names with --name"
	}
	return ", which this exec block names with --auth-provider"
}

// otherAuthConfig reports whether a recorded auth config is known and is
// not the one the call is checked against. A call without one has none to
// differ from.
func (u userCheck) otherAuthConfig(recorded string) bool {
	w := u.wantAuthConfig()
	return w != "" && recorded != "" && recorded != w
}

// relogin is the way to a login of the call's user, through the call's
// auth config when it names one, for entry, as a sentence names it, and the
// command alone, the hint. For a user entry it is a login of that entry
// with a piped token, which needs no terminal. For a plugin login entry,
// which auth login refuses by name, it is the entry's removal, after which
// the next call signs in as the user in a terminal or uses a login of an
// entry of the user's own choice; there is no hint.
func (u userCheck) relogin(cfg *config.Config, entry string, plugin bool) (text string, hint clierr.Command) {
	quoted := clierr.ShellQuote(entry)
	through := ""
	if u.authConfig != "" {
		through = " through auth config " + clierr.ShellQuote(u.authConfig)
	}
	if plugin || config.IsExecLoginEntryName(entry) {
		login := NoTerminalLogin(cfg, "", u.clusterID, u.serverID, u.caSource, u.caFrom, false)
		piped := "a login piped"
		if u.authConfig != "" {
			piped = "a login made" + through + " and piped"
		}
		next := login.Instruction("the next call signs in as " + clierr.ShellQuote(u.userID) + through + " in a terminal; or it uses " + piped)
		return clierr.NoteOnce(clierr.Text("remove "+quoted, clierr.Lead(" with: "), config.PluginLoginRemoval(entry)) + "; " + next), clierr.Command{}
	}
	of := ""
	if u.authConfig != "" {
		of = " made" + through
	}
	hint = clierr.NewCommand(config.LoginWords).Arg(entry).Flag("--token-stdin")
	return clierr.Text("pipe an API token of "+clierr.ShellQuote(u.userID)+of, clierr.Lead(" to: "), hint), hint
}

// authConfigRemedy is the way to a login of entry made through the call's
// auth config: for a user entry, a sign-in through it, the command being
// the hint, or the piped token relogin gives; for a plugin login entry
// relogin's removal, with no hint.
func (u userCheck) authConfigRemedy(cfg *config.Config, entry string, plugin bool) (text string, hint clierr.Command) {
	text, _ = u.relogin(cfg, entry, plugin)
	if plugin || config.IsExecLoginEntryName(entry) {
		return text, clierr.Command{}
	}
	signIn := clierr.NewCommand(config.LoginWords).Arg(entry).FlagValue("--auth-provider", u.authConfig)
	return clierr.NoteOnce(clierr.Text("sign in through auth config "+clierr.ShellQuote(u.authConfig), clierr.Lead(" with: "), signIn) + "; or " + text), signIn
}

// entryAuthConfigRefused is the refusal of a call with an auth config whose
// entry holds a login made through another one, or, for a plugin login entry
// that holds none, was last logged in through another: no request is made
// with it. The way on is a login of that entry through the call's auth
// config.
func (u userCheck) entryAuthConfigRefused(cfg *config.Config, entry, recorded string, plugin, holds bool) *clierr.Error {
	subject := "profile " + clierr.ShellQuote(entry)
	state := " has a login made through auth config " + clierr.ShellQuote(recorded)
	if plugin {
		subject = "kubectl login " + clierr.ShellQuote(entry)
		if !holds {
			state = " was last logged in through auth config " + clierr.ShellQuote(recorded)
		}
	}
	text, hint := u.authConfigRemedy(cfg, entry, plugin)
	return withMarker(clierr.New(clierr.CodeAuth, clierr.NoteOnce(subject+state+", and this exec block names --auth-provider "+clierr.ShellQuote(u.authConfig)+"; "+text)).WithHintCommand(hint), errAfterLogin)
}

// loginOfNewEntry is the way to a login when no profile is one the call can log
// in to: a new profile for the server, with the CA the call resolved, then the
// kubeconfig regenerated from it. It is two commands and has no hint. The
// caller adds the note about the profile it selects.
func (u userCheck) loginOfNewEntry(cfg *config.Config) string {
	login := NoTerminalLogin(cfg, "", u.clusterID, u.serverID, u.caSource, u.caFrom, false)
	steps := clierr.NewSequence().
		Then("", login.Login()).
		Then("then ", kubeconfigRemedyForNewEntry(u.clusterID))
	return clierr.Text(login.WithFacts("pipe an API token"), clierr.Lead(" to: "), steps)
}

// entryOwnerRefused is the refusal of a call whose entry holds a login
// another user's token was recorded for, or for a plugin login entry that
// holds none was last logged in as another user: no request is made with
// it. The call's user logs in again, or, with a cluster, the kubeconfig is
// regenerated from an entry that holds that user's login.
func (u userCheck) entryOwnerRefused(cfg *config.Config, entry, owner string, plugin, holds bool) *clierr.Error {
	subject := "profile " + clierr.ShellQuote(entry)
	state := " has the login of Rancher user " + clierr.ShellQuote(clierr.IDText(owner))
	switch {
	case plugin:
		subject = "kubectl login " + clierr.ShellQuote(entry)
		if !holds {
			state = " was last logged in as Rancher user " + clierr.ShellQuote(clierr.IDText(owner))
		}
	case !holds:
		state = " records Rancher user " + clierr.ShellQuote(clierr.IDText(owner))
	}
	text, hint := u.relogin(cfg, entry, plugin)
	msg := subject + state + ", and this exec block names user " + clierr.ShellQuote(u.userID) + " with --user-id; " + text
	if u.clusterID != "" {
		regenerate := kubeconfigRemedy("", u.clusterID)
		msg += clierr.Text("; or regenerate the kubeconfig from a profile that has the login of "+clierr.ShellQuote(u.userID), clierr.Lead(" with: "), regenerate)
	}
	return withMarker(clierr.New(clierr.CodeAuth, clierr.NoteOnce(msg)).WithHintCommand(hint), errAfterLogin)
}

// entryNameTooLong is the refusal of a plugin-created login whose entry
// would have a name the credential store cannot hold: a login of a user
// entry under a shorter name is the way to a stored login, a sign-in through
// the call's auth config when it names one, or a piped token.
func (u userCheck) entryNameTooLong(cfg *config.Config, length int) *clierr.Error {
	login := NoTerminalLogin(cfg, "", u.clusterID, u.serverID, u.caSource, u.caFrom, false)
	piped := "pipe an API token"
	if u.userID != "" {
		piped += " of " + clierr.ShellQuote(u.userID)
	}
	subject := "the kubectl login for this server"
	remedy := login.Instruction("to log in under a shorter name, " + piped)
	if u.authConfig != "" {
		subject += ", for Rancher user " + clierr.ShellQuote(u.userID) + " through auth config " + clierr.ShellQuote(u.authConfig) + ","
		piped += " made through auth config " + clierr.ShellQuote(u.authConfig)
		remedy = login.InstructionSignIn("to log in under a shorter name, sign in", u.authConfig, piped)
	}
	return withMarker(clierr.New(clierr.CodeValidation, fmt.Sprintf(
		"%s would have a name of %d characters, and the credential store accepts at most %d; %s",
		subject, length, config.MaxEntryNameLength, remedy)), errNoFixInKubeconfig)
}

// revokedClause says what became of a token this call created and then
// refused to hand kubectl: revoked, or how to revoke it.
func revokedClause(subject string, ref *TokenRef, out RevokeOutcome) string {
	switch {
	case out.Result == ResultRevoked || out.Result == ResultAlreadyGone:
		return subject + " was revoked"
	case ref == nil:
		return subject + " could not be identified; it was not revoked"
	}
	cause := ""
	if e := shownOutcome(out).Error; e != "" {
		cause = " (" + e + ")"
	}
	words := " could not be revoked"
	if out.Result == ResultUnknown {
		// The delete may have been applied.
		words = " may not have been revoked"
	}
	if !config.RecordableServerText(ref.Name) {
		return subject + words + cause + "; " + nameNotRecordable(*ref)
	}
	if ref.Kind == TokenKindV3 {
		return subject + words + cause + "; " + v3AdminRemedy(*ref, "")
	}
	return clierr.Text(subject+words+cause, clierr.Lead("; revoke it with: "), clierr.Revoke(*ref))
}

// nameNotRecordable says how to find a token whose name fails
// config.RecordableServerText: its name is shown cut, and the list contains it.
// The command that lists the tokens is an administrator's for a v3 token.
func nameNotRecordable(ref TokenRef) string {
	shown := "its name is " + config.ShownServerText(ref.Name)
	if ref.Kind == TokenKindV3 {
		return clierr.Text(shown, clierr.Lead("; an administrator can find it with: "), clierr.NewCommand("get management-tokens"))
	}
	return clierr.Text(shown, clierr.Lead("; find it with: "), clierr.NewCommand("get tokens"))
}

// revokeRefused revokes a token the call created and refused to hand
// kubectl, with the bearer that created it, detached from the call's
// cancellation, and returns what became of it.
func revokeRefused(ctx context.Context, fresh *freshToken) RevokeOutcome {
	cctx, cancel := cleanupContext(ctx)
	defer cancel()
	return fresh.cleanup(cctx)
}

// fateDetails is the refused token's fate as an error's details, the shape
// a cancelled wait for the direct endpoint reports it in.
func fateDetails(fresh *freshToken, out RevokeOutcome) directWaitDetails {
	c := fresh.create
	return directWaitDetails{Fate: shownFate(&clierr.TokenFate{Outcome: c.Outcome, Kind: c.Kind, Ref: c.Ref, Marked: c.Marked, CreatedAt: c.CreatedAt, Cleanup: &out}),
		unscoped: c.ClusterName == ""}
}

// checkCreatedOwner is the check of a token created from a stored login for
// a call with --user-id: the create response must name the call's user as
// the owner. Any other answer revokes the token, with the stored login as
// bearer, before anything is cached. sc is the entry whose login made it.
func (u userCheck) checkCreatedOwner(ctx context.Context, cfg *config.Config, created CreateResult, fresh *freshToken, sc storedCredential) error {
	if created.UserID == u.userID {
		return nil
	}
	out := revokeRefused(ctx, fresh)
	if created.UserID == "" {
		return withMarker(clierr.New(clierr.CodeGeneric, "the token create response for "+config.EntryLabel(sc.name)+
			" named no owner; it cannot be checked against --user-id "+clierr.ShellQuote(u.userID)+"; "+
			revokedClause("the token", created.Ref, out)).WithDetails(fateDetails(fresh, out)), errNoFixInKubeconfig)
	}
	text, hint := u.relogin(cfg, sc.name, sc.entry.Provenance == clierr.ProvenanceExecLogin)
	return withMarker(clierr.New(clierr.CodeAuth, clierr.NoteOnce("the stored login of "+config.EntryLabel(sc.name)+" belongs to Rancher user "+shownUserID(created.UserID)+
		", not to "+clierr.ShellQuote(u.userID)+", which this exec block names with --user-id; "+
		revokedClause("the token created from it", created.Ref, out)+"; "+text)).WithHintCommand(hint).WithDetails(fateDetails(fresh, out)), errAfterLogin)
}

// refuseNoAuthConfig is the refusal of a token created from a stored login
// whose create response named no auth config, for a call with an auth
// config: the token is revoked, with the stored login as bearer.
func (u userCheck) refuseNoAuthConfig(ctx context.Context, created CreateResult, fresh *freshToken, sc storedCredential) error {
	out := revokeRefused(ctx, fresh)
	return withMarker(clierr.New(clierr.CodeAuth, "the token create response for "+config.EntryLabel(sc.name)+
		" named no auth config; it cannot be checked against --auth-provider "+clierr.ShellQuote(u.authConfig)+"; "+
		revokedClause("the token", created.Ref, out)).WithDetails(fateDetails(fresh, out)), errNoFixInKubeconfig)
}

// refuseOtherAuthConfig is the refusal of a token created from a stored
// login that was made through another auth config than the call's: the token
// is revoked, with the stored login as bearer, and the remedy is a login of
// that entry through the call's auth config. When the auth config the token
// names fails config.RecordableServerText, the message shows it as
// config.ShownServerText does, and no login of that entry through the call's
// auth config can succeed, since auth login refuses the same response; the
// remedy is an exec block without --auth-provider.
func (u userCheck) refuseOtherAuthConfig(ctx context.Context, cfg *config.Config, created CreateResult, fresh *freshToken, sc storedCredential) error {
	out := revokeRefused(ctx, fresh)
	if !config.RecordableServerText(created.AuthConfig) {
		return withMarker(clierr.New(clierr.CodeAuth, clierr.NoteOnce("the token created from the stored login of "+config.EntryLabel(sc.name)+
			" was made through auth config "+config.ShownServerText(created.AuthConfig)+", not "+clierr.ShellQuote(u.authConfig)+
			", which this exec block names with --auth-provider; "+revokedClause("the token", created.Ref, out)+
			"; to use kubectl with this login, leave --auth-provider out of the exec block")).
			WithDetails(fateDetails(fresh, out)), errFixInKubeconfig)
	}
	text, hint := u.authConfigRemedy(cfg, sc.name, sc.entry.Provenance == clierr.ProvenanceExecLogin)
	return withMarker(clierr.New(clierr.CodeAuth, clierr.NoteOnce("the token created from the stored login of "+config.EntryLabel(sc.name)+
		" was made through auth config "+clierr.ShellQuote(created.AuthConfig)+", not "+clierr.ShellQuote(u.authConfig)+
		", which this exec block names with --auth-provider; "+revokedClause("the token", created.Ref, out)+"; "+text)).
		WithHintCommand(hint).WithDetails(fateDetails(fresh, out)), errAfterLogin)
}

// refuseUnrecordableAuthConfig is the refusal of a token created from a
// stored login whose entry records no auth config, for a call with an auth
// config, when the create response named an auth config config.yaml cannot
// record: the token is revoked, with the stored login as bearer, and nothing
// is recorded. --auth-provider takes only an object name, and no object name
// can match that response; an exec block without it gets the token, checked
// against --user-id alone.
func (u userCheck) refuseUnrecordableAuthConfig(ctx context.Context, created CreateResult, fresh *freshToken) error {
	out := revokeRefused(ctx, fresh)
	ce := clierr.From(config.RecordableServerTextError("auth config", created.AuthConfig))
	return withMarker(ce.WithMessage(clierr.NoteOnce(ce.Message+"; "+revokedClause("the token", created.Ref, out)+
		"; to use kubectl with this login, leave --auth-provider out of the exec block")).WithDetails(fateDetails(fresh, out)), errFixInKubeconfig)
}

// noOwnerWithoutExtTokens is the refusal of a call with --user-id on a
// Rancher that does not serve ext.cattle.io: the stored login itself would
// be handed kubectl, and no response names whose login it is.
func (u userCheck) noOwnerWithoutExtTokens(entry string) *clierr.Error {
	return withMarker(clierr.New(clierr.CodeCapabilityUnsupported, "this Rancher does not serve ext.cattle.io; no token create response names the Rancher user of the login of "+
		config.EntryLabel(entry)+", and --user-id "+clierr.ShellQuote(u.userID)+" cannot be checked; Rancher "+config.MinRancherVersion+" or later is required").
		WithDetails(clierr.CapabilityUnsupportedDetails{Feature: "ext.cattle.io/v1 tokens", Server: u.serverID}), errNoFixInKubeconfig)
}

// selfSubjectReviewPath is the SelfSubjectReview collection under a
// cluster's path through the Rancher proxy.
const selfSubjectReviewPath = "/apis/authentication.k8s.io/v1/selfsubjectreviews"

// maxOwnerBody bounds what the owner request reads of an answer; a review
// is a few hundred bytes.
const maxOwnerBody = 1 << 20

// requestOwner asks whose token bearer is: one SelfSubjectReview through
// the cluster's own path, since a token scoped to the cluster is refused on
// any other, and the user it reports, which Rancher sets to the token's
// owner. The answer carries no uid; the name is compared.
func requestOwner(ctx context.Context, client *http.Client, base, clusterID, bearer string) (string, error) {
	body := []byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview"}`)
	req, err := kube.NewWriteRequest(ctx, http.MethodPost, base+"/k8s/clusters/"+url.PathEscape(clusterID)+selfSubjectReviewPath, bytes.NewReader(body))
	if err != nil {
		return "", withMarker(clierr.New(clierr.CodeGeneric, "building the SelfSubjectReview request: "+err.Error()), errNoFixInKubeconfig)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, err := client.Do(req)
	var raw []byte
	if err == nil {
		// One byte past the bound tells an answer that is too large from
		// one that fits; nothing past it is read.
		raw, err = io.ReadAll(io.LimitReader(resp.Body, maxOwnerBody+1))
		_ = resp.Body.Close()
	}
	if err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return "", cerr
		}
		if ce := tlstrust.TypedError(err); ce != nil {
			return "", fromBelow(ce)
		}
		return "", withMarker(clierr.Retryable(clierr.CodeGeneric, "posting a SelfSubjectReview: "+err.Error()), errNoFixInKubeconfig)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", fromBelow(clierr.FromResponse("posting a SelfSubjectReview", http.MethodPost, resp.StatusCode, raw,
			&clierr.Request{Cluster: clusterID, Endpoint: true, Unresolved: true}))
	}
	var review struct {
		Status struct {
			UserInfo struct {
				Username string `json:"username"`
			} `json:"userInfo"`
		} `json:"status"`
	}
	if len(raw) > maxOwnerBody {
		return "", withMarker(clierr.New(clierr.CodeGeneric, fmt.Sprintf("the SelfSubjectReview response is larger than %d bytes", maxOwnerBody)), errNoFixInKubeconfig)
	}
	if json.Unmarshal(raw, &review) != nil {
		return "", withMarker(clierr.New(clierr.CodeGeneric, "the SelfSubjectReview response is not readable"), errNoFixInKubeconfig)
	}
	if review.Status.UserInfo.Username == "" {
		return "", withMarker(clierr.New(clierr.CodeGeneric, "the SelfSubjectReview response named no user"), errNoFixInKubeconfig)
	}
	return review.Status.UserInfo.Username, nil
}

// checkSignInOwner is the check of the token an interactive sign-in made
// for a call with --user-id, the token created with the sign-in's login
// token, scoped to the cluster or, with none, for Rancher itself: the owner
// its create response named (an ext token's spec.userID), when it named one,
// else the one the owner request reports (through the local cluster when the
// call has no cluster), must be the call's user, and, for a call with an auth
// config, the auth config the response names must be that one
// (checkSignInAuthConfig). Any other answer, or a failed request, revokes
// the token with its own bearer before anything is cached; a token that
// cannot be revoked ends as fresh.leftover() says.
func (u userCheck) checkSignInOwner(ctx context.Context, client *http.Client, base string, created CreateResult, fresh *freshToken) error {
	want := u.want()
	owner := created.UserID
	if owner == "" {
		var err error
		cluster := u.clusterID
		if cluster == "" {
			cluster = "local"
		}
		owner, err = requestOwner(ctx, client, base, cluster, created.Bearer)
		if err != nil {
			out := revokeRefused(ctx, fresh)
			code, retryable := clierr.CodeGeneric, false
			if ce, ok := errors.AsType[*clierr.Error](err); ok {
				code, retryable = ce.Code, ce.Retryable
			}
			return withMarker(clierr.New(code, "checking the signed-in user against "+u.checkedAgainst()+": "+err.Error()+"; "+
				signInRevokedClause("the token the sign-in created", created.Ref, out, fresh.leftover())).WithRetryable(retryable).WithCause(err).WithDetails(fateDetails(fresh, out)), errNoFixInKubeconfig)
		}
	}
	if owner == want {
		return u.checkSignInAuthConfig(ctx, created, fresh)
	}
	out := revokeRefused(ctx, fresh)
	return withMarker(clierr.New(clierr.CodeAuth, "the sign-in was made as Rancher user "+shownUserID(owner)+", and "+u.userNamedBy(want)+"; "+
		signInRevokedClause("the token it created", created.Ref, out, fresh.leftover())+"; "+u.signInAs(want)).
		WithDetails(fateDetails(fresh, out)), errFixInKubeconfig)
}

// checkedAgainst names what a sign-in is checked against: --user-id, or the
// user the identified entry records.
func (u userCheck) checkedAgainst() string {
	if u.userID == "" && u.entryUser != "" {
		return "the user that " + config.EntryLabel(u.entry) + " records"
	}
	return "--user-id " + clierr.ShellQuote(u.userID)
}

// userNamedBy is "this exec block names user X with --user-id", or, for a
// call checked against the entry's recorded user, who records it.
func (u userCheck) userNamedBy(want string) string {
	if u.userID == "" && u.entryUser != "" {
		return config.EntryLabel(u.entry) + ", which this exec block names with --name, records user " + clierr.ShellQuote(want)
	}
	return "this exec block names user " + clierr.ShellQuote(want) + " with --user-id"
}

// signInAs ends a refusal of a sign-in made as another user: whom to sign in
// as. For a call checked against the entry's recorded user the exec block's
// own arguments come first.
func (u userCheck) signInAs(want string) string {
	if u.userID == "" && u.entryUser != "" {
		return "set --name in the exec block to a profile or kubectl login of the user who signed in, or sign in as " + clierr.ShellQuote(want)
	}
	return "sign in as " + clierr.ShellQuote(want)
}

// checkSignInAuthConfig is the second half of checkSignInOwner, for a call
// with an auth config: the token's create response must name that auth
// config. A browser sign-in chooses its auth config on Rancher's page, so
// only it can return another; a response that names none cannot be checked.
// Either revokes the token with its own bearer before anything is cached.
func (u userCheck) checkSignInAuthConfig(ctx context.Context, created CreateResult, fresh *freshToken) error {
	want := u.wantAuthConfig()
	if want == "" || created.AuthConfig == want {
		return nil
	}
	out := revokeRefused(ctx, fresh)
	revoked := signInRevokedClause("the token it created", created.Ref, out, fresh.leftover())
	if created.AuthConfig == "" {
		return withMarker(clierr.New(clierr.CodeAuth, "the token create response of the sign-in named no auth config; it cannot be checked against "+u.authConfigChecked()+"; "+revoked).
			WithDetails(fateDetails(fresh, out)), errNoFixInKubeconfig)
	}
	return withMarker(clierr.New(clierr.CodeAuth, "the sign-in was made through auth config "+shownAuthConfig(created.AuthConfig)+", not "+clierr.ShellQuote(want)+
		u.authConfigSource()+"; "+revoked+"; "+u.signInPageChoice()).
		WithDetails(fateDetails(fresh, out)), errFixInKubeconfig)
}

// shownAuthConfig is an auth config the server named, as a refusal shows it:
// quoted when config.RecordableServerText accepts it, else as
// config.ShownServerText cuts and escapes it.
func shownAuthConfig(authConfig string) string {
	if config.RecordableServerText(authConfig) {
		return clierr.ShellQuote(authConfig)
	}
	return config.ShownServerText(authConfig)
}

// shownUserID is a user id the server named, as a refusal shows it: quoted and
// escaped when config.RecordableServerText accepts it, else as
// config.ShownServerText cuts and escapes it.
func shownUserID(userID string) string {
	if config.RecordableServerText(userID) {
		return clierr.ShellQuote(clierr.IDText(userID))
	}
	return config.ShownServerText(userID)
}

// authConfigChecked names what a sign-in's auth config is checked against:
// --auth-provider, or the auth config the identified entry records.
func (u userCheck) authConfigChecked() string {
	if u.authConfig == "" && u.entryAuthConfig != "" {
		return "the auth config that " + config.EntryLabel(u.entry) + " records"
	}
	return "--auth-provider " + clierr.ShellQuote(u.authConfig)
}

// signInPageChoice ends a refusal of a sign-in made through another auth
// config: what to select on the sign-in page. An auth config whose name in
// lower case is a SAML provider name is named by that provider's label: the
// page shows the label for it when the auth config is of that provider's
// type, and this message does not know the type.
func (u userCheck) signInPageChoice() string {
	want := u.wantAuthConfig()
	if label, ok := samlVendorLabels[strings.ToLower(want)]; ok {
		return "on the sign-in page, select " + clierr.ShellQuote(label) + " (auth config " + clierr.ShellQuote(want) + ")"
	}
	return "on the sign-in page, select auth config " + clierr.ShellQuote(want)
}

// pluginSignInRefused is the refusal of a plugin-created login for a call
// with --user-id whose sign-in was made as another user, or whose creates
// named no owner at all: nothing is stored, and the caller revokes what
// the login created.
func (u userCheck) pluginSignInRefused(owner string) *clierr.Error {
	if owner == "" {
		return withMarker(clierr.New(clierr.CodeAuth, "the tokens the sign-in created named no owner; the sign-in cannot be checked against "+u.checkedAgainst()+"; nothing was stored"), errNoFixInKubeconfig)
	}
	msg := "the sign-in was made as Rancher user " + shownUserID(owner) + ", and " + u.userNamedBy(u.want()) + "; nothing was stored; " + u.signInAs(u.want())
	return withMarker(clierr.New(clierr.CodeAuth, msg), errFixInKubeconfig)
}

// pluginAuthConfigRefused is the refusal of a plugin-created login for a call
// with an auth config whose sign-in was made through another one, or whose
// creates named none at all: nothing is stored, and the caller revokes what
// the login created. named is the auth config the creates named, "" for
// none.
func (u userCheck) pluginAuthConfigRefused(named string) *clierr.Error {
	if named == "" {
		return withMarker(clierr.New(clierr.CodeAuth, "the tokens the sign-in created named no auth config; they cannot be checked against "+u.authConfigChecked()+"; nothing was stored"), errNoFixInKubeconfig)
	}
	return withMarker(clierr.New(clierr.CodeAuth, "the sign-in was made through auth config "+shownAuthConfig(named)+", not "+clierr.ShellQuote(u.wantAuthConfig())+
		u.authConfigSource()+"; nothing was stored; "+u.signInPageChoice()), errFixInKubeconfig)
}
