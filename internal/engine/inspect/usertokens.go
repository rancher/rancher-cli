package inspect

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/output"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// userTokenLimit is how many tokens of one kind inspect user lists; a user can
// have hundreds, and the total says how many exist.
const userTokenLimit = 25

// userToken is one token of a user. It has the fields that say what the token
// is for and whether it still works. It never has the token's value, its hash
// or any other credential field of the object.
type userToken struct {
	Name         string `json:"name"`
	Description  string `json:"description,omitempty"`
	Kind         string `json:"kind,omitempty"`
	AuthProvider string `json:"authProvider,omitempty"`
	ClusterName  string `json:"clusterName,omitempty"`
	Enabled      bool   `json:"enabled"`
	Expired      bool   `json:"expired"`
	ExpiresAt    string `json:"expiresAt,omitempty"`
	LastUsedAt   string `json:"lastUsedAt,omitempty"`

	// neverExpires is true for a token that has no expiry: no ttl for a v3
	// token, no expiresAt for an ext.cattle.io token. It is for the text only.
	neverExpires bool
}

// userTokenList is the tokens of one kind: userTokenLimit of them in the order
// of their names, and the number the user has.
type userTokenList struct {
	Total int         `json:"total"`
	Items []userToken `json:"items"`
}

// tokensResult is data.tokens. Each field is nil (omitted) exactly when its
// list failed or, for the ext.cattle.io kind, when Rancher would list only the
// caller's own tokens; a non-nil list with no items is a kind the user has no
// tokens of.
type tokensResult struct {
	Token           *userTokenList `json:"token,omitempty"`
	ManagementToken *userTokenList `json:"managementToken,omitempty"`
}

// tokenFieldPaths are the paths of the fields of one token kind. The
// ext.cattle.io Token keeps them under spec and status, the
// management.cattle.io v3 Token at the root of the object. A nil path is a
// field the kind has no counterpart of. A kind with an expired path reads that
// field. A kind with a ttl path and no expired path works the field out from
// the ttl and the creation time, as Rancher does for its API; it never reads
// the stored field of that kind.
type tokenFieldPaths struct {
	description, kind, authProvider, clusterName, enabled, expired, ttl, expiresAt, lastUsedAt []string
}

var extTokenPaths = tokenFieldPaths{
	description: []string{"spec", "description"},
	kind:        []string{"spec", "kind"},
	clusterName: []string{"spec", "clusterName"},
	enabled:     []string{"spec", "enabled"},
	expired:     []string{"status", "expired"},
	expiresAt:   []string{"status", "expiresAt"},
	lastUsedAt:  []string{"status", "lastUsedAt"},
}

var managementTokenPaths = tokenFieldPaths{
	description:  []string{"description"},
	authProvider: []string{"authProvider"},
	clusterName:  []string{"clusterName"},
	enabled:      []string{"enabled"},
	ttl:          []string{"ttl"},
	expiresAt:    []string{"expiresAt"},
	lastUsedAt:   []string{"lastUsedAt"},
}

func tokenString(obj *unstructured.Unstructured, path []string) string {
	if path == nil {
		return ""
	}
	v, _, _ := unstructured.NestedString(obj.Object, path...)
	return v
}

// tokenTTL is the ttl (milliseconds in the object) of a token at ttlPath, or 0
// when it has none.
func tokenTTL(obj *unstructured.Unstructured, ttlPath []string) time.Duration {
	v, found, _ := unstructured.NestedFieldNoCopy(obj.Object, ttlPath...)
	if !found {
		return 0
	}
	switch n := v.(type) {
	case int64:
		return time.Duration(n) * time.Millisecond
	case float64:
		return time.Duration(n) * time.Millisecond
	}
	return 0
}

// ttlExpired reports whether a token whose ttl (milliseconds) is set has lived
// that long since its creation, the rule of Rancher's v3 Token (GetIsExpired):
// a ttl of 0 never expires. The stored expired field of a v3 token is never
// read: Rancher gives this value in its API responses.
func ttlExpired(obj *unstructured.Unstructured, ttlPath []string, now time.Time) bool {
	ttl := tokenTTL(obj, ttlPath)
	if ttl == 0 {
		return false
	}
	return now.Sub(obj.GetCreationTimestamp().Time) >= ttl
}

