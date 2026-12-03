package access

import (
	"context"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/rbac"
	"github.com/rancher/rancher-cli/internal/engine/steve"
)

// ParsedSubject is the --as value classified into the closed kind set
// before any server call.
type ParsedSubject struct {
	Kind SubjectKind
	Raw  string
}

// ResolvedSubject is a subject as Kubernetes sees it plus the groups a
// SubjectAccessReview about it would carry.
type ResolvedSubject struct {
	Subject       AccessSubject
	IsRancherUser bool
	PrincipalIDs  []string // a Rancher user's principalIds, for binding matches
	GroupsFrom    GroupsFrom
	Groups        []string
	SANamespace   string
	// GroupAliases says whether the cached groups were read; set for a
	// Rancher user only.
	GroupAliases *groupAliases
	// GroupsUnavailable is set when Rancher refused the read of the user's
	// cached groups: Groups then holds the two system groups only, and the
	// issue carries the refusal.
	GroupsUnavailable *Issue
	// UserUnreadWarning is set when Rancher refused the read of users and
	// the typed user id is used unread (findRancherUser): the warning
	// every answer about the subject carries.
	UserUnreadWarning string
}

const (
	anonymousUser        = "system:anonymous"
	serviceAccountPrefix = "system:serviceaccount:"
	authenticatedGroup   = "system:authenticated"
	unauthenticatedGroup = "system:unauthenticated"
	cattleAuthenticated  = "system:cattle:authenticated"
	typeUser             = "user"
	typeGroup            = "group"
)

// ParseSubject classifies the --as value. --type qualifies a named
// subject only; a bare name with --type group is a Kubernetes group taken
// verbatim.
func ParseSubject(as, typeFlag string) (ParsedSubject, error) {
	if typeFlag != "" && as == "" {
		return ParsedSubject{}, clierr.New(clierr.CodeValidation,
			"--type qualifies a named subject; pass --as <subject> with it")
	}
	if typeFlag != "" && typeFlag != typeUser && typeFlag != typeGroup {
		return ParsedSubject{}, clierr.New(clierr.CodeValidation, "--type must be user or group")
	}
	switch {
	case as == "":
		return ParsedSubject{}, nil
	case strings.HasPrefix(as, serviceAccountPrefix):
		rest := strings.TrimPrefix(as, serviceAccountPrefix)
		ns, name, ok := strings.Cut(rest, ":")
		if !ok || ns == "" || name == "" || strings.Contains(name, ":") {
			return ParsedSubject{}, clierr.New(clierr.CodeValidation,
				"a service account subject is system:serviceaccount:<namespace>:<name>")
		}
		if typeFlag != "" {
			return ParsedSubject{}, clierr.New(clierr.CodeValidation, "a service account subject is neither a user nor a group; drop --type")
		}
		return ParsedSubject{Kind: KindServiceAccount, Raw: as}, nil
	case strings.Contains(as, "://"):
		// A qualified principal follows grant/revoke's grammar exactly
		// (closed inference: local and *_user are users; *_group,
		// github_org, github_team are groups; any other scheme needs an
		// explicit --type; a contradicting --type is a validation error).
		sub, err := rbac.ParseSubject(as, typeFlag)
		if err != nil {
			return ParsedSubject{}, err
		}
		kind := KindUser
		if sub.Kind == rbac.SubjectGroup {
			kind = KindGroup
		}
		return ParsedSubject{Kind: kind, Raw: as}, nil
	case typeFlag == typeGroup:
		return ParsedSubject{Kind: KindGroup, Raw: as}, nil
	default:
		return ParsedSubject{Kind: KindUser, Raw: as}, nil
	}
}

