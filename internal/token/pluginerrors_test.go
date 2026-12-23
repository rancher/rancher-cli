package token

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// pluginErrorRow is one row of the closed allowlist of refusals that no change
// inside kubectl or the kubeconfig answers (class ClassNoFixInKubeconfig): the
// code, the cause the row covers and why no such change exists. The match is
// on the cause: an error of the code is covered only when its causes hold what
// the match looks for, so an error of the code that nothing marked is not.
type pluginErrorRow struct {
	code   string
	cause  string
	reason string
	match  func(err error) bool
}

func hasMarker(marker error) func(error) bool {
	return func(err error) bool { return errors.Is(err, marker) }
}

// plainErrorRow is one row of the closed allowlist of errors that hold no
// *clierr.Error and leave a plugin command as they are, to reach kubectl as
// GENERIC with their own text: the cause the row covers by type or marker, and
// why no change inside kubectl or the kubeconfig answers it.
type plainErrorRow struct {
	cause  string
	reason string
	match  func(err error) bool
}

var plainErrorRows = []plainErrorRow{
	{"a cancelled or expired context", "the call was stopped; nothing in the exec block answers it",
		func(err error) bool {
			return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
		}},
	{"a network failure (a *url.Error or a net.Error)", "the network or the server did not answer; the exec block does not name the cause", stoppedOrUnreachable},
	{"a failure of a layer below the plugin or of the sign-in flow, marked where the plugin received it",
		"the credential store, a credential helper, the config file or the identity provider failed; the exec block does not name the cause", hasMarker(errNoFixInKubeconfig)},
	{"a failure of a value the exec block supplies, marked where the plugin raised it",
		"the text says which value to correct in the exec block", hasMarker(errFixInKubeconfig)},
}

// unsupportedOrMarked covers an error whose cause is the typed refusal of an
// auth config this CLI cannot sign in with, or one marked as no change inside
// kubectl or the kubeconfig answering it.
func unsupportedOrMarked(err error) bool {
	_, ok := errors.AsType[*unsupportedConfigRefused](err)
	return ok || errors.Is(err, errNoFixInKubeconfig)
}

// stoppedUnknownCreate matches an error that sets OutcomeUnknown and whose
// cause is a cancelled or expired context.
func stoppedUnknownCreate(err error) bool {
	ce, ok := errors.AsType[*clierr.Error](err)
	return ok && ce.OutcomeUnknown && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded))
}

var pluginErrorRows = []pluginErrorRow{
	{clierr.CodeAuth, "a sign-in or a login the server refused, an empty token, a wait for a browser that timed out, an answer that names no owner or auth config, a cached token the server refused, or a stored login the server refused when the plugin checked it as the new token",
		"the server's answer decides; nothing in the exec block or kubectl changes it", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeGeneric, "a request or a response that failed, a server with no auth config this CLI can sign in with, a cluster that cannot be resolved, or a config.yaml that could not be read",
		"the server, the network or the response failed; the exec block does not name the cause", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeGeneric, "a sign-in or token create whose result is unknown, stopped by a cancelled or expired context",
		"the call was stopped; nothing in the exec block or kubectl changes that", stoppedUnknownCreate},
	{clierr.CodeRBAC, "the login cannot create tokens", "the permission is Rancher's to grant, not the exec block's", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeTLSTrust, "a certificate the CLI does not trust", "the message names the CA to pass to the server entry or the exec block; the choice of CA is not a kubectl change", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeNotFound, "the server answered not found", "the object is on the server; nothing in the exec block names another", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeConflict, "the exec block names an entry whose URL cannot be used, the config file changed under the call, the binding stamp file does not match config.yaml, the directory declares another credential store, another run is requesting a new token for the entry, or the cached token changed while it was checked or while a new one was requested",
		"no argument of the exec block answers it; the message says to repair the entry, to log in again or to run the call again", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeLockTimeout, "another process holds the credential store or the plugin login", "run the call again; no argument changes it", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeCredentialReplaced, "another process replaced the credential this call was using", "run the call again; no argument changes it", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeCredentialTransitionIncomplete, "a credential store change is unfinished", "the change is finished with a rancher command, not by the exec block", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeCredentialStoreUnavailable, "the store cannot hold the plugin login", "the store is the operator's to repair", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeLoginIncomplete, "a login that ended before it was stored", "the login is repeated; no argument changes it", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeCapabilityUnsupported, "an auth config this CLI cannot sign in with, or a Rancher too old for token reuse",
		"a terminal does not make the auth config usable and the server's version is not the exec block's", unsupportedOrMarked},
	{clierr.CodeValidation, "the plugin cannot name its login entry for this server (a name too long, or a host the name cannot hold), or the CA file a server entry saves cannot be read, or the profiles at the server hold different CAs, or a config.yaml whose `version` is present and is not an integer, that has a name under the key of the other kind (`profiles`, `pluginLogins`), or that still has `servers` or `currentServer`, or a credentials.yaml whose `version` is not an integer or that has a name under the key of the other kind, or the server returned, in a sign-in by the exec plugin, a user id, auth config, token name or token expiry that config.yaml cannot record",
		"the entry's name is derived from the server's address; the CA path, the CAs of the profiles, the `version` line and the keys are in config.yaml or credentials.yaml; the exec block changes none of them, or of the values the server returns in a sign-in; turning token reuse off is a rancher command", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeAmbiguousSelection, "several plugin logins record one user", "choosing among them takes a rancher command; no argument of the exec block picks one", hasMarker(errNoFixInKubeconfig)},
	{clierr.CodeConfigVersion, "an identity record the plugin login reads before its sign-in (under the name it would write, of the plugin login it refreshes, or of another login on a credential store change) was written by another version",
		"the newer build is the remedy; no argument of the exec block changes it", identityRecordVersionRefusal},
}

