package inspect

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/projects"
	"github.com/rancher/rancher-cli/internal/engine/rbac"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/output/style"
	"github.com/rancher/rancher-cli/internal/runtime"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// systemPrincipalPrefix is Rancher's user-store hide-system predicate
// (user_store.go, "filter system users out of the api") - deliberately
// narrower than engine.IsSystemPrincipal ("system:"), which carries RBAC
// subject semantics for a different purpose. Mirrors kinds.go's user row
// SystemFilter.
var systemPrincipalPrefix = func() string {
	if k, ok := kinds.Lookup("user"); ok && k.SystemFilter != nil {
		return k.SystemFilter.Prefix
	}
	panic("user kind must declare SystemFilter")
}()

type userCmd struct {
	clients engine.ClusterClientFactory
	roots   engine.RootClientFactory
}

// NewInspectUser builds `inspect user <user>`: one document answering who a
// user is and what roles they hold everywhere - never what they can
// actually do (that is a permissions question, answered only by the server,
// out of scope here and everywhere else in this CLI today).
func NewInspectUser(clients engine.ClusterClientFactory, roots engine.RootClientFactory) runtime.Command {
	return &userCmd{clients: clients, roots: roots}
}

func (c *userCmd) Describe() runtime.Descriptor {
	k, _ := kinds.Lookup("user")
	return runtime.Descriptor{
		Name:    "inspect user",
		Aliases: k.Aliases,
		Usage:   "Inspect a user: id and names, groups, role bindings at global, cluster and project level, and tokens",
		Desc: degradedContractDesc +
			"Finding the user and reading it are required: the command fails when any of them fails; " +
			"every other section can be unavailable. " +
			"The argument accepts a user id, a username, or a user principal (local://<id>, <provider>_user://<id>). " +
			"An argument that is not a principal is matched by user id, then by username. " +
			"A display name is never matched: when the value is the display name of one or more users and the user id " +
			"or username of no user, the command fails with NOT_FOUND and lists those users with their user ids. " +
			"data.user carries id, username, displayName, enabled (true or false: a User with no enabled field " +
			"is enabled, which is Rancher's default for the field), principals, created, and system, " +
			"plus everything Rancher records per user in UserAttributes: groups (the group memberships " +
			"as Rancher last refreshed them, which also happens at login; a flat array of {principal, displayName, " +
			"provider}), lastLogin, lastRefresh and needsRefresh (when Rancher last refreshed the user's group " +
			"memberships, and whether they need a refresh), disableAfter and deleteAfter (per-user values that " +
			"override the disable-inactive-user-after and delete-inactive-user-after settings), and extra " +
			"(extra information for audit logs, listed by provider, then key, with a list of values for each key; " +
			"Rancher writes principalid and username today). " +
			"These fields are read together: when reading the UserAttributes fails for any reason other " +
			"than the object not existing (a user who has never logged in has none), all of them are left out " +
			"of the output - never shown as an empty list - and the failure is recorded in data.degraded; " +
			"on a successful read, an optional field that is left out was not set. " +
			"data.roles.{global,clusters,projects} lists the role bindings that exist for the user or any " +
			"of their group principals. They show which role bindings exist and do not say what the user can do; " +
			"only the server can answer that, and this command does not ask it. " +
			"Each row has the same fields as a member row in inspect cluster and inspect project " +
			"(principal, displayName, role, binding (the name of the GlobalRoleBinding, ClusterRoleTemplateBinding " +
			"or ProjectRoleTemplateBinding), and system); clusters and projects group the rows by cluster or project, " +
			"with a displayName when it can be looked up for that entry. A project entry has project, which is " +
			"<cluster id>:<project id> (the form --project takes), and cluster, the cluster id. " +
			"Roles can be bound to the user's groups; when reading the groups fails, all three role sections " +
			"are left out too (they could not be complete) and are recorded in data.degraded with groups. " +
			"data.tokens lists the user's tokens of both kinds: token (an ext.cattle.io Token, listed by get tokens) " +
			"and managementToken (a management.cattle.io v3 Token, listed by get management-tokens). " +
			"Each kind is {total, items}. total is how many tokens of that kind the user has; items lists 25 of them at most, " +
			"in the order of their names. A token has name, description, kind (ext.cattle.io only), " +
			"authProvider (v3 only), clusterName, enabled, expired, expiresAt and lastUsedAt. It never has the token's value. " +
			"expired of a v3 token is worked out from its ttl and creation time, as Rancher works it out for its API. " +
			"A kind that cannot be read is left out of data.tokens and recorded in data.degraded as token or managementToken; " +
			"a kind with no tokens has total 0 and an empty items list. " +
			"Rancher lists only your own ext tokens unless you may list every resource. " +
			"The command asks the server who you are and, for a user other than you, whether you may list every resource. " +
			"When you may not, or either question fails, token is left out and recorded in data.degraded, " +
			"with the code RBAC when you may not.",
		CommandType: runtime.ReadOnly,
		Args:        []runtime.ArgSpec{{Name: "user", Type: "string", Required: true, Desc: "id|username|principal"}},
		Auth:        true,
		Shape:       runtime.ShapeText,
	}
}

