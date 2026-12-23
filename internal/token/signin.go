package token

import (
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/rancher/rancher-cli/internal/client/tlstrust"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine/steve"
)

// signInAgain is the way to sign in again after a failed sign-in of the exec
// plugin with token reuse off: the kubectl command that runs the plugin,
// named in prose because the plugin's entry has no command of its own.
const signInAgain = "run the kubectl command again"

// signInRefusal is a failed cluster lookup or cluster token create with how
// the person should go on: retry is the recovery text, "" for signInAgain.
type signInRefusal struct {
	err   error
	retry string
	// tokenPermission is set when Rancher refused the user the permission to
	// create tokens: the recovery names the user's missing role, so it needs
	// the user's id, which only the caller of recovery knows.
	tokenPermission bool
	// ext is true when the refused create was of an ext token.
	ext bool
}

// recovery is the way on after the leftover tokens, "" for signInAgain. userID
// is the user the sign-in is for, "" when unknown.
func (r signInRefusal) recovery(userID string) string {
	if r.tokenPermission {
		return noTokenPermissionText(userID, r.ext) + "; " + signInAgain
	}
	return r.retry
}

const (
	// correctCluster is the remedy when the cluster that the `exec` block
	// names does not exist or is not among the clusters the user can read:
	// signing in again would name the same cluster.
	correctCluster = "you can correct --cluster in the `exec` block of your kubeconfig"
	// grantCluster is the remedy after Rancher refuses the user access to the
	// cluster.
	grantCluster = "an administrator can grant you access to cluster %s, or " + correctCluster
	// checkCluster is the remedy when Rancher's proxy answers that it has no
	// cluster for a token: a new token gets the same answer.
	checkCluster = "check that the cluster exists and that you can access it"
)

// reimportedClusterRemedy is what an error adds for a cluster id that Rancher
// does not know or does not let the user read. A cluster that was deleted and
// imported again has a new id. The kubeconfig has the old id in the server URL as
// well as in the `exec` block. Correcting --cluster alone does not help, and the
// whole file has to be replaced. A user with no profile cannot run the command
// and downloads the file: that step is a clause of its own, which stays when the
// command is left out. The new id and a profile that can read the cluster are
// unknown here, and the command has a placeholder for each.
func reimportedClusterRemedy() string {
	return clierr.Text("if the cluster was deleted and imported again, it has a new id: download its kubeconfig from Rancher again; or write it from a profile",
		clierr.Lead(" with: "), kubeconfigRemedy("", ""))
}

// missingClusterCreateError adds the remedies for a cluster that does not exist
// to err, the failure of a token create for cluster, when Rancher answered 400.
// A create answers 400 for a cluster that does not exist, and the lookup before
// the create can still find that cluster. Any other failure is returned as it is.
func missingClusterCreateError(err error, cluster string) error {
	status, _ := clierr.HTTPStatus(err)
	if cluster == "" || status != http.StatusBadRequest {
		return err
	}
	ce := clierr.From(err)
	return ce.WithMessage(ce.Message + "; " + correctCluster + "; " + reimportedClusterRemedy()).WithCause(errors.Join(err, errFixInKubeconfig))
}

// clusterTokenNoun is what a message calls the token the sign-in creates: a
// cluster token when it is scoped to a cluster, else a token for Rancher
// itself.
func clusterTokenNoun(scoped bool) string {
	if scoped {
		return "cluster token"
	}
	return "token"
}

// signInTokenError words a rejection of the token this sign-in just created
// (the lookup, or the Norman create), scoped to a cluster or not. The
// sign-in keeps no login and token reuse plays no part in it, so the text
// names neither.
func signInTokenError(err error, scoped bool) error {
	switch {
	case errors.Is(err, errCredentialUnauthorized):
		return withMarker(clierr.New(clierr.CodeAuth, "the server rejected the token this sign-in just created: "+clierr.From(err).Message).WithCause(err), errNoFixInKubeconfig)
	case errors.Is(err, errCredentialForbidden):
		return withMarker(clierr.New(clierr.CodeRBAC, "the token this sign-in just created cannot create tokens: "+clierr.From(err).Message).WithCause(err), errNoFixInKubeconfig)
	case errors.Is(err, errServerTooOldForReuse):
		return withMarker(clierr.New(clierr.CodeGeneric, "this Rancher serves neither ext.cattle.io nor a v3 token create; the sign-in cannot create a "+clusterTokenNoun(scoped)).WithCause(err), errNoFixInKubeconfig)
	}
	return err
}