// identityRecordVersionRefusal matches the CONFIG_VERSION refusal of an
// identity record only: the plugin never returns CONFIG_VERSION for a
// config.yaml of another version, which it ignores.
func identityRecordVersionRefusal(err error) bool {
	return errors.Is(err, errNoFixInKubeconfig) && config.IsIdentityRecordVersionError(err)
}

var (
	pluginErrorMu         sync.Mutex
	pluginErrorViolations []string
)

// errHookExempt marks an error a test builds on purpose to show what the hook
// refuses; the hook skips it.
var errHookExempt = errors.New("built by a test to show a refusal of the hook")

// unknownCreateVerdict is why an error with login failure details disagrees
// with them about an unknown create: a token fate whose create has an unknown
// result and an error that does not set OutcomeUnknown, or an error that sets
// it with no such fate. Any other details, or none, are not judged.
func unknownCreateVerdict(ce *clierr.Error) string {
	d, ok := ce.Details.(clierr.LoginFailureDetails)
	if !ok {
		return ""
	}
	unknown := false
	for _, f := range []*clierr.TokenFate{d.SessionToken, d.DerivedToken, d.ClusterToken} {
		if f != nil && f.Outcome == clierr.CreateUnknown {
			unknown = true
		}
	}
	switch {
	case unknown && !ce.OutcomeUnknown:
		return "a token create has an unknown result and the " + ce.Code + " error does not set outcomeUnknown"
	case !unknown && ce.OutcomeUnknown:
		return "the " + ce.Code + " error sets outcomeUnknown and no token create it reports is unknown"
	}
	return ""
}

// pluginErrorVerdict is why an error that left a plugin command is refused: it
// has no class, or its class is "none" and no row of the allowlist covers it,
// or it disagrees with its token fates about an unknown create. It is empty
// for an error with a class and, for class "none", a row.
func pluginErrorVerdict(err error) string {
	ce, ok := errors.AsType[*clierr.Error](err)
	if !ok {
		for _, row := range plainErrorRows {
			if row.match(err) {
				return ""
			}
		}
		return "the plain error matches no row of the allowlist by type or marker"
	}
	if why := unknownCreateVerdict(ce); why != "" {
		return why
	}
	switch ce.Class() {
	case clierr.ClassUnset:
		return "the " + ce.Code + " error has no class"
	case clierr.ClassNoFixInKubeconfig:
		for _, row := range pluginErrorRows {
			if row.code == ce.Code && row.match != nil && row.match(err) {
				return ""
			}
		}
		return "the " + ce.Code + " error is class none and no allowlist row covers it"
	}
	return ""
}

// judgePluginError is the test hook: it records the refusal of an error, and
// the test that ran the command, from the stack.
func judgePluginError(err error) {
	if errors.Is(err, errHookExempt) {
		return
	}
	why := pluginErrorVerdict(err)
	if why == "" {
		return
	}
	caller := "an unknown test"
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		f, more := frames.Next()
		if strings.Contains(f.Function, ".Test") {
			caller = f.Function
			break
		}
		if !more {
			break
		}
	}
	pluginErrorMu.Lock()
	defer pluginErrorMu.Unlock()
	pluginErrorViolations = append(pluginErrorViolations, fmt.Sprintf("%s: %s: %q", caller, why, err.Error()))
}

// failOnPluginErrorViolations fails the package for every error that left a
// plugin command with no class or no allowlist row.
func failOnPluginErrorViolations(code int, w io.Writer) int {
	pluginErrorMu.Lock()
	defer pluginErrorMu.Unlock()
	if len(pluginErrorViolations) == 0 {
		return code
	}
	_, _ = fmt.Fprintln(w, "errors that left auth get-token or token without a class or an allowlist row:")
	for _, v := range pluginErrorViolations {
		_, _ = fmt.Fprintln(w, "  "+v)
	}
	return 1
}

// TestEveryAllowlistRowOfThePluginErrorsHasItsReason asserts each row of the
// closed allowlists names a cause, a reason and a match on the cause, and a
// row for a *clierr.Error a code too.
func TestEveryAllowlistRowOfThePluginErrorsHasItsReason(t *testing.T) {
	t.Parallel()
	for _, row := range pluginErrorRows {
		assert.NotEmpty(t, row.code)
		assert.NotEmpty(t, row.cause, row.code)
		assert.NotEmpty(t, row.reason, row.code+": "+row.cause)
		assert.NotNil(t, row.match, "no row covers an error by its code alone: "+row.code+": "+row.cause)
	}
	for _, row := range plainErrorRows {
		assert.NotEmpty(t, row.cause)
		assert.NotEmpty(t, row.reason, row.cause)
		assert.NotNil(t, row.match, row.cause)
	}
}

// classedVerdict is the verdict of the hook for err as the check leaves it:
// the class chosen from the causes, then the allowlist.
func classedVerdict(err error) string {
	if ce, ok := errors.AsType[*clierr.Error](err); ok {
		_ = ce.WithClass(PluginErrorClass(err))
	}
	return pluginErrorVerdict(err)
}