// userTokenFrom reads the fields of userToken from one token object, at time
// now. An absent enabled field means enabled, as it does in Rancher.
func userTokenFrom(obj *unstructured.Unstructured, p tokenFieldPaths, now time.Time) userToken {
	t := userToken{
		Name:         obj.GetName(),
		Description:  tokenString(obj, p.description),
		Kind:         tokenString(obj, p.kind),
		AuthProvider: tokenString(obj, p.authProvider),
		ClusterName:  tokenString(obj, p.clusterName),
		Enabled:      true,
		ExpiresAt:    tokenString(obj, p.expiresAt),
		LastUsedAt:   tokenString(obj, p.lastUsedAt),
	}
	if v, found, _ := unstructured.NestedBool(obj.Object, p.enabled...); found {
		t.Enabled = v
	}
	t.neverExpires = t.ExpiresAt == "" && (p.ttl == nil || tokenTTL(obj, p.ttl) == 0)
	switch {
	case p.expired != nil:
		t.Expired, _, _ = unstructured.NestedBool(obj.Object, p.expired...)
	case p.ttl != nil:
		t.Expired = ttlExpired(obj, p.ttl, now)
	}
	return t
}

// userTokenKind is one kind of token inspect user lists: the row it reads, the
// degraded section and text header that name it, where its fields are, and its
// place in the result. ownOnly is true for a kind whose server lists only the
// caller's own tokens unless the caller may list every resource.
type userTokenKind struct {
	key, section, header string
	paths                tokenFieldPaths
	in                   func(*tokensResult) **userTokenList
	ownOnly              bool
}

// listAll is the command that lists every token of the kind of one user.
func (k userTokenKind) listAll(userID string) clierr.Command {
	if k.key == "managementtoken" {
		return clierr.NewCommand("get management-tokens").FlagValue("--user", userID)
	}
	return clierr.NewCommand("get tokens").FlagValue("--user", userID)
}

// userTokenKinds is the two kinds in the order the result and the text show
// them. It is a function: a command built here is not a package-level value.
func userTokenKinds() []userTokenKind {
	return []userTokenKind{
		{"token", sectionToken, "TOKEN", extTokenPaths,
			func(r *tokensResult) **userTokenList { return &r.Token }, true},
		{"managementtoken", sectionManagementToken, "MANAGEMENT-TOKEN", managementTokenPaths,
			func(r *tokensResult) **userTokenList { return &r.ManagementToken }, false},
	}
}

// ownTokensOnlyMessage is why the ext.cattle.io tokens of another user are not
// listed for a caller who may not list every resource.
const ownTokensOnlyMessage = "Rancher lists only your own ext.cattle.io tokens because you may not list every resource; " +
	"the tokens of another user cannot be read"

// callerUsername is the username the server reports for the caller.
func callerUsername(ctx context.Context, c engine.ClusterClient) (string, error) {
	gvk, ok := engine.ReviewGVK(engine.ReviewSelfSubjectIdentity)
	if !ok {
		return "", clierr.New(clierr.CodeGeneric, "internal error: no review kind for the caller's identity")
	}
	review := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": gvk.Group + "/" + gvk.Version, "kind": gvk.Kind, "spec": map[string]any{},
	}}
	obj, err := postSelfReview(ctx, c, engine.ReviewSelfSubjectIdentity, review)
	if err != nil {
		return "", err
	}
	name, _, _ := unstructured.NestedString(obj.Object, "status", "userInfo", "username")
	return name, nil
}

// callerMayListEveryResource asks the server whether the caller may list every
// resource: the question the ext.cattle.io token store asks to decide whether
// to list the tokens of every user or only the caller's own.
func callerMayListEveryResource(ctx context.Context, c engine.ClusterClient) (bool, error) {
	gvk, ok := engine.ReviewGVK(engine.ReviewSelfSubjectAccess)
	if !ok {
		return false, clierr.New(clierr.CodeGeneric, "internal error: no review kind for an access review")
	}
	review := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": gvk.Group + "/" + gvk.Version, "kind": gvk.Kind,
		"spec": map[string]any{"resourceAttributes": map[string]any{"verb": "list", "resource": "*"}},
	}}
	obj, err := postSelfReview(ctx, c, engine.ReviewSelfSubjectAccess, review)
	if err != nil {
		return false, err
	}
	allowed, _, _ := unstructured.NestedBool(obj.Object, "status", "allowed")
	return allowed, nil
}

// postSelfReview posts one review and returns the review object the server
// sends back, or the error of a request that failed or was refused.
func postSelfReview(ctx context.Context, c engine.ClusterClient, kind engine.ReviewKind, review *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	resp, err := c.PostReview(ctx, engine.ReviewRequest{Kind: kind, Object: review})
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status > 299 || resp.Object == nil {
		if resp.Mapped != nil {
			return nil, resp.Mapped
		}
		return nil, clierr.New(clierr.CodeGeneric, "it responded with HTTP status "+strconv.Itoa(resp.Status))
	}
	return resp.Object, nil
}