// lookupRefusal returns the refusal for a failure of the cluster lookup. A
// cluster that is not among the clusters the user can read returns the
// lookup's NOT_FOUND error, which lists them, with a remedy that says to
// correct --cluster. When Rancher refuses (HTTP 403) the get of the cluster by
// its id, the error is returned unchanged, with a remedy that says who can
// grant the access. A 403 on the clusters collection and every other failure
// get no remedy.
func lookupRefusal(err error) signInRefusal {
	if clierr.AsNotFound(err) != nil {
		return signInRefusal{err: err, retry: correctCluster}
	}
	if id, ok := steve.RefusedClusterID(err); ok {
		return signInRefusal{err: err, retry: fmt.Sprintf(grantCluster, clierr.ShellQuote(id))}
	}
	return signInRefusal{err: signInTokenError(err, true)}
}

// createRefusal words a failure of the cluster token create for cluster, or,
// with no cluster, of the create of a token for Rancher itself. A create
// answers 400 for a cluster that does not exist and 403 for one the user may
// not access: Rancher's own refusal, which signing in again repeats, so the
// recovery says who can change it. The status decides; the Norman create
// keeps the token wording in its message.
func createRefusal(err error, cluster string, ext bool) signInRefusal {
	if cluster == "" {
		return unscopedCreateRefusal(err, ext)
	}
	quoted := clierr.ShellQuote(cluster)
	status, _ := clierr.HTTPStatus(err)
	if ext {
		text := "Rancher refused to create a token for cluster " + quoted + " for this user: " + rancherMessage(err)
		switch status {
		case http.StatusForbidden:
			return signInRefusal{err: withMarker(clierr.New(clierr.CodeRBAC, text).WithCause(err), errNoFixInKubeconfig), retry: fmt.Sprintf(grantCluster, quoted)}
		case http.StatusBadRequest:
			return signInRefusal{err: withMarker(clierr.New(clierr.From(err).Code, text).WithCause(err), errNoFixInKubeconfig), retry: correctCluster + "; " + reimportedClusterRemedy()}
		}
	}
	switch {
	case errors.Is(err, errServerTooOldForReuse):
		return signInRefusal{err: signInTokenError(err, true), retry: "this command needs Rancher " + config.MinRancherVersion + " or later"}
	case status == http.StatusForbidden:
		return signInRefusal{err: signInTokenError(err, true), retry: fmt.Sprintf(grantCluster, quoted)}
	case status == http.StatusBadRequest:
		return signInRefusal{err: signInTokenError(err, true), retry: correctCluster + "; " + reimportedClusterRemedy()}
	}
	return signInRefusal{err: signInTokenError(err, true)}
}

// unscopedCreateRefusal is createRefusal for a token for Rancher itself: no
// cluster is named, so no recovery names one. A 403 is the user's missing
// permission to create tokens, which an administrator grants.
func unscopedCreateRefusal(err error, ext bool) signInRefusal {
	status, _ := clierr.HTTPStatus(err)
	if ext {
		text := "Rancher refused to create a token for this user: " + rancherMessage(err)
		switch status {
		case http.StatusForbidden:
			return signInRefusal{err: withMarker(clierr.New(clierr.CodeRBAC, text).WithCause(err), errNoFixInKubeconfig), tokenPermission: true, ext: true}
		case http.StatusBadRequest:
			return signInRefusal{err: withMarker(clierr.New(clierr.From(err).Code, text).WithCause(err), errNoFixInKubeconfig)}
		}
	}
	switch {
	case errors.Is(err, errServerTooOldForReuse):
		return signInRefusal{err: signInTokenError(err, false), retry: "this command needs Rancher " + config.MinRancherVersion + " or later"}
	case status == http.StatusForbidden:
		return signInRefusal{err: signInTokenError(err, false), tokenPermission: true}
	}
	return signInRefusal{err: signInTokenError(err, false)}
}

// extCreateVerb leads the text of a failed ext create (CreateDerivedToken).
const extCreateVerb = "creating derived token"

// rancherMessage is the message Rancher answered a refused create with: the
// error's text without the words the CLI put before it (the create's verb, or
// the forbidden-credential sentence).
func rancherMessage(err error) string {
	msg := clierr.From(err).Message
	for _, lead := range []string{extCreateVerb + ": ", errCredentialForbidden.Error() + ": "} {
		msg = strings.TrimPrefix(msg, lead)
	}
	return msg
}

// failSignInAcquire reports a login that failed with a token the CLI may
// have created: the login token's fate is the one acquisition recorded. A
// login that failed before it created or attempted one returns its own error.
func failSignInAcquire(ae *AcquireError) error {
	login := FateOf(ae.SessionTokenOutcome, ae.SessionTokenKind, ae.SessionTokenRef, !ae.SessionTokenUnmarked,
		ae.SessionCreatedAt, ae.SessionExpiresAt, ae.SessionTokenCleanup, ae.SessionTokenSearch)
	if login == nil {
		// The login failed before it reached the server (a provider that
		// cannot be chosen, a sign-in refused for want of a terminal): no
		// token exists, so the error is returned as it is.
		return ae.Err
	}
	return failSignIn(ae.Err, clierr.StageAuthentication, ae.Marker, login, nil, "", "", "")
}