// TestTheHookRefusesAnErrorWithNoClassAndNoRow asserts what the test hook
// judges: an *clierr.Error with no class and a class "none" error with no
// row are refused, and one with a class, or a class "none" and a row, is
// not. A plain error is covered only by a row of its type or marker.
func TestTheHookRefusesAnErrorWithNoClassAndNoRow(t *testing.T) {
	t.Parallel()
	noFix := func(code string) *clierr.Error { return withMarker(clierr.New(code, "x"), errNoFixInKubeconfig) }
	assert.NotEmpty(t, classedVerdict(clierr.New(clierr.CodeAuth, "x")))
	assert.NotEmpty(t, pluginErrorVerdict(clierr.New(clierr.CodeAuth, "x").WithClass(clierr.ClassNoFixInKubeconfig)),
		"a class none error whose causes hold nothing a row matches")
	assert.NotEmpty(t, classedVerdict(noFix(clierr.CodeInterrupted)), "a class none error of a code with no row")
	assert.Empty(t, classedVerdict(noFix(clierr.CodeAuth)))
	assert.Empty(t, classedVerdict(noFix(clierr.CodeConflict)))
	assert.Empty(t, classedVerdict(withMarker(clierr.New(clierr.CodeValidation, "x"), errFixInKubeconfig)))
	assert.Empty(t, classedVerdict(withMarker(clierr.New(clierr.CodeAuth, "x"), errAfterLogin)))
	stoppedUnknown := func(cause error) *clierr.Error {
		ce := clierr.New(clierr.CodeGeneric, "x").WithCause(cause)
		ce.OutcomeUnknown = true
		return ce
	}
	assert.Empty(t, classedVerdict(stoppedUnknown(context.Canceled)), "a stopped sign-in or create")
	assert.Empty(t, classedVerdict(stoppedUnknown(fmt.Errorf("while waiting: %w", context.DeadlineExceeded))))
	assert.NotEmpty(t, classedVerdict(clierr.New(clierr.CodeGeneric, "x").WithCause(context.Canceled)), "a stopped error that does not set outcomeUnknown")
	assert.NotEmpty(t, classedVerdict(clierr.New(clierr.CodeGeneric, "x").WithCause(fmt.Errorf("while waiting: %w", context.DeadlineExceeded))))
	assert.NotEmpty(t, classedVerdict(clierr.New(clierr.CodeGeneric, "x").WithCause(errors.New("another cause"))))

	assert.NotEmpty(t, pluginErrorVerdict(errors.New("plain")), "a plain error of no row's type or marker")
	assert.NotEmpty(t, pluginErrorVerdict(fmt.Errorf("a refusal of the sign-in flow: %w", io.ErrUnexpectedEOF)))
	assert.Empty(t, pluginErrorVerdict(context.Canceled))
	assert.Empty(t, pluginErrorVerdict(fmt.Errorf("while waiting: %w", context.DeadlineExceeded)))
	assert.Empty(t, pluginErrorVerdict(&url.Error{Op: "Get", URL: "https://r.example.com", Err: io.EOF}))
	assert.Empty(t, pluginErrorVerdict(flowErrorf("a failure of the sign-in flow: %w", io.EOF)))
	assert.Empty(t, pluginErrorVerdict(marked(errors.New("check the server URL"), errFixInKubeconfig)))
}

// TestTheHookJudgesAnErrorAgainstItsTokenFates asserts the verdict on an error
// with login failure details: a token fate whose create is unknown needs
// outcomeUnknown to be set; outcomeUnknown set needs such a fate; other details
// and no details are not judged.
func TestTheHookJudgesAnErrorAgainstItsTokenFates(t *testing.T) {
	t.Parallel()
	unknown := &clierr.TokenFate{Outcome: clierr.CreateUnknown}
	known := &clierr.TokenFate{Outcome: clierr.CreateKnown}
	build := func(d clierr.TextDetails, unknownCreate, retryable bool) *clierr.Error {
		ce := withMarker(clierr.New(clierr.CodeGeneric, "x"), errNoFixInKubeconfig)
		ce.Details = d
		ce.OutcomeUnknown = unknownCreate
		ce.Retryable = retryable
		return ce
	}
	for _, tc := range []struct {
		name string
		err  *clierr.Error
		want string
	}{
		{"an unknown session token and outcomeUnknown not set", build(clierr.LoginFailureDetails{SessionToken: unknown}, false, false), "does not set outcomeUnknown"},
		{"an unknown derived token and outcomeUnknown not set", build(clierr.LoginFailureDetails{DerivedToken: unknown}, false, false), "does not set outcomeUnknown"},
		{"an unknown cluster token and outcomeUnknown not set", build(clierr.LoginFailureDetails{SessionToken: known, ClusterToken: unknown}, false, false), "does not set outcomeUnknown"},
		{"outcomeUnknown set and no unknown token", build(clierr.LoginFailureDetails{SessionToken: known}, true, false), "no token create it reports is unknown"},
		{"outcomeUnknown set and no token fate", build(clierr.LoginFailureDetails{}, true, false), "no token create it reports is unknown"},
		{"an unknown token and outcomeUnknown set", build(clierr.LoginFailureDetails{ClusterToken: unknown}, true, false), ""},
		{"no unknown token and outcomeUnknown not set", build(clierr.LoginFailureDetails{SessionToken: known, DerivedToken: &clierr.TokenFate{Outcome: clierr.CreateNotCreated}}, false, true), ""},
		{"outcomeUnknown set and details of another type", build(clierr.PrimeRequiredDetails{}, true, false), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := classedVerdict(tc.err)
			if tc.want == "" {
				assert.Empty(t, got)
				return
			}
			assert.Contains(t, got, tc.want)
		})
	}
}

// TestTheHookRefusesAConfigFileVersionRefusalFromThePlugin asserts that the
// CONFIG_VERSION row covers the refusal of an identity record alone: the
// refusal of a config.yaml of another version, raised below the plugin and
// returned by it, is refused by the hook.
func TestTheHookRefusesAConfigFileVersionRefusalFromThePlugin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	assert.NotEmpty(t, classedVerdict(fromBelow(config.ErrConfigVersion(config.FilePath(dir), nil, config.ConfigVersion))))
	assert.NotEmpty(t, classedVerdict(fromBelow(config.ErrConfigVersion(config.FilePath(dir), new(int64(3)), config.ConfigVersion))))
}

// TestAnErrorHoldingNoCauseHasNoClassWhateverItsCode asserts that the class
// comes from the causes alone: an error of any code with no marker and no typed
// cause keeps no class and the hook refuses it, so a new refusal of a code that
// has a row is refused until it carries a cause.
func TestAnErrorHoldingNoCauseHasNoClassWhateverItsCode(t *testing.T) {
	t.Parallel()
	for _, code := range clierr.AllCodes() {
		ce := clierr.New(code, "a refusal added with no marker")
		assert.Equal(t, clierr.ClassUnset, PluginErrorClass(ce), code)
		assert.Contains(t, classedVerdict(ce), "has no class", code)
	}
}