// ResolveSubject turns a parsed subject into the identity Kubernetes
// sees. Only Rancher users need the management cluster. Their cached groups
// are read through attrs; a refused read leaves the subject with the two
// system groups and GroupsUnavailable set, never an error. A refused read of
// users continues only with a typed user id (UserUnreadWarning); clusterID
// is the cluster the remedy of any other refusal names.
func ResolveSubject(ctx context.Context, local engine.ClusterClient, attrs *steve.UserAttributes, p ParsedSubject, clusterID string) (ResolvedSubject, error) {
	switch p.Kind {
	case KindGroup:
		return ResolvedSubject{Subject: AccessSubject{Kind: KindGroup, Name: p.Raw}, GroupsFrom: GroupsGroupOnly, Groups: []string{p.Raw}}, nil
	case KindServiceAccount:
		ns, _, _ := strings.Cut(strings.TrimPrefix(p.Raw, serviceAccountPrefix), ":")
		return ResolvedSubject{
			Subject: AccessSubject{Kind: KindServiceAccount, Name: p.Raw}, SANamespace: ns,
			GroupsFrom: GroupsServiceAccountIdentity,
			Groups:     []string{"system:serviceaccounts", "system:serviceaccounts:" + ns, authenticatedGroup},
		}, nil
	}
	if p.Raw == anonymousUser {
		return ResolvedSubject{Subject: AccessSubject{Kind: KindUser, Name: anonymousUser}, GroupsFrom: GroupsAnonymousIdentity, Groups: []string{unauthenticatedGroup}}, nil
	}
	if strings.HasPrefix(p.Raw, "system:") {
		return ResolvedSubject{Subject: AccessSubject{Kind: KindUser, Name: p.Raw}, GroupsFrom: GroupsAuthenticatedOnly, Groups: []string{authenticatedGroup}}, nil
	}
	user, err := findRancherUser(ctx, local, p.Raw, clusterID)
	if err != nil {
		return ResolvedSubject{}, err
	}
	cached, err := userGroups(ctx, attrs, user.ID)
	if err != nil {
		return ResolvedSubject{}, err
	}
	out := ResolvedSubject{
		Subject:           user.subject(),
		IsRancherUser:     !user.Unread,
		PrincipalIDs:      user.PrincipalIDs,
		GroupsFrom:        GroupsRancherUserAttribute,
		Groups:            cached.Groups,
		GroupAliases:      cached.aliases(),
		GroupsUnavailable: cached.Unavailable,
	}
	if user.Unread {
		out.UserUnreadWarning = unreadUserWarning(user)
	}
	return out, nil
}

// cachedGroups is what userGroups read: the groups a SubjectAccessReview
// about the user carries, how many of them Rancher had cached, and the
// refusal when Rancher would not say.
type cachedGroups struct {
	Groups      []string
	Count       int
	Unavailable *Issue
}

func (c cachedGroups) aliases() *groupAliases {
	if c.Unavailable != nil {
		return &groupAliases{Source: GroupsRancherUserAttribute, Status: "unavailable"}
	}
	n := c.Count
	return &groupAliases{Source: GroupsRancherUserAttribute, Status: "available", Count: &n}
}

// userGroups reads the user's cached group principals. A missing
// UserAttribute means the user has none (a user who never logged in). A
// refused read is not an error: the result carries the two system groups
// and the refusal.
func userGroups(ctx context.Context, attrs *steve.UserAttributes, userID string) (cachedGroups, error) {
	groups := []string{}
	var out cachedGroups
	attr, found, err := attrs.Get(ctx, userID)
	switch {
	case err != nil && steve.IsUserAttributesRefusal(err):
		issue := issueFrom(clierr.From(err))
		out.Unavailable = &issue
	case err != nil:
		return cachedGroups{}, err
	case found:
		for _, g := range rbac.GroupPrincipalEntries(attr) {
			groups = append(groups, g.Principal)
		}
	}
	slices.Sort(groups)
	groups = slices.Compact(groups)
	out.Count = len(groups)
	groups = append(groups, authenticatedGroup, cattleAuthenticated)
	slices.Sort(groups)
	out.Groups = slices.Compact(groups)
	return out, nil
}
