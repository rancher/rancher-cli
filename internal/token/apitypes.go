package token

import (
	"net/http"

	"github.com/rancher/rancher-cli/internal/config"
)

// Local type definitions extracted from github.com/rancher/rancher/pkg to avoid
// pulling in norman, fleet, wrangler, lasso, and the entire operator tree.
// These types are wire-compatible with the Rancher server API responses.

// Token represents an authentication token returned by Rancher login endpoints.
// Only the fields used by this package are defined.
type Token struct {
	Token     string `json:"token,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`

	// noDiskCache, when set, forbids writing this token to the on-disk
	// exec-credential cache: it marks a credential the backing store
	// guarantees only in memory (a credential-helper short-lived token served
	// through the legacy pre-ext.cattle.io fallback). It is never serialized.
	noDiskCache bool
	// fresh is set when this invocation created the token: the direct
	// endpoint wait runs for it and cancellation revokes it. Never
	// serialized.
	fresh *freshToken
	// binding is what a cache record for this credential is written with:
	// the profile or kubectl login it belongs to and its cache binding id, both
	// read in the same config load that produced the credential. It travels
	// with the token rather than being looked up at the cache write, where a
	// second load could pair this credential with the id of a login that
	// replaced it since. Never serialized.
	binding config.CacheBinding
	// loginToken is the login token the call that built this Token holds:
	// the stored login, or the login the call created. The install id
	// request carries it, never the token handed to kubectl. Empty when the
	// call holds none. Kept in memory only and never serialized.
	loginToken string
	// loginClient is the client loginToken may be sent over: the one the
	// call sent it over already. Set wherever loginToken is set. Never
	// serialized.
	loginClient *http.Client
	// loginIsNew is set when this call created or replaced the login in
	// loginToken: the install id is then asked for again whatever failure
	// the server's facts file holds. Never serialized.
	loginIsNew bool
	// storedName and storedEntry are the login entry the token comes from,
	// set where the stored login token itself is the credential (fresh is
	// then nil) and where a token is created from the stored login: the
	// sign-in command that replaces the stored login uses them. Never
	// serialized.
	storedName  string
	storedEntry config.Server
}

// recordBinding is the binding the token's cache record is written under:
// the token's own binding, naming the token and its owner when this
// invocation created it, so a later delete of the record can revoke it. A
// token the invocation did not create - the stored login served as is -
// is never named.
func (t Token) recordBinding() config.CacheBinding {
	if t.fresh == nil || t.fresh.create.Outcome != CreateKnown || t.fresh.create.Ref == nil {
		return t.binding
	}
	return t.binding.WithCreatedToken(t.fresh.create.Ref, t.fresh.create.UserID)
}

// AuthProvider is the base provider type; GetType satisfies the typedProvider interface.
type AuthProvider struct {
	Type string `json:"type"`
	// ID is the name of the entry's auth config in the server's list
	// ("local", "corp-ldap"); --auth-provider takes it, and the login
	// request sends it as configName.
	ID string `json:"id,omitempty"`
}

func (a *AuthProvider) GetType() string {
	return a.Type
}

func (a *AuthProvider) GetID() string {
	return a.ID
}

// OAuthEndpoint contains the endpoints needed for an OAuth exchange.
type OAuthEndpoint struct {
	AuthURL       string `json:"authUrl,omitempty"`
	DeviceAuthURL string `json:"deviceAuthUrl,omitempty"`
	TokenURL      string `json:"tokenUrl,omitempty"`
}

// OAuthProvider contains the OAuth configuration of the AuthProvider.
type OAuthProvider struct {
	ClientID      string   `json:"clientId"`
	Scopes        []string `json:"scopes"`
	OAuthEndpoint `json:",inline"`
}

// AzureADProvider represents an Azure AD authentication provider.
type AzureADProvider struct {
	AuthProvider  `json:",inline"`
	OAuthProvider `json:",inline"`
}

// LocalProvider represents the local authentication provider.
type LocalProvider struct {
	AuthProvider `json:",inline"`
}