// TestACauseGivesTheClass asserts the causes that give a class: each marker,
// the typed refusals of a missing terminal and of an auth config this CLI
// cannot sign in with, and a cancelled context or a network failure under any
// code.
func TestACauseGivesTheClass(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		cause error
		class clierr.Class
	}{
		{"the marker of a fix inside the kubeconfig", errFixInKubeconfig, clierr.ClassFixInKubeconfig},
		{"the marker of no fix inside the kubeconfig", errNoFixInKubeconfig, clierr.ClassNoFixInKubeconfig},
		{"the marker of a refusal after auth login", errAfterLogin, clierr.ClassAfterLogin},
		{"a missing terminal", &needsTerminal{authConfig: "local"}, clierr.ClassFixInKubeconfig},
		{"a menu with no terminal", &providerChoiceNeedsTerminal{configs: []string{"local"}}, clierr.ClassFixInKubeconfig},
		{"an auth config this CLI cannot sign in with", &unsupportedConfigRefused{}, clierr.ClassNoFixInKubeconfig},
		{"a cancelled context", context.Canceled, clierr.ClassNoFixInKubeconfig},
		{"an expired context", fmt.Errorf("waiting: %w", context.DeadlineExceeded), clierr.ClassNoFixInKubeconfig},
		{"a network failure", &url.Error{Op: "Get", URL: "https://r.example.com", Err: io.EOF}, clierr.ClassNoFixInKubeconfig},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.class, PluginErrorClass(clierr.New(clierr.CodeGeneric, "x").WithCause(tc.cause)), tc.name)
	}
}

// TestTheErrorCheckReturnsTheErrorUnchanged asserts the run-time contract of
// the check: it returns the error it was given, with its message, its code,
// the sentinels errors.Is finds and the *clierr.Error errors.AsType finds; an
// error with no *clierr.Error, or with causes nothing classifies, is returned
// as it is and nothing fails.
func TestTheErrorCheckReturnsTheErrorUnchanged(t *testing.T) {
	t.Parallel()
	rejected := withMarker(clierr.New(clierr.CodeAuth, "the stored login was rejected").WithCause(errStoredCredentialRejected), errNoFixInKubeconfig)
	out := classifyPluginError(rejected)
	assert.Same(t, rejected, out)
	require.ErrorIs(t, out, errStoredCredentialRejected)
	ce, ok := errors.AsType[*clierr.Error](out)
	require.True(t, ok)
	assert.Equal(t, "the stored login was rejected", ce.Message)
	assert.Equal(t, clierr.CodeAuth, ce.Code)
	assert.Equal(t, clierr.ClassNoFixInKubeconfig, ce.Class())

	wrapped := fmt.Errorf("while reading: %w", withMarker(clierr.New(clierr.CodeValidation, "bad flag"), errFixInKubeconfig))
	assert.Equal(t, wrapped, classifyPluginError(wrapped))
	inner, _ := errors.AsType[*clierr.Error](wrapped)
	assert.Equal(t, clierr.ClassFixInKubeconfig, inner.Class())

	plain := fmt.Errorf("%w: no clierr.Error here", errHookExempt)
	assert.Equal(t, plain, classifyPluginError(plain))
	odd := clierr.New(clierr.CodeInterrupted, "interrupted").WithCause(errHookExempt)
	assert.Same(t, odd, classifyPluginError(odd))
	assert.Equal(t, clierr.ClassUnset, odd.Class(), "causes nothing classifies keep no class")
	assert.Nil(t, classifyPluginError(nil))

	flow := flowErrorf("failed to create oauth config: %w", io.EOF)
	assert.Equal(t, "failed to create oauth config: EOF", flow.Error(), "the marker does not change the text")
	require.ErrorIs(t, flow, io.EOF)
	require.ErrorIs(t, flow, errNoFixInKubeconfig)
}

// TestAFailedSignInKeepsTheMarkerOfItsPrimaryError asserts that the error of a
// failed sign-in has the class of the failure it wraps, whether the marker sits
// on the *clierr.Error itself or on a wrapper around it, and that the shared
// original is neither marked nor lost to errors.Is. Mutation: return the found
// *clierr.Error from primaryOf without the markers of the error around it.
func TestAFailedSignInKeepsTheMarkerOfItsPrimaryError(t *testing.T) {
	t.Parallel()
	original := clierr.New(clierr.CodeTLSTrust, "the server presented a certificate signed by an unknown authority")
	cases := []struct {
		name    string
		err     error
		marker  error
		class   clierr.Class
		verdict string
	}{
		{"a marker on a wrapper around the error", flowErrorf("error logging user in: %w", original), errNoFixInKubeconfig, clierr.ClassNoFixInKubeconfig, ""},
		{"a marker on a wrapper, a fix inside the kubeconfig", marked(fmt.Errorf("x: %w", original), errFixInKubeconfig), errFixInKubeconfig, clierr.ClassFixInKubeconfig, ""},
		{"a marker on a wrapper, after auth login", marked(fmt.Errorf("x: %w", original), errAfterLogin), errAfterLogin, clierr.ClassAfterLogin, ""},
		{"no marker anywhere", fmt.Errorf("x: %w", original), nil, clierr.ClassUnset, "has no class"},
	}
	for _, tc := range cases {
		out := failSignIn(tc.err, clierr.StageAuthentication, "marker", nil, nil, "", "", "")
		assert.Equal(t, tc.class, PluginErrorClass(out), tc.name)
		if verdict := classedVerdict(out); tc.verdict == "" {
			assert.Empty(t, verdict, tc.name)
		} else {
			assert.Contains(t, verdict, tc.verdict, tc.name)
		}
		assert.Equal(t, clierr.CodeTLSTrust, out.Code, tc.name)
		require.ErrorIs(t, out, original, tc.name)
		assert.Equal(t, clierr.ClassUnset, original.Class(), tc.name+": the shared error is never written")
		assert.False(t, errors.Is(original, errNoFixInKubeconfig) || errors.Is(original, errFixInKubeconfig) || errors.Is(original, errAfterLogin), tc.name)
	}
}

