package token

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
)

type TokenKind = clierr.TokenKind
type TokenRef = clierr.TokenRef

// TokenKey is a token's kind and name, without the uid.
type TokenKey = clierr.TokenKey
type CreateOutcome = clierr.CreateOutcome
type RevokeOutcome = clierr.RevokeOutcome
type RevokeResult = clierr.RevokeResult
type Provenance = clierr.Provenance

const (
	TokenKindExt = clierr.TokenKindExt
	TokenKindV3  = clierr.TokenKindV3

	CreateNotAttempted = clierr.CreateNotAttempted
	CreateNotCreated   = clierr.CreateNotCreated
	CreateKnown        = clierr.CreateKnown
	CreateUnidentified = clierr.CreateUnidentified
	CreateUnknown      = clierr.CreateUnknown

	ResultRevoked       = clierr.ResultRevoked
	ResultAlreadyGone   = clierr.ResultAlreadyGone
	ResultFailed        = clierr.ResultFailed
	ResultNotAttempted  = clierr.ResultNotAttempted
	ResultNotApplicable = clierr.ResultNotApplicable
	ResultUnknown       = clierr.ResultUnknown

	ProvenanceDerived       = clierr.ProvenanceDerived
	ProvenanceLegacySession = clierr.ProvenanceLegacySession
	ProvenanceUserSupplied  = clierr.ProvenanceUserSupplied
)

// NewOperationMarker returns 12 lowercase hex characters from crypto/rand:
// a non-secret identity for one login operation, embedded in the
// description of every token the operation creates so a leftover can be
// found by listing tokens.
func NewOperationMarker() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", flowErrorf("generating the operation marker: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// TokenDescription renders the description every token this operation
// creates carries.
func TokenDescription(host, marker string) string {
	return fmt.Sprintf("%s [op:%s]", clierr.LoginDescription(host), marker)
}

var v3NameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// TokenRefFromValidatedBearer derives a token's resource name from a
// bearer. It exists for one caller: the SAML authtokens flow, whose
// response carries only the encrypted bearer. It requires exactly one non-empty name:secret
// split and a valid object name; anything else reports false and the
// token stays unidentified.
func TokenRefFromValidatedBearer(kind TokenKind, bearer string) (TokenRef, bool) {
	name, secret, ok := strings.Cut(bearer, ":")
	if !ok || name == "" || secret == "" || strings.Contains(secret, ":") || !v3NameRE.MatchString(name) {
		return TokenRef{}, false
	}
	return TokenRef{Kind: kind, Name: name}, true
}

// usableBearer reports whether bearer may be used as the credential for the
// token the response named. It requires exactly one name:secret split with
// a non-empty secret and an embedded name equal to name; ext bearers carry
// the ext/ prefix before the name. It only compares: the resource name is
// always taken from response metadata, never from the bearer.
func usableBearer(kind TokenKind, name, bearer string) bool {
	embedded, secret, ok := strings.Cut(bearer, ":")
	if !ok || secret == "" || strings.Contains(secret, ":") {
		return false
	}
	if kind == TokenKindExt {
		embedded, ok = strings.CutPrefix(embedded, "ext/")
		if !ok {
			return false
		}
	}
	return embedded != "" && embedded == name
}

// CreateResult is what one token create left behind, as far as the client
// can tell. It is filled on the error path too: Ref and Outcome may
// identify a committed resource whose bearer failed validation.
type CreateResult struct {
	Outcome CreateOutcome
	// Kind is the created token's kind when it is known independently of a
	// name: the derived token create endpoint creates only ext tokens, the SAML authtokens
	// flow only v3 tokens, and a recognized login body declares its shape. Empty when
	// a login response was lost or unrecognizable: the token may then be of
	// either kind.
	Kind      TokenKind
	Ref       *TokenRef
	Bearer    string // usable bearer, or ""
	ExpiresAt string
	Marked    bool
	CreatedAt string
	// UserID is the owner the create response reported (ext spec.userID, v3
	// userId); empty when the response carried none.
	UserID string
	// AuthConfig is the name of the auth config the token was made through,
	// as the principal of an ext create response named it; empty when the
	// response carried none or an unreadable one, and for a v3 create, whose
	// provider name can equal another auth config's name.
	AuthConfig string
	// LoginName is the user's login name as the principal of an ext create
	// response reported it (spec.userPrincipal.loginName); empty when the
	// response carried none, and for a v3 create, whose principal is printed
	// as a Go map and is not read.
	LoginName string
	// ClusterName is the scope the response reported (ext spec.clusterName,
	// v3 clusterId), for the fail-closed check.
	ClusterName string
	// CreatedTS and TTL are the v3 answer's createdTS (epoch milliseconds)
	// and ttl (milliseconds); zero when the answer carried none or the kind
	// is not v3. Only a Norman create answer carries them: Rancher answers it
	// with an empty expiresAt, and createV3ClusterToken computes the expiry
	// from these two fields. The login path never reads them.
	CreatedTS int64
	TTL       int64
	// Sent is true when the create request was sent whole, as
	// httpx.TraceWrite reports it.
	Sent bool
}

