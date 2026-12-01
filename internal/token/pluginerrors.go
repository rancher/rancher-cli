package token

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// The markers a refusal carries among its causes: the class of a refusal comes
// from its causes, never from its code (PluginErrorClass).
var (
	// errFixInKubeconfig marks a refusal that a change inside kubectl or the
	// kubeconfig answers, and that says so before any rancher command.
	errFixInKubeconfig = errors.New("a change inside kubectl or the kubeconfig answers this refusal")
	// errNoFixInKubeconfig marks a refusal that no change inside kubectl or the
	// kubeconfig answers, though its code would suggest one.
	errNoFixInKubeconfig = errors.New("no change inside kubectl or the kubeconfig answers this refusal")
	// errAfterLogin marks a refusal reachable only after a login was stored
	// with auth login: it may name rancher commands first.
	errAfterLogin = errors.New("this refusal is reachable only after a login was stored for the server")
)

// withMarker adds marker to the causes of ce and returns ce.
func withMarker(ce *clierr.Error, marker error) *clierr.Error {
	if errors.Is(ce, marker) {
		return ce
	}
	return ce.WithCause(errors.Join(ce.Unwrap(), marker))
}

// withMarkersOf returns ce with the markers err carries among its causes. err
// holds ce, and a marker may sit on a wrapper around it (flowErrorf, markedError)
// that the composed error of a failed sign-in would otherwise drop, taking the
// class of the refusal with it. A copy takes the markers and keeps ce as a
// cause: ce may be shared and is never written.
func withMarkersOf(ce *clierr.Error, err error) *clierr.Error {
	for _, m := range []error{errAfterLogin, errFixInKubeconfig, errNoFixInKubeconfig} {
		if errors.Is(err, m) && !errors.Is(ce, m) {
			ce = ce.WithMessage(ce.Message).WithCause(errors.Join(ce, m))
		}
	}
	return ce
}

// fromBelow marks err, an error a layer below the plugin raised (the
// credential store, the cluster lookup, the HTTP client, the certificate
// check), as one no change inside kubectl or the kubeconfig answers. A
// *clierr.Error is marked on a copy that keeps the original as a cause, since
// other callers may hold the original; any other error is wrapped in an error with the same text that carries the
// marker. A cancelled or expired context is returned as it is: its type is its
// cause.
func fromBelow(err error) error {
	return markCause(err, errNoFixInKubeconfig)
}

// inKubeconfig marks err, an error a layer below the plugin raised for a value
// the exec block or the environment of kubectl supplies, as one a change
// there answers.
func inKubeconfig(err error) error {
	return markCause(err, errFixInKubeconfig)
}

func markCause(err, marker error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, marker) {
		return err
	}
	if ce, ok := errors.AsType[*clierr.Error](err); ok && err == error(ce) {
		// A copy that holds the original and the marker as its causes: the
		// original may be one error every caller of a layer below gets, so it
		// is neither changed nor lost to errors.Is.
		return ce.WithMessage(ce.Message).WithCause(errors.Join(ce, marker))
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return marked(err, marker)
}

// markedError is an error that carries a marker among its causes without
// changing its text, for an error that holds no *clierr.Error to take the
// marker.
type markedError struct {
	err    error
	marker error
}

func (e markedError) Error() string   { return e.err.Error() }
func (e markedError) Unwrap() []error { return []error{e.err, e.marker} }

// marked returns err with marker among its causes.
func marked(err, marker error) error { return markedError{err: err, marker: marker} }

// flowErrorf is fmt.Errorf for a failure of the sign-in flow or of a call the
// plugin makes below it that holds no *clierr.Error: the text is the same, and
// the error carries the marker that no change inside kubectl or the kubeconfig
// answers it. A site that returns a plain error without it fails the hook.
func flowErrorf(format string, args ...any) error {
	return marked(fmt.Errorf(format, args...), errNoFixInKubeconfig)
}

// pluginErrorHook is set by tests only. It receives every error that leaves
// auth get-token or token, after classifyPluginError ran, so a test can fail
// on an error with no class.
var pluginErrorHook func(err error)

// classifyPluginError is the one function every error of auth get-token and
// token leaves through. It sets the class on the *clierr.Error the error is or
// wraps, from the error's causes, and returns err itself: the message,
// the code, errors.Is and errors.AsType see what they saw before. An error
// with no *clierr.Error, or one with causes nothing classifies, keeps no class and
// runs as it did: the class is a record for the tests, which fail on an error
// without one.
func classifyPluginError(err error) error {
	if err == nil {
		return nil
	}
	if ce, ok := errors.AsType[*clierr.Error](err); ok && ce.Class() == clierr.ClassUnset {
		_ = ce.WithClass(PluginErrorClass(err))
	}
	if hook := pluginErrorHook; hook != nil {
		hook(err)
	}
	return err
}

// PluginErrorClass is the class of err, whether or not it holds a
// *clierr.Error, from its causes alone: a typed cause or a marker. A code gives
// no class: an error whose causes say nothing keeps none, and the test hook
// fails it.
func PluginErrorClass(err error) clierr.Class {
	if _, ok := errors.AsType[*needsTerminal](err); ok {
		return clierr.ClassFixInKubeconfig
	}
	if _, ok := errors.AsType[*providerChoiceNeedsTerminal](err); ok {
		return clierr.ClassFixInKubeconfig
	}
	if _, ok := errors.AsType[*unsupportedConfigRefused](err); ok {
		return clierr.ClassNoFixInKubeconfig
	}
	switch {
	case errors.Is(err, errAfterLogin):
		return clierr.ClassAfterLogin
	case errors.Is(err, errFixInKubeconfig):
		return clierr.ClassFixInKubeconfig
	case errors.Is(err, errNoFixInKubeconfig), stoppedOrUnreachable(err):
		return clierr.ClassNoFixInKubeconfig
	}
	return clierr.ClassUnset
}

// stoppedOrUnreachable is true when err's causes hold a cancelled or expired
// context or a network failure: the cause is the type, and no change inside
// kubectl or the kubeconfig answers it.
func stoppedOrUnreachable(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	if _, ok := errors.AsType[*url.Error](err); ok {
		return true
	}
	_, ok := errors.AsType[net.Error](err)
	return ok
}
