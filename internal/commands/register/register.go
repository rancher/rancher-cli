package register

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	neturl "net/url"
	"slices"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/credhelper"
	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/client/tlstrust"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// TLSPreflightFunc is the shape of the every-https-path TLS preflight:
// fatal TLS_TRUST on a classified certificate failure, warn-only on a
// connectivity failure, harmless to call for http, and it also fetches the
// server version the login's min-version check runs against.
// TLSPreflight is the production implementation; login's guided trust
// re-runs it with a candidate certificate, and tests substitute their own.
type TLSPreflightFunc func(ctx context.Context, serverURL, caPEM string) (string, error)

// Probe is what Prepare resolves OUTSIDE any lock and the caller threads
// into its write: the canonicalized URL, the CA selector the login saves, the
// exact bytes that selector resolved to at probe time (empty for system
// roots; an inline PEM's bytes ARE the selector), and the min-version
// warning, if any. The write re-verifies this snapshot under the lock.
type Probe struct {
	CanonicalURL string
	CASelector   string
	CABytes      string
	// ConnectionBytes is what the preflight connected with: CABytes, or the
	// bytes of a CA a login took from RANCHER_CLI_CACERT, which is never
	// saved and so never rechecked at commit.
	ConnectionBytes string
	// FromEnvironment says ConnectionBytes came from RANCHER_CLI_CACERT.
	FromEnvironment bool
	VersionWarning  string
	// CAFingerprint is set only when CASelector is a guided-trust-accepted
	// certificate: the fingerprint tlstrust.Classify already computed for
	// the exact candidate this selector encodes. An explicit --cacert leaves
	// it empty, and the write then saves no fingerprint: an explicit CA
	// replacement never carries one.
	CAFingerprint string
}

// ResolveCA resolves selector to its PEM bytes for TRUST purposes: only
// under https (a stale or unreadable stored CA must never break an http
// login, which never touches TLS) and only when selector names
// something (empty selector is system roots, no bytes to resolve). from is
// where selector came from; the error of a file that cannot be read is a
// *config.CAFileError that says where selector came from.
func ResolveCA(canonicalURL, selector string, from config.CASource) (string, error) {
	if !strings.HasPrefix(canonicalURL, "https://") || selector == "" {
		return "", nil
	}
	return config.ResolveCAFrom(selector, from)
}

// CanonicalizeServerURL canonicalizes rawURL for a login or a CA change,
// producing the standard invalid-URL validation error every such caller
// surfaces on failure. entry is "" for a URL typed with --url, or the
// name of the stored entry the URL belongs to: the error names that source
// and never the URL, which may hold a password. A URL that carries a user
// name or password is refused. Callers thread the result into Prepare rather
// than letting it canonicalize the same URL a second time.
func CanonicalizeServerURL(rawURL, entry string) (string, error) {
	origin := config.ServerURLOrigin{Source: "--url"}
	if entry != "" {
		origin = config.EntryOrigin(entry)
	}
	canonical, err := credhelper.CheckServerURL(rawURL)
	if err != nil {
		return "", origin.Refusal(err)
	}
	if !config.IsSupportedScheme(canonical) {
		return "", origin.Refusal(config.ErrServerURLScheme)
	}
	return canonical, nil
}

// Prepare runs every network step a login or a CA change needs OUTSIDE
// config.WithLock: CA resolution, the TLS preflight, and the min-version
// floor check, against an already-canonicalized URL (see
// CanonicalizeServerURL). tlsPreflight runs for both schemes (an http server
// can still be probed for its version; TLS classification never fires
// against a non-TLS connection) so the min-version check is never lost under
// http. caSelector is the value of --cacert: the error of a file that cannot
// be read says --cacert.
func Prepare(ctx context.Context, tlsPreflight TLSPreflightFunc, canonicalURL, caSelector string) (Probe, error) {
	return PrepareConnecting(ctx, tlsPreflight, canonicalURL, caSelector, config.CASource{Kind: config.CASourceFlag}, "")
}