// checkOwnTokensOnly returns nil when the list of a kind that lists only the
// caller's own tokens is the whole list of userID: when the user is the
// caller, or the caller may list every resource. Otherwise it returns the
// reason the list cannot be used. A review that fails returns its error: it is
// never taken as the caller's identity or as permission to list.
func checkOwnTokensOnly(ctx context.Context, mgmt engine.ClusterClient, userID string) error {
	caller, err := callerUsername(ctx, mgmt)
	if err != nil {
		return clierr.Wrap(err, "cannot ask the server who you are: "+clierr.From(err).Message)
	}
	if caller == userID {
		return nil
	}
	allowed, err := callerMayListEveryResource(ctx, mgmt)
	if err != nil {
		return clierr.Wrap(err, "cannot ask whether you may list every resource: "+clierr.From(err).Message)
	}
	if !allowed {
		return clierr.New(clierr.CodeRBAC, ownTokensOnlyMessage)
	}
	return nil
}

// collectUserTokens lists the tokens of one user of both kinds, each by the
// label its row names. A kind that cannot be read is left out and recorded in
// the degraded sections; the other kind still shows. A kind that lists only
// the caller's own tokens is left out the same way when the user is not the
// caller and the caller may not list every resource. The warnings name a kind
// that has more tokens than are listed.
func collectUserTokens(ctx context.Context, mgmt engine.ClusterClient, sec *sections, userID string) (tokensResult, []string, error) {
	var res tokensResult
	var warnings []string
	for _, kind := range userTokenKinds() {
		k, ok := kinds.ByKey(kind.key)
		if !ok || k.UserLabel == "" {
			panic("inspect: kind " + kind.key + " has no UserLabel")
		}
		var list *unstructured.UnstructuredList
		var err error
		if kind.ownOnly {
			err = checkOwnTokensOnly(ctx, mgmt, userID)
		}
		if err == nil {
			list, err = mgmt.List(ctx, k.GVR, "", k.UserLabel+"="+userID)
		}
		if err != nil {
			if herr := sec.Unavailable(kind.section, err); herr != nil {
				return tokensResult{}, nil, herr
			}
			continue
		}
		items := make([]userToken, 0, len(list.Items))
		now := time.Now()
		for i := range list.Items {
			items = append(items, userTokenFrom(&list.Items[i], kind.paths, now))
		}
		slices.SortFunc(items, func(a, b userToken) int { return cmp.Compare(a.Name, b.Name) })
		total := len(items)
		if total > userTokenLimit {
			items = items[:userTokenLimit]
			warnings = append(warnings, clierr.Text(k.Name+": "+strconv.Itoa(userTokenLimit)+" of "+strconv.Itoa(total)+
				" tokens listed", clierr.Lead("; list them all with: "), kind.listAll(userID)))
		}
		*kind.in(&res) = &userTokenList{Total: total, Items: items}
	}
	return res, warnings, nil
}

// renderTokens is the TOKENS block of the text: both kinds, each with its
// tokens, or none, or unavailable when its list failed.
func renderTokens(b *clierr.Builder, r userResult) {
	b.WriteString("\nTOKENS\n")
	for _, kind := range userTokenKinds() {
		list := *kind.in(&r.Tokens)
		switch {
		case list == nil:
			b.Printf("  %s: unavailable\n", clierr.Plain(kind.header))
		case len(list.Items) == 0:
			b.Printf("  %s: none\n", clierr.Plain(kind.header))
		default:
			b.Printf("  %s\n", clierr.Plain(kind.header))
			for _, t := range list.Items {
				renderTokenRow(b, t)
			}
			if list.Total > len(list.Items) {
				b.WriteString(clierr.Text(fmt.Sprintf("    %d of %d listed", len(list.Items), list.Total),
					clierr.Lead("; list them all with: "), kind.listAll(r.User.ID), "\n"))
			}
		}
	}
}

func renderTokenRow(b *clierr.Builder, t userToken) {
	b.Printf("    %s", output.FilterValue(t.Name))
	switch {
	case t.ExpiresAt != "":
		b.Printf("  expires %s", output.FilterValue(t.ExpiresAt))
	case t.neverExpires:
		b.WriteString("  no expiry")
	}
	if t.LastUsedAt != "" {
		b.Printf("  last used %s", output.FilterValue(t.LastUsedAt))
	}
	if t.ClusterName != "" {
		b.Printf("  cluster %s", output.FilterValue(t.ClusterName))
	}
	if t.Expired {
		b.WriteString("  [expired]")
	}
	if !t.Enabled {
		b.WriteString("  [disabled]")
	}
	if t.Description != "" {
		b.Printf("  %s", output.FilterValue(t.Description))
	}
	b.WriteString("\n")
}