// mayHaveApplied reports whether a response with status and body, to a write
// request the CLI sent whole, leaves open whether the server applied it: a
// 502 or a 504 with any body, or a 500 or a 503 whose body is not a
// Kubernetes Status. A proxy in front of Rancher or Kubernetes sends such a
// response when the request may have reached the server. Rancher's own
// /v1-public/login, /v1/logout and /v3/tokens never respond with a Kubernetes
// Status: every 500 or 503 from them reads as unknown, a logout refused by a
// provider set to forced single logout included. Every other status is the
// server's own response and says what it did. These are the responses the
// cluster client reads as an unknown result of a write.
func mayHaveApplied(method string, status int, body []byte) bool {
	switch status {
	case http.StatusBadGateway, http.StatusGatewayTimeout:
		return true
	case http.StatusInternalServerError, http.StatusServiceUnavailable:
		return clierr.NotAKubernetesStatus(clierr.ResponseError(method, status, body))
	}
	return false
}

// classifyCreate applies only to the POST requests that perform a token
// create (the login body for basic and OAuth, and the ext derived token create); the SAML
// authtokens flow has no create response and takes a different path. sent
// is whether the request was sent whole: a request that was not sent whole
// left nothing on the server. A status that arrived decides, whether or not its
// body could be read (err then says why it could not).
func classifyCreate(resp *http.Response, body []byte, err error, sent bool, createdAt string, marked bool, kind TokenKind) CreateResult {
	r := CreateResult{Outcome: CreateUnknown, Kind: kind, Marked: marked, CreatedAt: createdAt, Sent: sent}
	if resp == nil {
		if !sent {
			r.Outcome = CreateNotAttempted
		}
		return r
	}
	// The status is classified before the shape: an error body establishes
	// no token shape. A status that leaves open whether the server created
	// the token stays unknown, of unknown kind; any other non-2xx status says
	// it created none, whatever the body or kind.
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		if !mayHaveApplied(http.MethodPost, resp.StatusCode, body) {
			r.Outcome = CreateNotCreated
		}
		return r
	}
	if err != nil {
		return r // a 2xx whose body could not be read: no name to read
	}
	if kind == "" {
		return r // a 2xx that established no shape: unknown, of unknown kind, no bearer to read
	}
	var probe map[string]json.RawMessage
	if json.Unmarshal(body, &probe) != nil {
		return r // unreadable 2xx: the create may have committed
	}
	name, bearer, expires := extractIdentity(kind, probe)
	r.ExpiresAt = expires
	r.UserID, r.ClusterName = extractOwnerAndScope(kind, probe)
	r.AuthConfig = extractAuthConfig(kind, probe)
	r.LoginName = extractLoginName(kind, probe)
	if kind == TokenKindV3 {
		r.CreatedTS, r.TTL = extractCreatedTSAndTTL(probe)
	}
	switch {
	case name != "":
		r.Ref = &TokenRef{Kind: kind, Name: name, UID: extractUID(kind, probe)}
		r.Outcome = CreateKnown
		if usableBearer(kind, name, bearer) {
			r.Bearer = bearer
		}
	default:
		r.Outcome = CreateUnidentified
	}
	return r
}

// LoginResponseShape reads which token kind a /v1-public/login body
// describes, and whether it describes one at all. An ext.cattle.io/v1
// object of kind Token is an ext token; a body with no apiVersion that
// carries a token or id field is the v3 Norman token; anything else
// (unreadable JSON, a foreign apiVersion, an ext object of another kind, an
// empty body) establishes no shape and the kind stays unknown. Supported
// Rancher versions answer login with a v3 token; Rancher v2.17 answers with
// an ext Token (rancher/rancher#55988). The kind is a fact of the response,
// never of the request, and the absence of a readable response proves
// nothing.
func LoginResponseShape(body []byte) (kind TokenKind, recognized bool) {
	var hdr struct {
		APIVersion string          `json:"apiVersion"`
		Kind       string          `json:"kind"`
		Token      json.RawMessage `json:"token"`
		ID         json.RawMessage `json:"id"`
	}
	if json.Unmarshal(body, &hdr) != nil {
		return "", false
	}
	switch {
	case hdr.APIVersion == "ext.cattle.io/v1" && hdr.Kind == "Token":
		return TokenKindExt, true
	case hdr.APIVersion == "" && (jsonPresent(hdr.Token) || jsonPresent(hdr.ID)):
		return TokenKindV3, true
	}
	return "", false
}

// jsonPresent reports whether a raw JSON field was present with a value: a
// missing field and a literal null both establish nothing.
func jsonPresent(raw json.RawMessage) bool {
	return len(raw) > 0 && string(raw) != "null"
}