func (c *userCmd) Execute(ctx context.Context, in runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	rs, err := rbac.ResolveInspectUser(ctx, c.clients, in.Args()[0])
	if err != nil {
		return runtime.Result{}, err
	}
	mgmt, err := c.clients.Cluster(ctx, engine.LocalCluster)
	if err != nil {
		return runtime.Result{}, err
	}

	userKind, _ := kinds.Lookup("user")
	obj, err := mgmt.Get(ctx, userKind.GVR, "", rs.UserID)
	if err != nil {
		return runtime.Result{}, err
	}
	identity := userIdentityFrom(obj)

	sec := newSections(ctx, sectionGroups, sectionRolesGlobal, sectionRolesClusters, sectionRolesProjects, sectionToken, sectionManagementToken)

	groupPrincipals, blocked, err := userAttributes(ctx, steve.NewUserAttributes(steve.RootFactoryGetter(c.roots), mgmt), sec, rs.UserID, &identity)
	if err != nil {
		return runtime.Result{}, err
	}

	var roles rolesResult
	var extraWarnings []string
	if !blocked {
		var roleWarnings []string
		roles, roleWarnings, err = collectRoles(ctx, mgmt, steve.RootFactoryGetter(c.roots), sec, rs.UserID, rs.PrincipalIDs, groupPrincipals,
			roleDisplayNames(identity, rs.UserID, rs.PrincipalIDs, identity.Groups))
		if err != nil {
			return runtime.Result{}, err
		}
		extraWarnings = roleWarnings
	}

	tokens, tokenWarnings, err := collectUserTokens(ctx, mgmt, sec, rs.UserID)
	if err != nil {
		return runtime.Result{}, err
	}

	degraded, warnings := sec.Finalize()
	warnings = append(warnings, extraWarnings...)
	warnings = append(warnings, tokenWarnings...)
	result := userResult{User: identity, Roles: roles, Tokens: tokens, Degraded: degraded}
	text := renderUserText(result, rbac.OwnIdentitySet(rs.UserID, rs.PrincipalIDs))
	return runtime.Result{
		Kind:       "UserInspection",
		Data:       result,
		Text:       text.Marked(),
		StyledText: func(s style.Style) string { return styleUserText(text.WithoutMark(), s) },
		Warnings:   warnings,
	}, nil
}