// PrepareConnecting is Prepare for a login that connects with the CA of
// RANCHER_CLI_CACERT (variableCA, a path or a PEM; empty for none) instead
// of caSelector, the CA the entry saves; caFrom is where caSelector came
// from. The preflight uses the variable's bytes; the probe still carries the
// saved selector and its own bytes, which the commit rechecks, and the
// variable's CA is never saved. An unreadable saved CA fails first: it is the
// entry's own state.
func PrepareConnecting(ctx context.Context, tlsPreflight TLSPreflightFunc, canonicalURL, caSelector string, caFrom config.CASource, variableCA string) (Probe, error) {
	if !config.IsSupportedScheme(canonicalURL) {
		// The same gate config.Effective's credential-read path applies
		// (resolve.go) - a scheme it refuses must never reach a committed
		// entry or token: Effective would silently withhold the stored
		// credential later, surfacing as an unexplained NOT_LOGGED_IN after
		// a login that appeared to succeed.
		return Probe{}, config.ServerURLOrigin{Source: "--url"}.Refusal(config.ErrServerURLScheme)
	}
	caBytes, raerr := ResolveCA(canonicalURL, caSelector, caFrom)
	if raerr != nil {
		return Probe{}, config.CAFileRefusal(raerr)
	}
	connection, fromEnvironment := caBytes, false
	if variableCA != "" {
		b, verr := ResolveCA(canonicalURL, variableCA, config.CASource{Kind: config.CASourceVariable})
		if verr != nil {
			return Probe{}, config.CAFileRefusal(verr)
		}
		connection, fromEnvironment = b, b != ""
	}
	var version string
	if tlsPreflight != nil {
		v, perr := tlsPreflight(ctx, canonicalURL, connection)
		if perr != nil {
			return Probe{}, perr
		}
		version = v
	}
	warning := config.UnknownServerVersionWarning
	if version != "" {
		_, warning = config.EvalMinVersionSupport(version)
	}
	return Probe{
		CanonicalURL:    canonicalURL,
		CASelector:      caSelector,
		CABytes:         caBytes,
		ConnectionBytes: connection,
		FromEnvironment: fromEnvironment,
		VersionWarning:  warning,
	}, nil
}

// CAPresence summarizes a stored CA selector's kind for a result envelope -
// presence and shape only, never the bytes: "none" (system roots), "inline"
// (a literal PEM), or "path" (a file path).
func CAPresence(selector string) string {
	switch {
	case selector == "":
		return "none"
	case strings.Contains(selector, "-----BEGIN"):
		return "inline"
	default:
		return "path"
	}
}

// CAUpdateArg is the auth set-server-ca flag that would set the CA of the
// profiles at a server to selector: --clear-cacert for system roots
// (set-server-ca has no --cacert spelling for "no CA"), else --cacert with
// the selector.
func CAUpdateArg(selector string) clierr.CommandOption {
	return func(c clierr.Command) clierr.Command {
		if selector == "" {
			return c.Flag("--clear-cacert")
		}
		return c.FlagValue("--cacert", selector)
	}
}

// RecheckCA reports whether probe's CA selector still resolves to the bytes
// the probe checked; the error is the resolution failure, if any. A caller
// that writes the CA under the lock calls it there, before the write. The
// selector is the value of --cacert: the error of a file that cannot be read
// says --cacert.
func RecheckCA(probe Probe) (bool, error) {
	return recheckBytes(probe.CanonicalURL, probe.CASelector, probe.CABytes, config.CASource{Kind: config.CASourceFlag})
}

// recheckBytes re-resolves selector under canonicalURL and requires the
// result to equal want exactly - a resolution failure (rotated-away path) is
// itself a mismatch. The create's existing-identical baseline, login's
// snapshot check and RecheckCA funnel through this: a "verified unchanged" or "verified
// trusted" claim must rest on bytes actually re-read at commit time, never
// the probe-time snapshot alone. The returned error is the resolution
// failure, if any - nil on a genuine content mismatch - so a caller
// building a CONFLICT message can name what actually went wrong.
func recheckBytes(canonicalURL, selector, want string, from config.CASource) (bool, error) {
	now, err := ResolveCA(canonicalURL, selector, from)
	return err == nil && now == want, err
}

// certificateFingerprints returns the SHA-256 fingerprints of the
// certificates a TLS root pool built from pemText would hold, sorted and
// without repeats: the PEM blocks of type CERTIFICATE with no headers that
// x509.ParseCertificate accepts. Any other block, and a block that does not
// parse, is skipped. Line endings may be LF or CRLF.
func certificateFingerprints(pemText string) []string {
	var fingerprints []string
	rest := []byte(pemText)
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			continue
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			continue
		}
		fingerprints = append(fingerprints, tlstrust.Fingerprint(cert))
	}
	slices.Sort(fingerprints)
	return slices.Compact(fingerprints)
}

