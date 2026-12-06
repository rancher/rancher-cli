package access

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/rbac"
)

// Every read of Rancher users in this package is made in this file: a read
// Rancher may refuse (Rancher's cluster-owner role grants no read of users),
// and what a refusal means for an access answer is decided here once.

// getUser reads the Rancher user whose id is name.
func getUser(ctx context.Context, local engine.ClusterClient, name string) (*unstructured.Unstructured, error) {
	userKind, _ := kinds.Lookup("user")
	return local.Get(ctx, userKind.GVR, "", name)
}

// rancherUser is a --as value resolved to a Rancher user id.
type rancherUser struct {
	ID           string
	DisplayName  string
	Username     string
	PrincipalIDs []string
	// Typed is the --as value as typed.
	Typed string
	// Unread is set when Rancher refused the read of users and the typed
	// value is used as the user id exactly as typed: it looks like a
	// generated id (rbac.ContinuesUnread), or it is local://<id>. Nothing
	// the server said backs the id; DisplayName and Username are empty, and
	// PrincipalIDs has only the typed local://<id>.
	Unread bool
}

// subject is the user as Kubernetes sees it: Rancher's proxy and the
// downstream bindings name a Rancher user by its id.
func (u rancherUser) subject() AccessSubject {
	return AccessSubject{Kind: KindUser, Name: u.ID, ID: u.ID, DisplayName: u.DisplayName, Username: u.Username}
}

// userSubject is the Rancher user u as Kubernetes sees it, with the display
// name and the username of the User. It reads both fields for every command;
// findRancherUser also reads the username, to match a --as value.
func userSubject(u *unstructured.Unstructured) AccessSubject {
	display, _, _ := unstructured.NestedString(u.Object, "displayName")
	username, _, _ := unstructured.NestedString(u.Object, "username")
	return AccessSubject{Kind: KindUser, Name: u.GetName(), ID: u.GetName(), DisplayName: display, Username: username}
}

// findRancherUser resolves a --as value by exact id, then username, then
// principal id. It never provisions and never matches a display name. When
// Rancher refuses the read of users, only a value that is a user id by its
// form continues (unread); any other value fails with the refusal and the
// remedy: a username is never sent where Rancher expects a user id. An id
// whose read answered NOT_FOUND never continues: no user has it.
// clusterID names the cluster in the remedy; empty prints a placeholder.
func findRancherUser(ctx context.Context, local engine.ClusterClient, raw, clusterID string) (rancherUser, error) {
	localID, isLocal := strings.CutPrefix(raw, "local://")
	isLocal = isLocal && rbac.ContinuesUnread(localID, true)
	if isLocal || !strings.Contains(raw, "://") {
		id := raw
		if isLocal {
			id = localID
		}
		u, err := getUser(ctx, local, id)
		switch {
		case err == nil:
			return userFrom(u, raw), nil
		case clierr.IsNotFound(err) && isLocal:
			return rancherUser{}, userNotFound(raw)
		case clierr.IsNotFound(err):
			// A username: the list below finds it.
		case !rbac.IsRefusedRead(err):
			return rancherUser{}, err
		case isLocal:
			// local://<id> is also a principal id: the list below may still
			// find the user it names.
		case rbac.ContinuesUnread(raw, false):
			return rancherUser{ID: raw, Typed: raw, Unread: true}, nil
		default:
			return rancherUser{}, unreadableUserError(err, raw, clusterID)
		}
	}
	// The only list of users in the package: a username or a principal id
	// has no other way to its user.
	userKind, _ := kinds.Lookup("user")
	list, err := local.List(ctx, userKind.GVR, "", "")
	if err != nil {
		if !rbac.IsRefusedRead(err) {
			return rancherUser{}, err
		}
		if isLocal {
			return rancherUser{ID: localID, PrincipalIDs: []string{raw}, Typed: raw, Unread: true}, nil
		}
		return rancherUser{}, unreadableUserError(err, raw, clusterID)
	}
	var matches []*unstructured.Unstructured
	for i := range list.Items {
		u := &list.Items[i]
		username, _, _ := unstructured.NestedString(u.Object, "username")
		principals, _, _ := unstructured.NestedStringSlice(u.Object, "principalIds")
		if username == raw || slices.Contains(principals, raw) {
			matches = append(matches, u)
		}
	}
	switch len(matches) {
	case 1:
		return userFrom(matches[0], raw), nil
	case 0:
		e := userNotFound(raw)
		// A principal or a system: value has no name to match near.
		if !strings.Contains(raw, "://") && !strings.HasPrefix(raw, "system:") {
			var nonSystem []*unstructured.Unstructured
			for i := range list.Items {
				if !rbac.IsSystemUser(&list.Items[i]) {
					nonSystem = append(nonSystem, &list.Items[i])
				}
			}
			e = e.WithCandidatesCut(rbac.SubjectCandidates(nonSystem, raw), clierr.CandidateLimit)
		}
		return rancherUser{}, e
	default:
		cands := make([]clierr.Candidate, 0, len(matches))
		for _, u := range matches {
			cands = append(cands, rbac.UserCandidate(u))
		}
		return rancherUser{}, clierr.New(clierr.CodeAmbiguousSelection,
			fmt.Sprintf("%d users match %s; pass the user id", len(matches), clierr.IDText(raw))).
			WithHintCommand(clierr.NewCommand("get users")).
			WithCandidates(cands)
	}
}