// userAttributes reads the UserAttribute GET-BY-ID (never a list) through
// steve and fills identity's UserAttribute-sourced fields in place - one
// field list, no copy step to keep in sync. It returns the flat
// group-principal set the role collectors match against and whether
// the role sections are blocked. No object is a verified-empty user
// (never logged in): groups is a non-nil empty slice, every other
// field stays absent, role collectors run normally. Any other failure
// degrades groups (nil, omitted from the wire) AND blocks all three
// role collectors - their completeness is unknowable without the
// user's group principals, so a direct-only result would misrepresent
// a group-held-only user as verified-complete.
func userAttributes(ctx context.Context, attrs *steve.UserAttributes, sec *sections, userID string, identity *userIdentity) (groupPrincipals []string, blocked bool, err error) {
	obj, found, gerr := attrs.Get(ctx, userID)
	switch {
	case gerr == nil && !found:
		empty := []userGroup{}
		identity.Groups = &empty
		return nil, false, nil
	case gerr != nil:
		if herr := sec.Unavailable(sectionGroups, gerr); herr != nil {
			return nil, false, herr
		}
		if herr := sec.Blocked(sectionRolesGlobal, sectionGroups, gerr); herr != nil {
			return nil, false, herr
		}
		if herr := sec.Blocked(sectionRolesClusters, sectionGroups, gerr); herr != nil {
			return nil, false, herr
		}
		if herr := sec.Blocked(sectionRolesProjects, sectionGroups, gerr); herr != nil {
			return nil, false, herr
		}
		return nil, true, nil
	default:
		rows := parseUserAttributeGroups(obj)
		principals := make([]string, len(rows))
		for i, r := range rows {
			principals[i] = r.Principal
		}
		// lastLogin, disableAfter, and deleteAfter carry json tags on the
		// UserAttribute type; the untagged siblings (GroupPrincipals,
		// LastRefresh, NeedsRefresh, ExtraByProvider, UserName) serialize
		// under their Go field names - verified against a live server.
		identity.Groups = &rows
		identity.LastLogin, _, _ = unstructured.NestedString(obj.Object, "lastLogin")
		identity.LastRefresh, _, _ = unstructured.NestedString(obj.Object, "LastRefresh")
		if v, found, _ := unstructured.NestedBool(obj.Object, "NeedsRefresh"); found {
			identity.NeedsRefresh = &v
		}
		identity.DisableAfter, _, _ = unstructured.NestedString(obj.Object, "disableAfter")
		identity.DeleteAfter, _, _ = unstructured.NestedString(obj.Object, "deleteAfter")
		identity.Extra = parseUserAttributeExtra(obj)
		return principals, false, nil
	}
}