// caSide is one side of a CA comparison: the certificates it holds, or the
// reason it has none to compare.
type caSide struct {
	fingerprints []string
	// note is set when fingerprints is empty: "none (system roots)" for an
	// empty selector, or why the side cannot be compared.
	note string
}

// caSideOf describes the CA a selector names; text returns the PEM the
// selector resolves to. The result never carries the selector or the path:
// an unreadable file is described by the reason the operating system gives.
func caSideOf(selector string, text func() (string, error)) caSide {
	if selector == "" {
		return caSide{note: "none (system roots)"}
	}
	pemText, err := text()
	if err != nil {
		note := "cannot be read"
		if cafe, ok := errors.AsType[*config.CAFileError](err); ok && cafe.Reason() != "" {
			note += ": " + cafe.Reason()
		}
		return caSide{note: note}
	}
	fingerprints := certificateFingerprints(pemText)
	if len(fingerprints) == 0 {
		return caSide{note: "cannot be compared: the text has no certificate"}
	}
	return caSide{fingerprints: fingerprints}
}

// sameCertificates reports whether both sides hold certificates and the
// same ones. A side that is empty or cannot be compared is never the same.
func sameCertificates(a, b caSide) bool {
	return len(a.fingerprints) > 0 && slices.Equal(a.fingerprints, b.fingerprints)
}

// text renders the side for the conflict message: the fingerprints the
// other side lacks (all of them when the other side holds none), or the
// note.
func (s caSide) text(other caSide) string {
	if len(s.fingerprints) == 0 {
		return s.note
	}
	var missing []string
	for _, f := range s.fingerprints {
		if !slices.Contains(other.fingerprints, f) {
			missing = append(missing, f)
		}
	}
	if len(missing) == 0 {
		return "no certificate the other side lacks"
	}
	return strings.Join(missing, ", ")
}

// KeptSavedCAWarning is the warning a caller adds when the profile kept its
// saved CA because the CA it was given holds the same certificates. It names
// no flag: the given CA is a --cacert value, or a certificate accepted at
// the trust prompt.
func KeptSavedCAWarning(name string) string {
	return fmt.Sprintf("profile %q keeps the CA saved for its server, which has the same certificates", name)
}

// GivenCA is the CA a login with --url connects with and binds its write to,
// for a profile that already exists at that server.
type GivenCA struct {
	// Selector is the CA selector of the profile after the login: the one the
	// login was given, or the saved one when Kept is true.
	Selector string
	// Bytes is the PEM of Selector as the login resolved it (empty for system
	// roots and under http).
	Bytes string
	// Kept is true when the profile already had a CA, the login was given
	// other text, and both hold the same certificates: the profile stays as
	// saved, and the caller says so in a warning.
	Kept bool
}

// CheckGivenCA decides, before any sign-in and with no write, what a login
// with --url does with the CA it was given for name, a profile that exists at
// probe's server: the same selector is used as it is; other text that holds
// the same certificates keeps the saved CA; any other CA is a CONFLICT whose
// remedy changes the CA of every profile at the server, since a login never
// stores a second CA there.
func CheckGivenCA(name string, existing config.Server, probe Probe) (GivenCA, error) {
	if existing.CA == probe.CASelector {
		return GivenCA{Selector: probe.CASelector, Bytes: probe.CABytes}, nil
	}
	// The saved CA is read once: the text compared is the text a kept
	// profile hands back.
	savedText, savedErr := config.ResolveCA(existing.CA)
	saved := caSideOf(existing.CA, func() (string, error) { return savedText, savedErr })
	given := caSideOf(probe.CASelector, func() (string, error) {
		if strings.HasPrefix(probe.CanonicalURL, "https://") {
			return probe.CABytes, nil
		}
		return config.ResolveCA(probe.CASelector)
	})
	if sameCertificates(saved, given) {
		// The saved selector stays and the login binds to its bytes (empty
		// under http, as ResolveCA returns them), never to this call's.
		out := GivenCA{Selector: existing.CA, Kept: true}
		if strings.HasPrefix(probe.CanonicalURL, "https://") {
			out.Bytes = savedText
		}
		return out, nil
	}
	hint := clierr.NewCommand(config.SetServerCAWords).Arg(name).With(CAUpdateArg(probe.CASelector))
	return GivenCA{}, clierr.New(clierr.CodeConflict,
		clierr.Text(fmt.Sprintf(
			"profile %q has a different CA saved for its server (saved: %s; --cacert: %s)",
			name, saved.text(given), given.text(saved)),
			"; to log in to another server, use a different profile name",
			clierr.Lead("; to change the CA of every profile at this server, run: "), hint)).
		WithHintCommand(hint)
}