// pluginErrorRemedyMarkers are the words after which a text asks for a
// rancher command or a piped login: the way inside kubectl or the kubeconfig
// comes before every one of them.
var pluginErrorRemedyMarkers = []string{"rancher ", "pipe an API token"}

// assertFirstRemedy asserts the text says first before any rancher command or
// piped login.
func assertFirstRemedy(t *testing.T, text, first string) {
	t.Helper()
	at := strings.Index(text, first)
	require.GreaterOrEqual(t, at, 0, "%q is not in %q", first, text)
	for _, marker := range pluginErrorRemedyMarkers {
		if i := strings.Index(text, marker); i >= 0 {
			assert.Less(t, at, i, "%q comes after %q in %q", first, marker, text)
		}
	}
}

// decodeEnvelope renders ce as the envelope's error object and decodes it.
func decodeEnvelope(t *testing.T, ce *clierr.Error) (code, message, hint string) {
	t.Helper()
	raw, err := json.Marshal(ce.WithMessage(clierr.FlattenBreak(ce.Message)))
	require.NoError(t, err)
	var env struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Hint    string `json:"hint"`
	}
	require.NoError(t, json.Unmarshal(raw, &env))
	return env.Code, clierr.ExpandRemedies(env.Message, ""), clierr.ExpandRemedies(env.Hint, "")
}

// pluginRefusalRow is one error site of auth get-token and token with the
// class and the first remedy its text must carry.
type pluginRefusalRow struct {
	name  string
	err   error
	code  string
	class clierr.Class
	// first is the way inside kubectl the text says before any rancher
	// command; "" for a class that has none.
	first string
	// says are further words the text must hold.
	says []string
}

