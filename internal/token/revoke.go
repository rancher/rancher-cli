package token

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/client/tlstrust"
	"github.com/rancher/rancher-cli/internal/config"
)

// V3TokensPath is the management.cattle.io/v3 Token path through the
// Rancher proxy on the local cluster; the group is an aggregated API, never
// served at the server root.
const V3TokensPath = "/k8s/clusters/local/apis/management.cattle.io/v3/tokens"

// cleanupTimeout bounds every revoke so cleanup can never hang a login.
const cleanupTimeout = 10 * time.Second

// cleanupContext derives the context every revoke runs on: detached from
// the operation's cancellation, so the cancellation that triggers cleanup
// cannot kill the revoke request, and bounded.
func cleanupContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), cleanupTimeout)
}

// LogoutPath is Rancher's logout endpoint: POST deletes the token the
// request's bearer names, never any other.
const LogoutPath = "/v1/logout"

// revokeToken deletes one token by kind and name with bearer as the
// Authorization bearer. 404 is alreadyGone: the goal state holds. A DELETE
// that was sent whole and got no response, or a response that leaves open
// whether the server deleted the token (mayHaveApplied), is unknown; one that
// was not sent, and every other response, is failed, except after a logout
// whose result is unknown (below). A status that arrived
// decides even when its body could not be read.
//
// A v3 token whose own bearer this is goes through the logout endpoint
// first. Logout deletes the bearer's token and nothing else, so the local
// check must pass before any request: sending it with another token's
// bearer would delete that token instead. Any logout response other than
// 200 or 204 (the cluster-scoped token is refused there, a provider set to
// forced single logout fails it) is followed by the proxy DELETE with the
// same ref and bearer, whose response decides the outcome. After a logout
// whose result is unknown (LogoutUnknown), a 401 to the DELETE is unknown
// too: the logout may have deleted the token, and a 401 does not say whether
// it was deleted, expired or disabled. A DELETE that was not sent after such
// a logout is unknown for the same reason.
func revokeToken(ctx context.Context, client *http.Client, base string, ref TokenRef, bearer string) RevokeOutcome {
	out := RevokeOutcome{Ref: &ref}
	logout := ""
	if deletesWithOwnBearer(ref, bearer) {
		status, body, sent, err := postLogout(ctx, client, base, bearer)
		out.LogoutStatus = status
		if status == http.StatusOK || status == http.StatusNoContent {
			out.Status, out.Result = status, ResultRevoked
			return out
		}
		out.LogoutUnknown = sent && (status == 0 || mayHaveApplied(http.MethodPost, status, body))
		logout = strconv.Itoa(status)
		if err != nil && status == 0 {
			logout = revokeErrorText(err)
		}
	}
	end := func(result RevokeResult, detail string) RevokeOutcome {
		out.Result, out.Error = result, detail
		if logout != "" {
			out.Error = "logout " + logout + "; delete " + detail
		}
		return out
	}
	path := base + V3TokensPath + "/" + ref.Name
	if ref.Kind == TokenKindExt {
		path = base + ExtTokensPath + "/" + ref.Name
	}
	// written reports whether the DELETE was sent whole: a lost response
	// after that may follow a delete the server applied.
	ctx, written := httpx.TraceWrite(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, path, nil)
	if err != nil {
		// A request that cannot be built is a DELETE that was not sent: after a
		// logout whose result is unknown it leaves the result open, as below.
		if out.LogoutUnknown {
			return end(ResultUnknown, err.Error())
		}
		return end(ResultFailed, err.Error())
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, body, err := httpx.Do(client, req)
	out.Sent = written(err)
	if resp == nil {
		out.TLSError = tlstrust.TypedError(err)
		// A DELETE that was not sent after a logout whose result is unknown
		// leaves the result open: the logout may have deleted the token, as
		// for a 401 below.
		if out.Sent || out.LogoutUnknown {
			return end(ResultUnknown, revokeErrorText(err))
		}
		return end(ResultFailed, revokeErrorText(err))
	}
	out.Status = resp.StatusCode
	switch resp.StatusCode {
	case http.StatusOK, http.StatusNoContent:
		out.Result = ResultRevoked
	case http.StatusNotFound:
		out.Result = ResultAlreadyGone
	default:
		detail := fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
		// After a logout whose result is unknown, only a 401 leaves the result
		// open: the bearer no longer authenticates, and the logout may have
		// deleted the token. A 403, or any other 4xx but 404, shows that
		// Rancher authenticated the token's own bearer: the token still exists,
		// and the result is failed.
		if mayHaveApplied(req.Method, resp.StatusCode, body) || (out.LogoutUnknown && resp.StatusCode == http.StatusUnauthorized) {
			return end(ResultUnknown, detail)
		}
		return end(ResultFailed, detail)
	}
	return out
}

// revokeErrorText is the text a failed revoke request records, in the
// outcome's error and in the stamp a retired token's entry keeps. A
// certificate failure reaches here as the classified error inside the
// request's url.Error; the text is rebuilt as that url.Error around the
// transport error, which is what an unclassified client produces, so the
// recorded text does not depend on which client sent the request.
func revokeErrorText(err error) string {
	ce := tlstrust.TypedError(err)
	ue, ok := errors.AsType[*url.Error](err)
	if ce == nil || !ok || ce.Unwrap() == nil {
		return err.Error()
	}
	return (&url.Error{Op: ue.Op, URL: ue.URL, Err: ce.Unwrap()}).Error()
}

// shownRevokeError is the error text of a failed revoke as a record or a
// warning keeps it. The text of a revoke with a logout is "logout <response>;
// delete <response>", and each response is cut on its own: one that fails
// config.RecordableServerText is shown as config.ShownServerText shows it,
// one that passes is kept whole. A failed certificate check lists the DNS
// names the server's certificate has, which the server chooses.
func shownRevokeError(text string) string {
	cut := func(response string) string {
		if config.RecordableServerText(response) {
			return response
		}
		return config.ShownServerText(response)
	}
	if rest, ok := strings.CutPrefix(text, "logout "); ok {
		if logout, del, ok := strings.Cut(rest, "; delete "); ok {
			return "logout " + cut(logout) + "; delete " + cut(del)
		}
	}
	return cut(text)
}

// lastAttemptOf is the outcome a superseded token's record keeps as its last
// attempt, with the error text as shownRevokeError shows it.
func lastAttemptOf(result RevokeResult, text string) RevokeOutcome {
	return RevokeOutcome{Result: result, Error: shownRevokeError(text)}
}

// deletesWithOwnBearer reports whether bearer is the v3 token ref's own
// bearer, the only case the logout endpoint may be used for.
func deletesWithOwnBearer(ref TokenRef, bearer string) bool {
	return ref.Kind == TokenKindV3 && v3NameRE.MatchString(ref.Name) && usableBearer(TokenKindV3, ref.Name, bearer)
}

// postLogout sends one logout request with bearer, no query string and no
// body: a query asking for logout of every session would end the account's
// sessions at the identity provider. It returns the status of the response,
// 0 when none arrived, the body of the response, and whether the request was
// sent whole (httpx.TraceWrite). A response whose body cannot be read still
// carries its status.
func postLogout(ctx context.Context, client *http.Client, base, bearer string) (status int, body []byte, sent bool, err error) {
	ctx, written := httpx.TraceWrite(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+LogoutPath, nil)
	if err != nil {
		return 0, nil, false, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	resp, body, err := httpx.Do(client, req)
	if resp != nil {
		return resp.StatusCode, body, written(err), err
	}
	return 0, nil, written(err), err
}

// LoginCredential is a token ready to be stored, with everything the
// operation learned while creating it and the cleanup capability that
// ownership implies.
type LoginCredential struct {
	Token      string
	ExpiresAt  string
	Provenance Provenance
	// Marker is the operation marker embedded in every token this
	// operation created; empty for a userSupplied credential.
	Marker string
	// UserID is the token's owner as the create response reported it; empty
	// when no response carried one (a SAML legacy credential, or a 2.14+
	// login body).
	UserID string
	// AuthConfig is the auth config the token was made through, as the
	// create response's principal named it; empty when it named none (a
	// pasted token, a login without ext tokens, a v3 token).
	AuthConfig string
	// LoginName is the user's login name as the create response's principal
	// reported it; empty when it reported none. The plugin login does not
	// record it.
	LoginName string
	// Ref identifies the transferred token for revocation; nil when the
	// token is user-supplied or unidentified.
	Ref *TokenRef
	// SessionTokenCleanup is S's fate on the derived path (revoked,
	// alreadyGone, failed, or unknown); zero-valued for legacySession (S is
	// the credential) and userSupplied.
	SessionTokenCleanup RevokeOutcome
	// SessionTokenUnmarked is true when S carries no marker (the SAML
	// authtokens flow cannot set a description).
	SessionTokenUnmarked bool
	// SessionTokenSearch carries the SAML handoff facts when S is unmarked.
	SessionTokenSearch *SAMLHandoff
	// SessionCreatedAt and DerivedCreatedAt are the client timestamps taken
	// before each create request, kept so a failure after acquisition can
	// still report when each token was created.
	SessionCreatedAt string
	DerivedCreatedAt string
	// SessionExpiresAt is when S expires, as the create response reported
	// it; empty when it reported none.
	SessionExpiresAt string

	parent context.Context
	client *http.Client
	base   string
}

// UserSupplied wraps a pasted or piped token: no marker, no revoke.
func UserSupplied(token string) LoginCredential {
	return LoginCredential{Token: token, Provenance: ProvenanceUserSupplied}
}

// Revoke best-effort deletes the transferred token on the server using the
// token itself as the bearer. It derives its own detached, bounded context
// so a caller cannot hand it the cancelled operation context. userSupplied
// → notApplicable; no Ref → notAttempted.
func (c LoginCredential) Revoke() RevokeOutcome {
	if c.Provenance == ProvenanceUserSupplied {
		return RevokeOutcome{Result: ResultNotApplicable}
	}
	if c.Ref == nil {
		return RevokeOutcome{Result: ResultNotAttempted}
	}
	parent := c.parent
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := cleanupContext(parent)
	defer cancel()
	return revokeToken(ctx, c.client, c.base, *c.Ref, c.Token)
}

// RevokeCreated deletes a token this credential created, with the
// credential as bearer: the cluster token the plugin login proved itself
// with, or a superseded token of the same owner. Like Revoke it detaches
// from the caller's cancellation and runs under the cleanup bound. A
// caller deadline that has NOT yet passed shortens the bound (the
// retirement pass hands in what remains of its budget); a deadline that
// has already passed is the very cancellation that triggered cleanup and
// must not cancel the cleanup too, so it is ignored and the full cleanup
// bound applies. The retirement pass checks its deadline against the
// clock before each call; a deadline that passes between that check and
// this read costs one cleanup bound, a window of microseconds.
func (c LoginCredential) RevokeCreated(ctx context.Context, ref TokenRef) RevokeOutcome {
	if c.Provenance == ProvenanceUserSupplied {
		return RevokeOutcome{Ref: &ref, Result: ResultNotApplicable}
	}
	bound := cleanupTimeout
	if dl, ok := ctx.Deadline(); ok {
		if remaining := time.Until(dl); remaining > 0 && remaining < bound {
			bound = remaining
		}
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bound)
	defer cancel()
	return revokeToken(rctx, c.client, c.base, ref, c.Token)
}

// SAMLHandoff is recorded immediately before the SAML browser URL is
// shown. PollEndedAt is when the CLI stopped waiting and bounds nothing:
// the browser sign-in can still complete afterwards. RequestExpiresAt
// is set only when the server declares an expiry for the deposited auth
// token and is the only value that bounds creation from above.
type SAMLHandoff struct {
	Provider         string
	HandoffAt        string
	PollEndedAt      string
	RequestID        string
	RequestExpiresAt string
}