// failSignIn is the error of a failed sign-in for a cluster token: the
// primary failure, the stage, and the fate of both tokens, the one shape
// the plugin's sign-in with token reuse on returns. Either fate may be nil.
// userID is the user the cluster token belongs to, "" when unknown. retry
// is the way on after the leftover tokens, "" for signInAgain; the recovery
// is never empty. clusterName is the cluster the token is scoped to, "" for
// a token for Rancher itself, which the recovery calls a token.
func failSignIn(primary error, stage clierr.LoginStage, marker string, login, cluster *clierr.TokenFate, userID, retry, clusterName string) *clierr.Error {
	ce, pf := primaryOf(primary)
	login, cluster = shownFate(login), shownFate(cluster)
	d := clierr.LoginFailureDetails{Primary: pf, Stage: stage, OperationMarker: marker,
		SessionToken: login, ClusterToken: cluster, Recovery: signInRecovery(login, cluster, marker, userID, retry, clusterName)}
	return compose(ce, d)
}

// withSignInFate adds the login token's fate to an error raised after the
// login token was deleted (an owner mismatch, a cancelled wait, an expiry
// that cannot be read). The cluster token's fate is the one the error
// already carries as directWaitDetails. The warnings collected so far ride
// the returned error.
func (si clusterSignIn) withSignInFate(err error, warnings []string) error {
	ce, ok := errors.AsType[*clierr.Error](err)
	if !ok {
		ce = clierr.From(err)
	}
	var cluster *clierr.TokenFate
	if d, ok := ce.Details.(directWaitDetails); ok && d.Fate != nil {
		// A copy: the details of the other producers keep their fate as it
		// is. The wait's fate omits the expiry the create reported, which
		// the recovery text states.
		c := *d.Fate
		c.ExpiresAt = si.Cluster.ExpiresAt
		cluster = &c
	}
	// The fate travels as clusterToken beside the login token's, so the
	// copy of the primary error carries no details of its own, except the
	// certificate facts of a certificate failure the error was raised for.
	primary := ce.WithMessage(ce.Message)
	primary.Details = nil
	if tls := tlstrust.TypedError(ce.Unwrap()); tls != nil {
		if details, ok := tls.Details.(tlstrust.Details); ok {
			primary.Details = details
		}
	}
	return failSignIn(primary, clierr.StageClusterToken, si.Marker, si.Login, cluster, si.Cluster.UserID, "", si.Cluster.ClusterName).WithWarnings(warnings...)
}

// warning is the warning for a login token that could not be deleted, empty
// when it was deleted.
func (si clusterSignIn) warning() string {
	text, _ := LoginTokenWarning(si.Login, func(f clierr.TokenFate) string {
		return signInLeftover(f, si.Cluster.UserID, si.Marker)
	})
	return text
}

// signInRecovery is the recovery text of a failed sign-in: how each token it
// could not delete ends, then retry, or signInAgain when retry is empty.
func signInRecovery(login, cluster *clierr.TokenFate, marker, userID, retry, clusterName string) string {
	if retry == "" {
		retry = signInAgain
	}
	var parts []string
	for _, t := range []struct {
		noun string
		f    *clierr.TokenFate
	}{{login.LoginTokenNoun(), login}, {clusterTokenNoun(clusterName != ""), cluster}} {
		if cleanFate(t.f) {
			continue
		}
		text := signInLeftover(*t.f, userID, marker)
		if text == "" {
			continue
		}
		subject := "the " + t.noun
		if t.f.Ref != nil {
			subject += " " + t.f.Ref.String()
		}
		parts = append(parts, subject+": "+text)
	}
	if len(parts) == 0 {
		return retry
	}
	return clierr.NoteOnce(strings.Join(parts, "; ") + "; " + retry)
}

// signInWho is who acts on a token left behind, and how that person's
// directory is named: the cluster token's owner when known.
func signInWho(userID string) (who, as string) {
	if userID == "" {
		return "the user who signed in", "that user"
	}
	user := "user " + shownUserID(userID)
	return user, user
}

