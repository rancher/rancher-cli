package access

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/rbac"
	"github.com/rancher/rancher-cli/internal/engine/steve"
)

// candidateIdentity is what a SubjectAccessReview about a candidate
// carries, resolved once per distinct candidate.
type candidateIdentity struct {
	Subject    AccessSubject
	GroupsFrom GroupsFrom
	Groups     []string
	// UserUnread is set when Rancher refused the read of the user whose id
	// is the binding name: the name is asked about as for a name no user has.
	UserUnread bool
	// GroupsUnavailable is set when Rancher refused the read of a Rancher
	// user's cached groups: Groups holds the two system groups only.
	GroupsUnavailable *Issue
}

// groupsCacheWarning states the limit of every group row's knownMembers.
const groupsCacheWarning = "group rows list only the members Rancher has cached (users who have logged in); groups are not expanded beyond that"

// resolveCandidate resolves a binding subject into the identity a
// SubjectAccessReview about it carries. Groups and service accounts use
// the fixed identity tables; system:anonymous and other system: usernames
// need no server. Any other username is looked up with ONE exact GET
// users/<name> on the management cluster: a hit attaches the display name
// and the same-named UserAttribute's groups; NOT_FOUND and a refused read
// keep the name under the arbitrary-user rule (system:authenticated only:
// a denied answer is unknown); a refused UserAttribute read keeps the
// Rancher user with the two system groups and GroupsUnavailable (a denied
// answer is unknown too); any other error is returned for the caller to
// turn into the candidate's request issue. The --as resolver is never used:
// a binding name is never matched against usernames or principal ids, and
// the name the review carries is always the binding's.
func resolveCandidate(ctx context.Context, local engine.ClusterClient, attrs *steve.UserAttributes, c candidate) (candidateIdentity, error) {
	switch c.Kind {
	case KindGroup:
		return candidateIdentity{Subject: AccessSubject{Kind: KindGroup, Name: c.Name}, GroupsFrom: GroupsGroupOnly, Groups: []string{c.Name}}, nil
	case KindServiceAccount:
		ns, _, _ := strings.Cut(strings.TrimPrefix(c.Name, serviceAccountPrefix), ":")
		return candidateIdentity{
			Subject:    AccessSubject{Kind: KindServiceAccount, Name: c.Name},
			GroupsFrom: GroupsServiceAccountIdentity,
			Groups:     []string{"system:serviceaccounts", "system:serviceaccounts:" + ns, authenticatedGroup},
		}, nil
	}
	if c.Name == anonymousUser {
		return candidateIdentity{Subject: AccessSubject{Kind: KindUser, Name: anonymousUser}, GroupsFrom: GroupsAnonymousIdentity, Groups: []string{unauthenticatedGroup}}, nil
	}
	arbitrary := candidateIdentity{Subject: AccessSubject{Kind: KindUser, Name: c.Name}, GroupsFrom: GroupsAuthenticatedOnly, Groups: []string{authenticatedGroup}}
	if strings.HasPrefix(c.Name, "system:") {
		return arbitrary, nil
	}
	u, read, err := readCandidateUser(ctx, local, c.Name)
	switch {
	case err != nil:
		return candidateIdentity{}, err
	case read == candidateUserNotFound:
		return arbitrary, nil
	case read == candidateUserRefused:
		arbitrary.UserUnread = true
		return arbitrary, nil
	}
	cached, err := userGroups(ctx, attrs, u.GetName())
	if err != nil {
		return candidateIdentity{}, err
	}
	display, _, _ := unstructured.NestedString(u.Object, "displayName")
	return candidateIdentity{
		Subject:           AccessSubject{Kind: KindUser, Name: c.Name, ID: u.GetName(), DisplayName: display},
		GroupsFrom:        GroupsRancherUserAttribute,
		Groups:            cached.Groups,
		GroupsUnavailable: cached.Unavailable,
	}, nil
}

// groupsUnknown reports whether a denied answer about the candidate proves
// nothing: the review was asked without the groups the subject has.
func (c candidateIdentity) groupsUnknown() bool {
	return c.GroupsFrom == GroupsAuthenticatedOnly || c.GroupsUnavailable != nil
}

// unreadUsersWarning is the one warning of a run in which Rancher refused
// the read of n binding users.
func unreadUsersWarning(n int) string {
	return fmt.Sprintf("cannot read Rancher users (Rancher refused the read of %d binding user(s)); each is asked about by the name its binding gives, with %s only: "+
		"an allowed answer stands, a denied one is reported unknown (%s), and no display name is shown", n, authenticatedGroup, groupsUnknownNote)
}

// unreadGroupsWarning is the one warning of a run in which Rancher refused
// the read of the cached groups of n Rancher users; message is the first
// refusal, in candidate order.
func unreadGroupsWarning(n int, message string) string {
	return fmt.Sprintf("the groups Rancher has cached for %d Rancher user(s) were not read: %s; each is asked about with %s and %s only: "+
		"an allowed answer stands, a denied one is reported unknown (%s)", n, message, authenticatedGroup, cattleAuthenticated, groupsUnknownNote)
}

// groupMembers reads every UserAttribute once and indexes the user ids by
// group principal: Rancher's cache of the groups each user held when they
// last logged in. The index is enrichment only (a group row's knownMembers,
// a user row's "group <g>" marker), so a failed read is returned as a
// warning and never fails the command.
func groupMembers(ctx context.Context, attrs *steve.UserAttributes) (map[string][]string, string) {
	list, err := attrs.List(ctx)
	if err != nil {
		return nil, "group members not expanded: " + errorMessage(err)
	}
	members := map[string][]string{}
	for _, u := range list {
		for _, g := range rbac.GroupPrincipalEntries(u) {
			members[g.Principal] = append(members[g.Principal], u.GetName())
		}
	}
	for g, ids := range members {
		slices.Sort(ids)
		members[g] = slices.Compact(ids)
	}
	return members, ""
}

// errorMessage is the message of a mapped error, or the plain error text.
func errorMessage(err error) string {
	if ce, ok := errors.AsType[*clierr.Error](err); ok {
		return ce.Message
	}
	return err.Error()
}