// pluginRefusalRows are the error sites of auth get-token and token that the
// tests of the plugin's refusals walk.
func pluginRefusalRows(t *testing.T) []pluginRefusalRow {
	t.Helper()
	const (
		serverURL = "https://r.example.com"
		user      = "u-abc12"
		clusterID = "c-1"
	)
	pem := selfSignedCAPEM(t)
	dir := t.TempDir()
	cmd := tokenCmd{dir: dir}
	needs := interactiveLoginRequired("local", false)
	noneCanAnswer := clierr.New(clierr.CodeAmbiguousSelection, "x").WithCause(&providerChoiceNeedsTerminal{configs: []string{"local", "openldap"}})
	someCanAnswer := clierr.New(clierr.CodeAmbiguousSelection, "x").WithCause(&providerChoiceNeedsTerminal{
		configs: []string{"local", "okta"}, browserSignIn: []clierr.Candidate{{ID: "okta", Name: "okta"}}})
	cfg := &config.Config{Profiles: map[string]config.Server{
		"prod":  {URL: serverURL},
		"other": {URL: "https://other.example.com"},
		"bad":   {URL: "https://user:pw@r.example.com"},
	}}
	cfg.SetPath(config.FilePath(dir))
	call := func(c noTerminalCall) noTerminalCall {
		c.serverURL, c.clusterID = serverURL, clusterID
		return c
	}
	userIDError := func(v string) error {
		_, err := readUserID(tin{s: map[string]string{userIDFlag: v}})
		return err
	}
	authConfigError := func(v string) error {
		_, err := readAuthConfig(tin{s: map[string]string{"auth-provider": v}}, "u-a")
		return err
	}
	noTerminalRow := func(err error, c noTerminalCall) error { return cmd.withNoTerminalRemedies(err, call(c)) }
	byUser := userCheck{userID: "u-other", entry: "prod", entryUser: user, clusterID: clusterID, serverID: serverURL}
	byEntry := userCheck{entry: "prod", entryUser: user, clusterID: clusterID, serverID: serverURL}
	unrecordable := CreateResult{Outcome: CreateKnown, Kind: TokenKindExt, Ref: &TokenRef{Kind: TokenKindExt, Name: "token-abc", UID: "uid-token-abc"}, UserID: user, AuthConfig: strings.Repeat("c", 300)}
	unrecordableGone := &freshToken{create: unrecordable, cleanup: func(context.Context) RevokeOutcome { return RevokeOutcome{Result: ResultRevoked} }}

	rows := []pluginRefusalRow{
		{name: "no terminal, the legacy form", err: noTerminalRow(needs, noTerminalCall{name: config.LegacyCachePrefix + "alice", shim: true}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "run kubectl once in a terminal and sign in"},
		{name: "no terminal, a --name", err: noTerminalRow(needs, noTerminalCall{name: "prod-c-1"}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "run kubectl once in a terminal and sign in"},
		{name: "no terminal, a --user-id", err: noTerminalRow(needs, noTerminalCall{userID: user}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "run kubectl once in a terminal and sign in as '" + user + "'"},
		{name: "no terminal, a --name and a --user-id", err: noTerminalRow(needs, noTerminalCall{name: "prod-c-1", userID: user}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "run kubectl once in a terminal and sign in as '" + user + "'"},
		{name: "no terminal, a hand-written exec block with neither", err: noTerminalRow(needs, noTerminalCall{}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "add --name or --user-id to the exec block in the kubeconfig"},
		{name: "no terminal, a plugin login the sign-in keeps", err: noTerminalRow(needs, noTerminalCall{name: "prod-c-1", keepsLogin: true}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "run kubectl once in a terminal and sign in",
			says: []string{"; or to log in without a terminal, pipe an API token"}},
		{name: "no terminal, a call the per-cluster lane takes keeps only the cluster token", err: noTerminalRow(needs, noTerminalCall{name: "prod-c-1", entryUser: user}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "run kubectl once in a terminal and sign in as '" + user + "'",
			says: []string{"the token it keeps lasts until it expires"}},
		{name: "no terminal, an entry that records a user names that user", err: noTerminalRow(needs, noTerminalCall{name: "prod-c-1", entryUser: user, keepsLogin: true}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "run kubectl once in a terminal and sign in as '" + user + "'",
			says: []string{"pipe an API token of Rancher user '" + user + "'"}},
		{name: "no terminal, the CA is inline", err: noTerminalRow(needs, noTerminalCall{name: "prod-c-1", caCert: pem, caFrom: config.CASource{Kind: config.CASourceFlag}}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "run kubectl once in a terminal and sign in",
			says: []string{"this exec block carries the CA inline and --cacert needs a file; " + config.CAFileMeaning}},
		{name: "no terminal, a menu no auth config can answer", err: noTerminalRow(noneCanAnswer, noTerminalCall{name: "prod-c-1"}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "run kubectl once in a terminal and sign in"},
		{name: "no terminal, a menu some auth configs can answer", err: noTerminalRow(someCanAnswer, noTerminalCall{name: "prod-c-1"}),
			code: clierr.CodeAmbiguousSelection, class: clierr.ClassFixInKubeconfig, first: "run kubectl once in a terminal and sign in",
			says: []string{"add --auth-provider okta"}},
		{name: "no server", err: serverNeededError(), code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: "add --server <url> to the exec block's args"},
		{name: "a flag the exec block gives empty", err: userIDError(""), code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: "pass a value or omit --user-id"},
		{name: "a --user-id that is not a user id", err: userIDError("U-A"), code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: "a lowercase name such as u-abc12"},
		{name: "an --auth-provider that is not an auth config name", err: authConfigError("OpenLdap"), code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: "a lowercase name such as corp-ldap"},
		{name: "a --name in the namespace of the --user-id cache slots", err: userIDPrefixRefused(), code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: "use a different name"},
		{name: "a flag-driven call with no --server", err: serverRequiredError(), code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: "--server is required"},
		{name: "no --cluster and no --user-id", err: clusterRequiredError(serverURL), code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: "pass a cluster id or name"},
		{name: "a --user-id that is not the entry's recorded user", err: byUser.entryUserMismatch(cfg),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "set --user-id '" + user + "' in the exec block",
			says: []string{"records Rancher user '" + user + "'"}},
		{name: "an --auth-provider that is not the entry's recorded one", err: userCheck{authConfig: "corp-ldap", entry: "prod", entryAuthConfig: "local", clusterID: clusterID}.entryAuthConfigMismatch(cfg),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "set --auth-provider 'local' in the exec block"},
		{name: "a sign-in as another user, checked against the entry's recorded user", err: byEntry.pluginSignInRefused("u-other"),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "set --name in the exec block to a profile or kubectl login of the user who signed in",
			says: []string{"records user '" + user + "'"}},
		{name: "a sign-in as another user, checked against --user-id", err: userCheck{userID: user, clusterID: clusterID}.pluginSignInRefused("u-other"),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "sign in as '" + user + "'"},
		{name: "a sign-in through another auth config", err: userCheck{userID: user, authConfig: "local"}.pluginAuthConfigRefused("corp-ldap"),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "on the sign-in page, select"},
		{name: "a stored login of another user", err: byUser.entryOwnerRefused(cfg, "prod", "u-third", false, true),
			code: clierr.CodeAuth, class: clierr.ClassAfterLogin},
		{name: "a stored login made through another auth config", err: userCheck{userID: user, authConfig: "corp-ldap", clusterID: clusterID}.entryAuthConfigRefused(cfg, "prod", "local", false, true),
			code: clierr.CodeAuth, class: clierr.ClassAfterLogin},
		{name: "a --name at another server, with an entry registered at the call's server", err: entryOnOtherServerError(cfg, "other", serverURL, clusterID),
			code: clierr.CodeConflict, class: clierr.ClassFixInKubeconfig, first: "correct --name or --server in the exec block"},
		{name: "a --name at another server, with no entry registered at the call's server", err: entryOnOtherServerError(&config.Config{Profiles: map[string]config.Server{"other": cfg.Entry("other")}}, "other", serverURL, clusterID),
			code: clierr.CodeConflict, class: clierr.ClassFixInKubeconfig, first: "correct --name or --server in the exec block"},
		{name: "an unreadable --cacert", err: unreadableCAError(t, config.CASource{Kind: config.CASourceFlag}),
			code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: "--cacert cannot be read: "},
		{name: "an unreadable --cacerts of the legacy token command", err: unreadableCAError(t, config.CASource{Kind: config.CASourceFlag, Shim: true}),
			code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: "--cacerts cannot be read: "},
		{name: "an unreadable RANCHER_CLI_CACERT", err: unreadableCAError(t, config.CASource{Kind: config.CASourceVariable}),
			code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: config.EnvCACert + " cannot be read: "},
		{name: "an unreadable CA saved on a profile", err: unreadableCAError(t, config.CASource{Kind: config.CASourceEntry, Entry: "prod"}),
			code: clierr.CodeValidation, class: clierr.ClassNoFixInKubeconfig, says: []string{"the CA of profile 'prod' cannot be read: "}},
		{name: "an unreadable CA saved by a kubectl login", err: unreadableCAError(t, config.CASource{Kind: config.CASourceEntry, Entry: config.ExecLoginPrefix + "host-8443"}),
			code: clierr.CodeValidation, class: clierr.ClassNoFixInKubeconfig, says: []string{"the CA of kubectl login '" + config.ExecLoginPrefix + "host-8443' cannot be read: ", "; restore the file"}},
		{name: "a --name whose entry holds a URL that cannot be used", err: unusableEntryError(cfg, "bad", serverURL, clusterID, true),
			code: clierr.CodeConflict, class: clierr.ClassNoFixInKubeconfig},
		{name: "the config file changed under the call", err: configChangedError("prod", "other"), code: clierr.CodeConflict, class: clierr.ClassNoFixInKubeconfig},
		{name: "several plugin logins record one user", err: pluginEntriesError(serverURL, []string{"exec-login-a", "exec-login-b"}, cfg, "prod", userCheck{userID: user}),
			code: clierr.CodeAmbiguousSelection, class: clierr.ClassNoFixInKubeconfig},
		{name: "a plugin login name the store cannot hold", err: userCheck{userID: user, serverID: serverURL}.entryNameTooLong(cfg, 500),
			code: clierr.CodeValidation, class: clierr.ClassNoFixInKubeconfig},
		{name: "a stored login the server rejected", err: withMarker(clierr.New(clierr.CodeAuth, "rejected").WithCause(errStoredCredentialRejected), errNoFixInKubeconfig),
			code: clierr.CodeAuth, class: clierr.ClassNoFixInKubeconfig},
		{name: "a kubectl login whose user id config.yaml cannot record", err: unrecordableLogin(config.RecordableServerTextError("user id", strings.Repeat("u", 300))),
			code: clierr.CodeValidation, class: clierr.ClassNoFixInKubeconfig, says: []string{"turn token reuse off with: rancher config set-token-reuse off"}},
		{name: "a kubectl login whose token name config.yaml cannot record", err: unrecordableLogin(config.RecordableServerTextError("token name", strings.Repeat("t", 300))),
			code: clierr.CodeValidation, class: clierr.ClassNoFixInKubeconfig, says: []string{"turn token reuse off with: rancher config set-token-reuse off"}},
		{name: "a kubectl login whose token expiry config.yaml cannot record", err: unrecordableLogin(config.RecordableServerTextError("token expiry", "2030-01-01\n")),
			code: clierr.CodeValidation, class: clierr.ClassNoFixInKubeconfig, says: []string{"turn token reuse off with: rancher config set-token-reuse off"}},
		{name: "a token from a stored login whose auth config config.yaml cannot record", err: userCheck{userID: user, authConfig: "corp-ldap", clusterID: clusterID}.refuseUnrecordableAuthConfig(t.Context(), unrecordable, unrecordableGone),
			code: clierr.CodeValidation, class: clierr.ClassFixInKubeconfig, first: "leave --auth-provider out of the exec block"},
		{name: "a token from a stored login made through an auth config config.yaml cannot record, an entry that records one",
			err:  userCheck{userID: user, authConfig: "corp-ldap", clusterID: clusterID}.refuseOtherAuthConfig(t.Context(), &config.Config{}, unrecordable, unrecordableGone, storedCredential{name: "prod"}),
			code: clierr.CodeAuth, class: clierr.ClassFixInKubeconfig, first: "leave --auth-provider out of the exec block"},
	}
	return rows
}

// TestEveryPluginRefusalPutsItsWayInsideKubectlFirst asserts, for each error
// site of auth get-token and token that a way inside kubectl or the
// kubeconfig answers, the class and the first remedy decoded from the
// envelope; the sites no such way answers carry class "none" and a row of the
// allowlist; the sites reachable only after a login stored with auth login
// carry that class.
func TestEveryPluginRefusalPutsItsWayInsideKubectlFirst(t *testing.T) {
	for _, tc := range pluginRefusalRows(t) {
		t.Run(tc.name, func(t *testing.T) {
			err := classifyPluginError(tc.err)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			code, message, hint := decodeEnvelope(t, ce)
			assert.Equal(t, tc.code, code)
			assert.Equal(t, tc.class, ce.Class(), "%s", message)
			assert.Empty(t, pluginErrorVerdict(err), "every class is judged by the hook the same way")
			if tc.first != "" {
				assertFirstRemedy(t, message, tc.first)
			}
			for _, s := range tc.says {
				assert.Contains(t, message, s)
			}
			assert.NotContains(t, message, "create kubeconfig")
			assert.NotContains(t, hint, "create kubeconfig")
		})
	}
}

// TestNoPluginRefusalNamesCreateKubeconfig asserts that for each shape of exec
// block - the legacy form, a --name, a --user-id, both and neither - the
// no-terminal refusal, decoded from the envelope, never names create
// kubeconfig, in its message or its hint, whatever the cluster.
func TestNoPluginRefusalNamesCreateKubeconfig(t *testing.T) {
	t.Parallel()
	const serverURL = "https://r.example.com"
	cmd := tokenCmd{dir: t.TempDir()}
	for _, shape := range []struct {
		name string
		call noTerminalCall
	}{
		{"the legacy form", noTerminalCall{name: config.LegacyCachePrefix + "alice", shim: true}},
		{"a --name", noTerminalCall{name: "prod-c-1"}},
		{"a --user-id", noTerminalCall{userID: "u-abc12"}},
		{"a --name and a --user-id", noTerminalCall{name: "prod-c-1", userID: "u-abc12"}},
		{"neither", noTerminalCall{}},
	} {
		for _, clusterID := range []string{"", "c-1"} {
			t.Run(shape.name+", cluster "+clusterID, func(t *testing.T) {
				t.Parallel()
				call := shape.call
				call.serverURL, call.clusterID = serverURL, clusterID
				ce, ok := errors.AsType[*clierr.Error](classifyPluginError(cmd.withNoTerminalRemedies(interactiveLoginRequired("local", false), call)))
				require.True(t, ok)
				_, message, hint := decodeEnvelope(t, ce)
				assert.NotContains(t, message, "create kubeconfig")
				assert.NotContains(t, hint, "create kubeconfig")
			})
		}
	}
}

// TestEveryReturnOfThePluginCommandsPassesTheErrorCheck asserts, by a scan of
// the source, that every return of tokenCmd.Execute and
// legacyTokenCmd.Execute gives its error through classifyPluginError, so no
// error leaves either command without its class.
func TestEveryReturnOfThePluginCommandsPassesTheErrorCheck(t *testing.T) {
	t.Parallel()
	found := map[string]int{}
	for file, recv := range map[string]string{"token.go": "tokenCmd", "shim.go": "legacyTokenCmd"} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, file, nil, 0)
		require.NoError(t, err)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != "Execute" || fn.Recv == nil || len(fn.Recv.List) != 1 {
				continue
			}
			if id, ok := fn.Recv.List[0].Type.(*ast.Ident); !ok || id.Name != recv {
				continue
			}
			found[recv]++
			returns := 0
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if _, isLiteral := n.(*ast.FuncLit); isLiteral {
					return false
				}
				ret, ok := n.(*ast.ReturnStmt)
				if !ok {
					return true
				}
				returns++
				require.Len(t, ret.Results, 2, "%s: %s", fset.Position(ret.Pos()), recv)
				call, ok := ret.Results[1].(*ast.CallExpr)
				require.True(t, ok, "%s: the error of a return of %s.Execute does not pass the error check", fset.Position(ret.Pos()), recv)
				id, ok := call.Fun.(*ast.Ident)
				assert.True(t, ok && id.Name == "classifyPluginError", "%s: the error of a return of %s.Execute does not pass the error check", fset.Position(ret.Pos()), recv)
				return true
			})
			assert.Positive(t, returns, recv)
		}
	}
	assert.Equal(t, map[string]int{"tokenCmd": 1, "legacyTokenCmd": 1}, found)
}

// TestAnUnreadableAuthProviderListIsAFixInTheKubeconfig asserts that a list of
// auth providers the plugin cannot decode, whole or in one entry, is a fix inside
// the kubeconfig (the server URL the exec block gives), the hook accepts it, and
// its text and its type are what they were.
func TestAnUnreadableAuthProviderListIsAFixInTheKubeconfig(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"the whole list":               `not json`,
		"an entry of it":               `{"data":["not an object"]}`,
		"an empty answer":              ``,
		"a data field that is no list": `{"data":"x"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(srv.Close)
			_, _, err := getAuthProviders(t.Context(), srv.Client(), srv.URL)
			require.ErrorContains(t, err, "error decoding the auth provider list")
			require.ErrorContains(t, err, "check the server URL")
			_, isClierr := errors.AsType[*clierr.Error](err)
			assert.False(t, isClierr, "the error stays a plain error")
			assert.Equal(t, clierr.ClassFixInKubeconfig, PluginErrorClass(err))
			assert.Empty(t, pluginErrorVerdict(err))
		})
	}
}

// TestAClusterTheCallCannotFindAsksForAnotherValueInTheExecBlock asserts that
// the refusals of --cluster that ask for another cluster id or display name
// (not found, and several clusters with one display name) are a fix inside the
// kubeconfig, the hook accepts them, and a refused read of the cluster by its id
// (RBAC) is not.
func TestAClusterTheCallCannotFindAsksForAnotherValueInTheExecBlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		value   string
		pairs   [][2]string
		byID    int
		code    string
		class   clierr.Class
		message string
	}{
		{name: "not found", value: "web", pairs: [][2]string{{"c-1", "prod"}}, byID: http.StatusNotFound,
			code: clierr.CodeNotFound, class: clierr.ClassFixInKubeconfig, message: "pass a cluster id or display name"},
		{name: "two clusters with the display name", value: "prod", pairs: [][2]string{{"c-1", "prod"}, {"c-2", "prod"}}, byID: http.StatusNotFound,
			code: clierr.CodeAmbiguousSelection, class: clierr.ClassFixInKubeconfig, message: "pass the cluster id"},
		{name: "the read by id refused", value: "web", pairs: [][2]string{{"c-1", "prod"}}, byID: http.StatusForbidden,
			code: clierr.CodeRBAC, class: clierr.ClassNoFixInKubeconfig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := steveClustersBody(tc.pairs...)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == steveClustersPath {
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(body)
					return
				}
				w.WriteHeader(tc.byID)
			}))
			t.Cleanup(srv.Close)
			_, _, err := resolveClusterIDForCreate(t.Context(), srv.Client(), srv.URL, "bearer", tc.value)
			err = classifyPluginError(err)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, tc.code, ce.Code)
			assert.Equal(t, tc.class, ce.Class(), ce.Message)
			assert.Empty(t, pluginErrorVerdict(err))
			if tc.message != "" {
				assertFirstRemedy(t, ce.Message, tc.message)
			}
		})
	}
}

// TestACopyOfAPluginErrorKeepsItsOwnWarnings asserts that the copies
// fromBelow, inKubeconfig and withMarkersOf make of a shared *clierr.Error do not
// share its warnings: two copies that each add a warning, with room left in
// the original's slice, keep their own.
func TestACopyOfAPluginErrorKeepsItsOwnWarnings(t *testing.T) {
	t.Parallel()
	shared := func() *clierr.Error {
		// Three appends leave a slice of length 3 and capacity 4.
		return clierr.New(clierr.CodeGeneric, "x").WithWarnings("a").WithWarnings("b").WithWarnings("c")
	}
	for name, copyOf := range map[string]func(ce *clierr.Error) *clierr.Error{
		"fromBelow":    func(ce *clierr.Error) *clierr.Error { return fromBelow(ce).(*clierr.Error) },
		"inKubeconfig": func(ce *clierr.Error) *clierr.Error { return inKubeconfig(ce).(*clierr.Error) },
		"withMarkersOf": func(ce *clierr.Error) *clierr.Error {
			return withMarkersOf(ce, marked(ce, errAfterLogin))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			original := shared()
			first, second := copyOf(original), copyOf(original)
			require.NotSame(t, original, first)
			_ = first.WithWarnings("first")
			_ = second.WithWarnings("second")
			assert.Equal(t, []string{"a", "b", "c", "first"}, first.Warnings())
			assert.Equal(t, []string{"a", "b", "c", "second"}, second.Warnings())
			assert.Equal(t, []string{"a", "b", "c"}, original.Warnings())
		})
	}
}

// unreadableCAError is the refusal of a CA file that cannot be read, from the
// source from, as the plugin commands return it.
func unreadableCAError(t *testing.T, from config.CASource) *clierr.Error {
	t.Helper()
	_, err := config.ResolveCAFrom(filepath.Join(t.TempDir(), "missing.pem"), from)
	require.Error(t, err)
	return caReadError(from, err)
}