// signInLeftover says how a token the exec plugin's sign-in could not delete
// ends, for the person who can act on it. A command is named only with who
// runs it, so it is valid as written for that person: a v3 token is an
// administrator's to delete, an ext token its owner's, from a directory
// signed in as that owner. userID is the owner as the cluster token's create
// named it; "" when unknown. marker finds a token whose name is unknown. A
// name or an expiry that fails config.RecordableServerText is not shown whole:
// the token is found in the list by the start of its name, and the expiry is
// left out.
func signInLeftover(f clierr.TokenFate, userID, marker string) string {
	who, as := signInWho(userID)
	if !config.RecordableServerText(f.ExpiresAt) {
		f.ExpiresAt = ""
	}
	find := ""
	switch {
	case f.Ref != nil && !config.RecordableServerText(f.Ref.Name):
		find = "delete the one named " + config.ShownServerText(f.Ref.Name)
	case f.Ref == nil && f.Marked:
		find = fmt.Sprintf("delete the one whose description carries %q", "[op:"+marker+"]")
	}
	switch {
	case find == "" && f.Ref != nil && f.Ref.Kind == clierr.TokenKindV3:
		return v3AdminRemedy(*f.Ref, f.ExpiresAt)
	case find == "" && f.Ref != nil:
		expires := ""
		if f.ExpiresAt != "" {
			expires = "; or it expires at " + f.ExpiresAt
		}
		return clierr.ReadAndPreviewText(who+" can read it from a directory signed in as "+as, clierr.ReadRun, *f.Ref, f.ExpiresAt, "") + expires
	case find != "":
		var lists []string
		if f.Kind != clierr.TokenKindV3 {
			lists = append(lists, clierr.Text(who+" can list tokens from a directory signed in as "+as, clierr.Lead("; list them with: "), clierr.NewCommand("get tokens"), "; then "+find))
		}
		if f.Kind != clierr.TokenKindExt {
			lists = append(lists, clierr.Text("an administrator can list tokens", clierr.Lead(" with: "), clierr.NewCommand("get management-tokens"), "; then "+find))
		}
		return strings.Join(lists, "; ")
	case f.Search != nil:
		window := "at or after " + f.Search.HandoffAt
		if f.Search.RequestExpiresAt != "" {
			window += " and not after " + f.Search.RequestExpiresAt
		}
		return clierr.Text(fmt.Sprintf("a kubeconfig token may have been created through %s %s; the CLI stopped waiting at %s, "+
			"but the browser sign-in can still complete after that, and the token may be newer; "+
			"these facts narrow the candidates but cannot identify one token; "+
			"an administrator can inspect them",
			f.Search.AuthProvider, window, f.Search.PollEndedAt),
			clierr.Lead(" with: "), clierr.NewCommand("get management-tokens").FlagText(" -o json"),
			"; the user who signed in can find them in the UI under Account & API Keys")
	}
	return ""
}

// signInRevokedClause says what became of the cluster token the sign-in
// created and then refused to hand kubectl: revoked, or how it ends.
// leftover is signInLeftover for that token.
func signInRevokedClause(subject string, ref *TokenRef, out RevokeOutcome, leftover string) string {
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
		words = ": the result of its revoke is unknown"
	}
	return subject + words + cause + "; " + leftover
}

// SessionTokenFate is the fate of the transient session token a login
// created and deleted: what became of it and, when the delete failed, what
// is left. nil when the login created none.
func SessionTokenFate(cred LoginCredential) *clierr.TokenFate {
	return FateOf(clierr.CreateKnown, "", cred.SessionTokenCleanup.Ref, !cred.SessionTokenUnmarked,
		cred.SessionCreatedAt, cred.SessionExpiresAt, cred.SessionTokenCleanup, cred.SessionTokenSearch)
}

// ShownFate is f as a message or a result reports it, whatever the token's
// name, expiry or revoke error: see shownFate.
func ShownFate(f *clierr.TokenFate) *clierr.TokenFate { return shownFate(f) }

// LoginTokenWarning is the warning for the token a login created and could
// not delete, which outlives the login that succeeded: the token, why the
// delete failed or why its result is unknown, and the text recovery returns,
// how it ends. The token is named as f says (LoginTokenNoun). It reports
// false for a fate with no token, or with a delete that did not fail and
// whose result is known. A name, an expiry or a revoke error that config.yaml
// could not record is shown as shownFate shows it: the name cut with its
// length, and recovery gets the fate as shown.
func LoginTokenWarning(f *clierr.TokenFate, recovery func(clierr.TokenFate) string) (string, bool) {
	if f == nil || f.Ref == nil || f.Cleanup == nil || (f.Cleanup.Result != clierr.ResultFailed && f.Cleanup.Result != clierr.ResultUnknown) {
		return "", false
	}
	shown := shownFate(f)
	name := f.Ref.String()
	if !config.RecordableServerText(f.Ref.Name) {
		name = string(f.Ref.Kind) + "/" + config.ShownServerText(f.Ref.Name)
	}
	words := " could not be revoked"
	if f.Cleanup.Result == clierr.ResultUnknown {
		words = ": the result of its revoke is unknown"
	}
	return fmt.Sprintf("the transient %s %s created by this login%s (%s); %s",
		f.LoginTokenNoun(), name, words, shown.Cleanup.Error, recovery(*shown)), true
}