// extractOwnerAndScope reads the owner and the cluster scope the two
// response shapes carry: spec.userID and spec.clusterName on an ext Token,
// userId and clusterId on a v3 body. Absent fields are empty; nothing is
// inferred from the bearer or the id.
func extractOwnerAndScope(kind TokenKind, probe map[string]json.RawMessage) (userID, cluster string) {
	str := func(raw json.RawMessage) string {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	if kind == TokenKindExt {
		var spec struct {
			UserID      string `json:"userID"`
			ClusterName string `json:"clusterName"`
		}
		_ = json.Unmarshal(probe["spec"], &spec)
		return spec.UserID, spec.ClusterName
	}
	return str(probe["userId"]), str(probe["clusterId"])
}

// extractAuthConfig reads the auth config an ext token was made through from
// the response's spec.userPrincipal.name; a v3 response gives none.
func extractAuthConfig(kind TokenKind, probe map[string]json.RawMessage) string {
	if kind != TokenKindExt {
		return ""
	}
	var spec struct {
		UserPrincipal struct {
			Name string `json:"name"`
		} `json:"userPrincipal"`
	}
	_ = json.Unmarshal(probe["spec"], &spec)
	return authConfigOfPrincipal(spec.UserPrincipal.Name)
}

// extractLoginName reads the login name an ext token's principal carries in
// spec.userPrincipal.loginName; a v3 response gives none.
func extractLoginName(kind TokenKind, probe map[string]json.RawMessage) string {
	if kind != TokenKindExt {
		return ""
	}
	var spec struct {
		UserPrincipal struct {
			LoginName string `json:"loginName"`
		} `json:"userPrincipal"`
	}
	_ = json.Unmarshal(probe["spec"], &spec)
	return spec.UserPrincipal.LoginName
}

// authConfigOfPrincipal is the auth config named by the prefix of a
// principal name, which Rancher writes as <auth config>_<type>://<id>, and
// as local://<id> for the local auth config. Anything that does not parse
// that way, or names an empty auth config, gives "": the principal's
// provider is never a substitute, since a provider name can equal the name
// of another auth config.
func authConfigOfPrincipal(name string) string {
	head, _, ok := strings.Cut(name, ":")
	if !ok {
		return ""
	}
	config, _, hasType := strings.Cut(head, "_")
	switch {
	case hasType:
		return config
	case head == "local":
		return "local"
	}
	return ""
}

// maxCreatedExpiryMs is the latest expiry, in epoch milliseconds, the client
// computes for a created token: 9999-12-31T23:59:59Z, the last year the
// cache record's RFC 3339 expiry can hold.
const maxCreatedExpiryMs = 253402300799000

// extractCreatedTSAndTTL reads the v3 answer's createdTS and ttl as integers:
// epoch milliseconds and milliseconds. A field that is absent or not an
// integer reads as zero.
func extractCreatedTSAndTTL(probe map[string]json.RawMessage) (createdTS, ttl int64) {
	_ = json.Unmarshal(probe["createdTS"], &createdTS)
	_ = json.Unmarshal(probe["ttl"], &ttl)
	return createdTS, ttl
}

// computedExpiry is the RFC 3339 UTC expiry that a create answer's createdTS
// plus ttl gives, as Rancher computes it for the token it has created. It is
// empty when either is not positive or the sum would be later than the year
// 9999 or overflow.
func computedExpiry(createdTS, ttl int64) string {
	if createdTS <= 0 || ttl <= 0 || ttl > maxCreatedExpiryMs-createdTS {
		return ""
	}
	return time.UnixMilli(createdTS + ttl).UTC().Format(time.RFC3339)
}

// extractUID reads metadata.uid of an ext Token response. A v3 response has no
// uid the CLI records, and an absent or unreadable one reads as empty.
func extractUID(kind TokenKind, probe map[string]json.RawMessage) string {
	if kind != TokenKindExt {
		return ""
	}
	var meta struct {
		UID string `json:"uid"`
	}
	_ = json.Unmarshal(probe["metadata"], &meta)
	return meta.UID
}

// extractIdentity reads the resource name, bearer, and expiry from the two
// response shapes the CLI receives: an ext Token object (metadata.name,
// status.bearerToken, status.expiresAt) and the v3 login response (id,
// token, expiresAt). One shape per kind; there is no cross-shape fallback.
func extractIdentity(kind TokenKind, probe map[string]json.RawMessage) (name, bearer, expires string) {
	str := func(raw json.RawMessage) string {
		var s string
		_ = json.Unmarshal(raw, &s)
		return s
	}
	if kind == TokenKindExt {
		var meta struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(probe["metadata"], &meta)
		var status struct {
			Bearer  string `json:"bearerToken"`
			Expires string `json:"expiresAt"`
		}
		_ = json.Unmarshal(probe["status"], &status)
		return meta.Name, status.Bearer, status.Expires
	}
	return str(probe["id"]), str(probe["token"]), str(probe["expiresAt"])
}