func userFrom(u *unstructured.Unstructured, typed string) rancherUser {
	s := userSubject(u)
	principals, _, _ := unstructured.NestedStringSlice(u.Object, "principalIds")
	return rancherUser{ID: s.ID, DisplayName: s.DisplayName, Username: s.Username, PrincipalIDs: principals, Typed: typed}
}

func userNotFound(raw string) *clierr.Error {
	return clierr.New(clierr.CodeNotFound, fmt.Sprintf("user %s not found", clierr.IDText(raw))).WithHintCommand(clierr.NewCommand("get users"))
}

// unreadUserWarning says the --as user is used as typed, unread. The
// question is asked with the two groups Rancher gives every user: the form of
// the value says it names a Rancher user.
func unreadUserWarning(u rancherUser) string {
	using := fmt.Sprintf("using %q as the user id, exactly as typed", u.ID)
	if u.Typed != u.ID {
		using = fmt.Sprintf("using %q (from %q) as the user id", u.ID, u.Typed)
	}
	return fmt.Sprintf("cannot read user %q (Rancher refused the read); %s; "+
		"the CLI could not check that a user with this id exists, and an id no user has is answered as a Rancher user with no bindings of its own",
		u.Typed, using)
}

// unreadableUserError is the error for a refused read of users when the --as
// value cannot be used as a user id: grant's remedy, with the lists a cluster
// member and a project member may read user ids from without the read of
// users. The lists show user ids, never usernames, and the text says so: an
// id picked from them for a username is a guess. Any other error is returned
// as it is.
func unreadableUserError(err error, raw, clusterID string) error {
	crtbs := clierr.NewCommand("get clusterroletemplatebindings").FlagText(" --cluster <cluster>")
	prtbs := clierr.NewCommand("get projectroletemplatebindings").FlagText(" --project <project> --cluster <cluster>")
	if clusterID != "" {
		crtbs = clierr.NewCommand("get clusterroletemplatebindings").FlagValue("--cluster", clusterID)
		prtbs = clierr.NewCommand("get projectroletemplatebindings").FlagText(" --project <project>").FlagValue("--cluster", clusterID)
	}
	return rbac.UnreadableUserError(err, raw,
		rbac.UserIDList{Clause: "; a cluster member can read the user ids, not the usernames, from the MEMBER column of", Command: crtbs},
		rbac.UserIDList{Clause: "; a project member can read them from the MEMBER column of", Command: prtbs})
}

// candidateUser is what the read of a binding subject's Rancher user
// answered.
type candidateUser int

const (
	candidateUserRead candidateUser = iota
	// candidateUserNotFound: no Rancher user has the name as its id.
	candidateUserNotFound
	// candidateUserRefused: Rancher refused the read, which does not say
	// whether the name is a Rancher user.
	candidateUserRefused
)

// readCandidateUser reads the Rancher user whose id is a binding subject's
// name, exactly. A refusal is an answer, never an error: the subject is then
// asked about by its name as the binding gives it, as for a name no user
// has. Any other failure is returned.
func readCandidateUser(ctx context.Context, local engine.ClusterClient, name string) (*unstructured.Unstructured, candidateUser, error) {
	u, err := getUser(ctx, local, name)
	switch {
	case err == nil:
		return u, candidateUserRead, nil
	case clierr.IsNotFound(err):
		return nil, candidateUserNotFound, nil
	case rbac.IsRefusedRead(err):
		return nil, candidateUserRefused, nil
	default:
		return nil, 0, err
	}
}