// parseUserAttributeExtra maps ExtraByProvider - per-provider audit
// extras, [provider → [key → values]] - dropping non-conforming leaves
// rather than failing the read. Rancher writes exactly two inner keys
// today (principalid, username); the map is passed through as-is so a
// future key surfaces without a CLI change.
func parseUserAttributeExtra(obj *unstructured.Unstructured) map[string]map[string][]string {
	raw, found, _ := unstructured.NestedMap(obj.Object, "ExtraByProvider")
	if !found || len(raw) == 0 {
		return nil
	}
	out := map[string]map[string][]string{}
	for provider, v := range raw {
		inner, ok := v.(map[string]any)
		if !ok {
			continue
		}
		for key, lv := range inner {
			list, ok := lv.([]any)
			if !ok {
				continue
			}
			values := make([]string, 0, len(list))
			for _, item := range list {
				if s, ok := item.(string); ok {
					values = append(values, s)
				}
			}
			if len(values) == 0 {
				continue
			}
			if out[provider] == nil {
				out[provider] = map[string][]string{}
			}
			out[provider][key] = values
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// parseUserAttributeGroups maps the shared rbac walk of GroupPrincipals
// into the composite's wire rows - flat, totally ordered (principal,
// provider), duplicates across providers retained (distinct provider
// caches, no merge or conflict logic).
func parseUserAttributeGroups(obj *unstructured.Unstructured) []userGroup {
	entries := rbac.GroupPrincipalEntries(obj)
	rows := make([]userGroup, len(entries))
	for i, e := range entries {
		rows[i] = userGroup{Principal: e.Principal, DisplayName: e.DisplayName, Provider: e.Provider}
	}
	return rows
}

// droppedScopeWarning names role bindings left out because the cluster or
// project they name is empty (a malformed binding with no projectName/namespace): the roles
// are real but unattributable to a scope - dropping them silently would
// misreport, merging them under a blank heading would be worse.
func droppedScopeWarning(scope string, bindings []string) []string {
	if len(bindings) == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%d %s role binding(s) left out because they name no %s: %s",
		len(bindings), scope, scope, strings.Join(bindings, ", "))}
}

// roleDisplayNames builds the enrichment map heldRow consumes: the user's
// own display name for every own-identity principal (and the id itself),
// and each group principal's cached display name - blanked when two
// provider caches disagree, never chosen arbitrarily (the same
// blank-on-disagreement rule ResolveMembers applies).
func roleDisplayNames(identity userIdentity, userID string, principalIDs []string, groups *[]userGroup) map[string]string {
	names := map[string]string{}
	if identity.DisplayName != "" {
		names[userID] = identity.DisplayName
		for _, p := range principalIDs {
			names[p] = identity.DisplayName
		}
	}
	if groups != nil {
		disagreed := map[string]bool{}
		for _, g := range *groups {
			if g.DisplayName == "" {
				continue
			}
			if seen, ok := names[g.Principal]; ok && seen != g.DisplayName {
				disagreed[g.Principal] = true
				continue
			}
			names[g.Principal] = g.DisplayName
		}
		for p := range disagreed {
			delete(names, p)
		}
	}
	return names
}

// collectRoles runs the three binding collectors sequentially - global,
// then clusters (with per-entry displayName enrichment), then projects
// (same enrichment) - so a caller cancellation during either enrichment
// aborts before the next collector issues a single request. Each collector
// degrades independently on its own list failure.
func collectRoles(ctx context.Context, mgmt engine.ClusterClient, get steve.Getter, sec *sections, userID string, principalIDs, groupPrincipals []string, displayNames map[string]string) (rolesResult, []string, error) {
	var roles rolesResult
	var warnings []string

	globalRows, err := rbac.HeldGlobalBindings(ctx, mgmt, userID, principalIDs, groupPrincipals, displayNames)
	switch {
	case err != nil:
		if herr := sec.Unavailable(sectionRolesGlobal, err); herr != nil {
			return rolesResult{}, nil, herr
		}
	default:
		roles.Global = &globalRows
	}

	clusterGroups, droppedClusters, err := rbac.HeldClusterBindings(ctx, mgmt, userID, principalIDs, groupPrincipals, displayNames)
	warnings = append(warnings, droppedScopeWarning("cluster", droppedClusters)...)
	switch {
	case err != nil:
		if herr := sec.Unavailable(sectionRolesClusters, err); herr != nil {
			return rolesResult{}, nil, herr
		}
	default:
		entries := make([]rolesCluster, 0, len(clusterGroups))
		for _, g := range clusterGroups {
			displayName, derr := clusterDisplayName(ctx, get, g.ID)
			if derr != nil {
				return rolesResult{}, nil, derr
			}
			entries = append(entries, rolesCluster{Cluster: g.ID, DisplayName: displayName, Roles: g.Rows})
		}
		roles.Clusters = &entries
	}

	projectGroups, droppedProjects, err := rbac.HeldProjectBindings(ctx, mgmt, userID, principalIDs, groupPrincipals, displayNames)
	warnings = append(warnings, droppedScopeWarning("project", droppedProjects)...)
	switch {
	case err != nil:
		if herr := sec.Unavailable(sectionRolesProjects, err); herr != nil {
			return rolesResult{}, nil, herr
		}
	default:
		entries := make([]rolesProject, 0, len(projectGroups))
		for _, g := range projectGroups {
			entry := rolesProject{Project: g.ID, Roles: g.Rows}
			if clusterID, projectID, found := projects.ReadStoredProjectName(g.ID); found && clusterID != "" && projectID != "" {
				displayName, derr := projectDisplayName(ctx, mgmt, clusterID, projectID)
				if derr != nil {
					return rolesResult{}, nil, derr
				}
				entry.Cluster, entry.DisplayName = clusterID, displayName
			}
			entries = append(entries, entry)
		}
		roles.Projects = &entries
	}

	return roles, warnings, nil
}

// clusterDisplayName is a best-effort per-entry steve GET: an id is never
// replaced by a display name, so an unreadable cluster silently omits
// DisplayName rather than failing the section. Caller cancellation
// propagates - enrichment never swallows ctx.Err() or keeps issuing
// requests after cancellation.
func clusterDisplayName(ctx context.Context, get steve.Getter, clusterID string) (string, error) {
	obj, err := steve.GetCluster(ctx, get, clusterID)
	if err != nil {
		if lookupCanceled(ctx, err) {
			return "", err
		}
		return "", nil
	}
	name, _, _ := unstructured.NestedString(obj.Object, "spec", "displayName")
	return name, nil
}

// projectDisplayName is clusterDisplayName's project sibling: same
// silent-omission and cancellation-propagation contract.
func projectDisplayName(ctx context.Context, mgmt engine.ClusterClient, clusterID, projectID string) (string, error) {
	projectKind, _ := kinds.Lookup("project")
	obj, err := mgmt.Get(ctx, projectKind.GVR, clusterID, projectID)
	if err != nil {
		if lookupCanceled(ctx, err) {
			return "", err
		}
		return "", nil
	}
	name, _, _ := unstructured.NestedString(obj.Object, "spec", "displayName")
	return name, nil
}

// userIdentityFrom reads exactly what the User CRD exposes at its root
// (norman-style: no spec/status nesting). Enabled is always written, true
// or false, on the wire and in the text: a User with no enabled field is
// enabled (Rancher's default for the field, and what User.GetEnabled returns);
// only an explicit false is disabled. System is the
// user-store hide-system predicate (system:// principal), deliberately
// narrower than the RBAC-facing engine.IsSystemPrincipal.
func userIdentityFrom(obj *unstructured.Unstructured) userIdentity {
	displayName, _, _ := unstructured.NestedString(obj.Object, "displayName")
	username, _, _ := unstructured.NestedString(obj.Object, "username")
	principals, _, _ := unstructured.NestedStringSlice(obj.Object, "principalIds")
	if principals == nil {
		principals = []string{}
	}
	enabled := true
	if v, found, _ := unstructured.NestedBool(obj.Object, "enabled"); found {
		enabled = v
	}
	return userIdentity{
		ID:          obj.GetName(),
		Username:    username,
		DisplayName: displayName,
		Enabled:     enabled,
		Principals:  principals,
		Created:     obj.GetCreationTimestamp().UTC().Format(time.RFC3339),
		System:      slices.ContainsFunc(principals, func(p string) bool { return strings.HasPrefix(p, systemPrincipalPrefix) }),
	}
}

// userGroup is one row of the groups flat array: a group principal from
// one provider's UserAttributes cache.
type userGroup struct {
	Principal   string `json:"principal"`
	DisplayName string `json:"displayName,omitempty"`
	Provider    string `json:"provider"`
}

// userIdentity is data.user. Groups and every field after it come from
// the same UserAttributes collector and share its tri-state: Groups nil
// (omitted) means degraded, in which case the rest are also omitted -
// never a fabricated absence. LastRefresh/NeedsRefresh describe the
// group-sync cache; DisableAfter/DeleteAfter are per-user inactivity
// overrides; Extra is Rancher's per-provider audit extras
// ([provider → [key → values]], principalid and username today).
type userIdentity struct {
	ID           string                         `json:"id"`
	Username     string                         `json:"username"`
	DisplayName  string                         `json:"displayName,omitempty"`
	Enabled      bool                           `json:"enabled"`
	Principals   []string                       `json:"principals"`
	Created      string                         `json:"created"`
	System       bool                           `json:"system,omitempty"`
	Groups       *[]userGroup                   `json:"groups,omitempty"`
	LastLogin    string                         `json:"lastLogin,omitempty"`
	LastRefresh  string                         `json:"lastRefresh,omitempty"`
	NeedsRefresh *bool                          `json:"needsRefresh,omitempty"`
	DisableAfter string                         `json:"disableAfter,omitempty"`
	DeleteAfter  string                         `json:"deleteAfter,omitempty"`
	Extra        map[string]map[string][]string `json:"extra,omitempty"`
}

// rolesCluster and rolesProject are one scope-instance entry: the stable
// scope id is never replaced by DisplayName, only accompanied by it.
type rolesCluster struct {
	Cluster     string           `json:"cluster"`
	DisplayName string           `json:"displayName,omitempty"`
	Roles       []rbac.MemberRow `json:"roles"`
}

type rolesProject struct {
	Project     string           `json:"project"`
	Cluster     string           `json:"cluster,omitempty"`
	DisplayName string           `json:"displayName,omitempty"`
	Roles       []rbac.MemberRow `json:"roles"`
}

// rolesResult is data.roles. Each field is nil (omitted) exactly when its
// collector failed or was blocked by a failed groups read; a non-nil
// pointer to an empty slice is a verified-empty section.
type rolesResult struct {
	Global   *[]rbac.MemberRow `json:"global,omitempty"`
	Clusters *[]rolesCluster   `json:"clusters,omitempty"`
	Projects *[]rolesProject   `json:"projects,omitempty"`
}

// userResult is `inspect user`'s payload; the default rendering is
// renderUserText.
type userResult struct {
	User     userIdentity     `json:"user"`
	Roles    rolesResult      `json:"roles"`
	Tokens   tokensResult     `json:"tokens"`
	Degraded []sectionOutcome `json:"degraded,omitempty"`
}

// renderUserText is the default rendering: an IDENTITY block, a GROUPS
// block, a tri-state ROLE BINDINGS block per collector, then a TOKENS block.
// renderUserText receives the RESOLVE-TIME own-identity set - the same
// snapshot heldRow classified against - never a set rebuilt from the
// identity section's own, later Get: two reads of the same user can
// disagree (a concurrent IdP login changing principalIds) and a rebuilt
// set would mislabel a direct row as group-held.
func renderUserText(r userResult, own map[string]bool) clierr.Filtered {
	var b clierr.Builder
	renderUserIdentity(&b, r.User)
	renderUserGroups(&b, r.User)
	renderRoles(&b, r, own)
	renderTokens(&b, r)
	return b.Filtered()
}

// userSectionHeaders is the fixed, always-present exact header set
// renderUserText emits: GROUPS and ROLE BINDINGS render unconditionally, every
// call. The USER header (always line 0, with optional bracketed
// qualifiers) and the role sub-headers (dynamic scope labels, matched by
// prefix below the ROLE BINDINGS header - see userRoleSubheaderPrefixes) are
// handled separately in styleUserText.
var userSectionHeaders = map[string]bool{"GROUPS": true, "ROLE BINDINGS": true, "TOKENS": true}

// userRoleSubheaderPrefixes are the literal line beginnings renderRoles and
// renderTokens always emit for a sub-header, whose full line varies (a scope
// label after GLOBAL/CLUSTER/PROJECT, or ": unavailable" or ": none" when that
// scope's or kind's read failed or found nothing). A role or token ROW never
// collides with these - it renders four-space indented, not two.
var userRoleSubheaderPrefixes = []string{"  GLOBAL", "  CLUSTER", "  PROJECT", "  TOKEN", "  MANAGEMENT-TOKEN"}

// styleUserText applies inspect user's bold spans to text, the plain
// rendering renderUserText already produced: the USER header (always the
// first line; its full text varies with " [system]"/" [disabled]"
// qualifiers), the GROUPS/ROLE BINDINGS headers (exact), and each role sub-header -
// bold, whole line. Sub-header prefix matching is scoped to the lines BELOW
// the ROLE BINDINGS header: the GROUPS block shares the two-space indent and its
// rows carry provider-owned display names, so a group named "GLOBAL-…"
// above ROLE BINDINGS must stay plain.
func styleUserText(text string, s style.Style) string {
	if !s.Enabled || text == "" {
		return text
	}
	rolesAt := -1
	for i, line := range strings.SplitAfter(text, "\n") {
		if body, _ := strings.CutSuffix(line, "\n"); body == "ROLE BINDINGS" {
			rolesAt = i
			break
		}
	}
	return runtime.StyleLines(text, s, func(i int, body string) (string, bool) {
		if i == 0 {
			return s.Bold(body), true
		}
		if userSectionHeaders[body] {
			return s.Bold(body), true
		}
		if rolesAt >= 0 && i > rolesAt {
			for _, p := range userRoleSubheaderPrefixes {
				if strings.HasPrefix(body, p) {
					return s.Bold(body), true
				}
			}
		}
		return "", false
	})
}

func renderUserIdentity(b *clierr.Builder, u userIdentity) {
	header := "USER"
	if u.System {
		header += " [system]"
	}
	if !u.Enabled {
		header += " [disabled]"
	}
	b.Printf("%s\n  id: %s\n  username: %s\n  displayName: %s\n",
		header, u.ID, output.FilterValue(u.Username), output.FilterValue(u.DisplayName))
	b.Printf("  enabled: %t\n", u.Enabled)
	b.Printf("  principals: %s\n  created: %s\n",
		output.FilterValue(strings.Join(u.Principals, ", ")), output.FilterValue(u.Created))
	switch {
	case u.Groups == nil:
		// The UserAttribute read degraded: lastLogin is unknown, never
		// silently absent. The optional siblings (disableAfter,
		// deleteAfter, extra) are usually unset even on a healthy read,
		// so no unavailable marker distinguishes anything for them.
		b.WriteString("  lastLogin: unavailable\n")
	case u.LastLogin != "":
		b.Printf("  lastLogin: %s\n", output.FilterValue(u.LastLogin))
	}
	if u.DisableAfter != "" {
		b.Printf("  disableAfter: %s\n", output.FilterValue(u.DisableAfter))
	}
	if u.DeleteAfter != "" {
		b.Printf("  deleteAfter: %s\n", output.FilterValue(u.DeleteAfter))
	}
	for _, provider := range slices.Sorted(maps.Keys(u.Extra)) {
		inner := u.Extra[provider]
		pairs := make([]string, 0, len(inner))
		for _, key := range slices.Sorted(maps.Keys(inner)) {
			pairs = append(pairs, fmt.Sprintf("%s=%s", key, strings.Join(inner[key], ",")))
		}
		b.Printf("  extra (%s): %s\n", output.FilterValue(provider), output.FilterValue(strings.Join(pairs, "  ")))
	}
}

func renderUserGroups(b *clierr.Builder, u userIdentity) {
	b.WriteString("\nGROUPS\n")
	switch {
	case u.Groups == nil:
		b.WriteString("  groups: unavailable\n")
		return
	case len(*u.Groups) == 0:
		b.WriteString("  none\n")
	default:
		for _, g := range *u.Groups {
			if g.DisplayName != "" {
				b.Printf("  %s (%s)  [%s]\n", output.FilterValue(g.DisplayName), output.FilterValue(g.Principal), output.FilterValue(g.Provider))
			} else {
				b.Printf("  %s  [%s]\n", output.FilterValue(g.Principal), output.FilterValue(g.Provider))
			}
		}
	}
	if u.LastRefresh != "" {
		b.Printf("  lastRefresh: %s\n", output.FilterValue(u.LastRefresh))
	}
	if u.NeedsRefresh != nil {
		b.Printf("  needsRefresh: %t\n", *u.NeedsRefresh)
	}
}

func renderRoles(b *clierr.Builder, r userResult, own map[string]bool) {
	b.WriteString("\nROLE BINDINGS\n")
	allKnown := r.Roles.Global != nil && r.Roles.Clusters != nil && r.Roles.Projects != nil
	allEmpty := allKnown && len(*r.Roles.Global) == 0 && len(*r.Roles.Clusters) == 0 && len(*r.Roles.Projects) == 0
	if allEmpty {
		b.WriteString("  none\n")
		return
	}

	switch {
	case r.Roles.Global == nil:
		b.WriteString("  GLOBAL: unavailable\n")
	case len(*r.Roles.Global) > 0:
		b.WriteString("  GLOBAL\n")
		for _, row := range *r.Roles.Global {
			renderRoleRow(b, row, own)
		}
	}

	switch r.Roles.Clusters {
	case nil:
		b.WriteString("  CLUSTER: unavailable\n")
	default:
		for _, entry := range *r.Roles.Clusters {
			b.Printf("  CLUSTER %s\n", scopeLabel(entry.Cluster, entry.DisplayName))
			for _, row := range entry.Roles {
				renderRoleRow(b, row, own)
			}
		}
	}

	switch r.Roles.Projects {
	case nil:
		b.WriteString("  PROJECT: unavailable\n")
	default:
		for _, entry := range *r.Roles.Projects {
			b.Printf("  PROJECT %s\n", scopeLabel(entry.Project, entry.DisplayName))
			for _, row := range entry.Roles {
				renderRoleRow(b, row, own)
			}
		}
	}
}

// scopeLabel renders "displayName (id)" when enriched, "id" otherwise - an
// id is never replaced by a display name, only accompanied by it.
func scopeLabel(id, displayName string) clierr.Filtered {
	if displayName == "" {
		return output.FilterValue(id)
	}
	return clierr.Sprintf("%s (%s)", output.FilterValue(displayName), output.FilterValue(id))
}

// renderRoleRow prints one memberRow. The parenthetical names the holding
// principal only when it is a GROUP's - a direct row's principal is
// already the user's own and would otherwise state the obvious (or, for
// the empty-principalIds fallback row, misleadingly show the user's own
// id as if it were a separate holder).
func renderRoleRow(b *clierr.Builder, row rbac.MemberRow, own map[string]bool) {
	suffix := ""
	if row.System {
		suffix = " [system]"
	}
	if !own[row.Principal] {
		b.Printf("    %s  (via %s)  [%s]%s\n", output.FilterValue(row.Role), output.FilterValue(row.Principal), output.FilterValue(row.Binding), suffix)
		return
	}
	b.Printf("    %s  [%s]%s\n", output.FilterValue(row.Role), output.FilterValue(row.Binding), suffix)
}