// AuthSnapshot is what login captures immediately before starting the auth
// flow: the exact name, canonical URL, CA selector, and resolved CA bytes
// authentication runs under. It is compared against the CURRENT config at
// the credential-write commit, via SnapshotMatchesCurrent.
type AuthSnapshot struct {
	Name         string
	CanonicalURL string
	CASelector   string
	CABytes      string
	// New says the login creates the profile: it had no profile of that name
	// when it started, and none may appear before its write.
	New bool
	// ServerTrust says a new profile's CA is the trust of the profiles at its
	// server as the login found it (no --cacert and no certificate accepted
	// at the prompt): ServerKnown says there were profiles there, and their
	// CA must still be CASelector at the write. The write saves that CA for
	// every profile at the server, which would put back a CA another command
	// changed in the meantime.
	ServerTrust, ServerKnown bool
}

// SnapshotMatchesCurrent reports whether cfg still holds what snap recorded:
// for a profile that exists, its canonical URL and CA selector; for a new
// one, no profile of that name and, when its CA is the server's, the same
// trust at that server. Either way a path-valued selector's bytes are read
// again right now - never the stored selector string alone, which cannot see
// a file that rotated in place.
func SnapshotMatchesCurrent(cfg *config.Config, snap AuthSnapshot) bool {
	if snap.New {
		if _, ok := cfg.LookupEntry(snap.Name); ok {
			return false
		}
		if snap.ServerTrust {
			trust, _, ok, err := cfg.ServerTrustAt(snap.CanonicalURL)
			if err != nil || ok != snap.ServerKnown || (ok && trust.CA != snap.CASelector) {
				return false
			}
		}
	} else {
		cur, ok := cfg.LookupEntry(snap.Name)
		if !ok || cur.URL != snap.CanonicalURL || cur.CA != snap.CASelector {
			return false
		}
	}
	matches, _ := recheckBytes(snap.CanonicalURL, snap.CASelector, snap.CABytes, config.CASource{})
	return matches
}

// TLSPreflight performs the every-https-path TLS preflight: an
// unauthenticated GET against the same /rancherversion endpoint the
// version probe uses, built with caPEM as the trusted root (system roots
// when empty). Only the TLS handshake matters here - any response status
// proves the certificate verified. A classified certificate-verification
// failure returns tlstrust's structured TLS_TRUST error. Every other
// failure (DNS, connection refused, timeout - the server is unreachable for
// reasons that have nothing to do with certificate trust) is deliberately
// NOT surfaced as a failure here: that stays warn-only, folded into the
// min-version check's "cannot determine" posture.
func TLSPreflight(ctx context.Context, serverURL, caPEM string) (string, error) {
	v, err := provider.RancherVersion(ctx, config.Effective{URL: serverURL, CA: caPEM})
	if err != nil {
		if ce := tlstrust.Classify(err, ServerLabel(serverURL), time.Now(), tlstrust.Remedy{}); ce != nil {
			return "", ce
		}
		return "", nil
	}
	return v, nil
}

// ServerCandidates returns every configured server as a selectable
// candidate, sorted by name.
func ServerCandidates(cfg *config.Config) []clierr.Candidate {
	names := cfg.EntryNames()
	cands := make([]clierr.Candidate, 0, len(names))
	for _, n := range names {
		cands = append(cands, clierr.Candidate{ID: n, Name: n})
	}
	return cands
}

// ServerNotFound builds the NOT_FOUND error that `auth logout <name>` and
// `auth login <name>` return for an unknown server name: every currently
// configured server offered back as a selectable candidate, from one
// implementation.
func ServerNotFound(cfg *config.Config, name string) *clierr.Error {
	return clierr.New(clierr.CodeNotFound, "no profile named "+clierr.ShellQuote(name)).
		WithCandidates(ServerCandidates(cfg))
}

// ServerLabel renders the server as host[:port] with a scheme-default port
// omitted, the spelling the origin-attributed classifier uses, so the plain
// and provider login paths name the same server identically in a
// certificate error. Falls back to the URL's host, lowercased like the
// origin spelling, when the URL has no usable origin.
func ServerLabel(serverURL string) string {
	if u, err := neturl.Parse(serverURL); err == nil {
		if origin, oerr := httpx.OriginOf(u); oerr == nil {
			return origin.HostPort()
		}
	}
	return strings.ToLower(config.ServerHost(serverURL))
}
