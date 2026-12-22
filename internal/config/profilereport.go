package config

// CredentialSource is where a command run on a profile reads its
// credential from. The values are a closed list, CredentialSources.
type CredentialSource string

const (
	// CredentialStored is a login recorded in the keychain or the file store.
	CredentialStored CredentialSource = "stored"
	// CredentialHelper is the directory's credential helper, asked for the
	// credential on each read.
	CredentialHelper CredentialSource = "helper"
	// CredentialNone is a profile that is logged out or records no login.
	CredentialNone CredentialSource = "none"
	// CredentialFromToken is RANCHER_CLI_TOKEN, which replaces the profile's
	// credential for the run.
	CredentialFromToken CredentialSource = EnvToken
)

// CredentialSources is every value a CredentialSource may take.
var CredentialSources = []CredentialSource{CredentialStored, CredentialHelper, CredentialNone, CredentialFromToken}

// UserReport is the user a profile or plugin login records, as the output
// reports it: Name is nil when the login name is not known.
type UserReport struct {
	Kind string  `json:"kind"`
	ID   string  `json:"id"`
	Name *string `json:"name"`
}

// ReportUser is the user s records, or nil when it records none.
func ReportUser(s Server) *UserReport {
	if s.User == (User{}) {
		return nil
	}
	return &UserReport{Kind: s.User.Kind, ID: s.User.ID, Name: optional(s.User.Name)}
}

// TokenRefReport is a recorded token reference as the output reports it.
type TokenRefReport struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	UID  string `json:"uid,omitempty"`
}

// CredentialReport is the credential of a profile or plugin login as the
// output reports it, from the record and the store policy and without
// reading the credential: every key is present, nil where the record has
// no value. Helper is the credential helper's executable when Source is
// CredentialHelper.
type CredentialReport struct {
	Source     CredentialSource `json:"source"`
	Helper     *string          `json:"helper"`
	Provenance *string          `json:"provenance"`
	AuthConfig *string          `json:"authConfig"`
	TokenRef   *TokenRefReport  `json:"tokenRef"`
	ExpiresAt  *string          `json:"expiresAt"`
}

// CredentialSourceOf is the source a command run on s under the store
// policy reads its credential from, as the resolution decides it from the
// record and the policy, and the credential helper's executable for
// CredentialHelper: none for a logged-out record, the helper under an
// exec:<name> policy, stored for a recorded login, else none. It never
// gives CredentialFromToken, which the record cannot tell.
func CredentialSourceOf(s Server, policy string) (CredentialSource, string) {
	if s.LoggedOutAt != "" {
		return CredentialNone, ""
	}
	if helper, ok := HelperExecutable(policy); ok {
		return CredentialHelper, helper
	}
	if s.Provenance != "" || s.TokenRef != nil {
		return CredentialStored, ""
	}
	return CredentialNone, ""
}

// ReportCredential is the credential report of s under the store policy.
func ReportCredential(s Server, policy string) CredentialReport {
	source, helper := CredentialSourceOf(s, policy)
	r := CredentialReport{
		Source: source, Helper: optional(helper), Provenance: optional(string(s.Provenance)),
		AuthConfig: optional(s.AuthConfig), ExpiresAt: optional(s.CredentialExpiresAt),
	}
	if s.TokenRef != nil {
		r.TokenRef = &TokenRefReport{Kind: string(s.TokenRef.Kind), Name: s.TokenRef.Name, UID: s.TokenRef.UID}
	}
	return r
}

// TokenCredentialReport is the credential report of a run whose credential
// is RANCHER_CLI_TOKEN: the record's values are not the credential's and
// are nil.
func TokenCredentialReport() CredentialReport {
	return CredentialReport{Source: CredentialFromToken}
}

// optional is v, or nil for an empty v.
func optional(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}
