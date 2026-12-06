package access

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// The Rancher user of the tests below: a username and a display name that
// differ from each other and from the id.
const (
	namedUserID      = "u-abc12"
	namedUsername    = "jdoe"
	namedDisplayName = "John Doe"
)

func namedUser(id string) *unstructured.Unstructured {
	return userObj(id, namedUsername, namedDisplayName, "local://"+id)
}

// namedUserRun is one run of an access command about the user namedUserID.
type namedUserRun struct {
	res runtime.Result
	// sent is every user the run named to a server as the subject of a
	// question: each impersonated user and the user of each
	// SubjectAccessReview.
	sent []string
	// subject is data.subject, or the row of data.subjects that names the user
	// (the who-can row).
	subject map[string]any
}

// dataMap is the result data as the JSON output carries it.
func dataMap(t *testing.T, res runtime.Result) map[string]any {
	t.Helper()
	b, err := json.Marshal(res.Data)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

// runNamedUserAs runs an access command that takes --as about the user
// namedUserID, with the --as value in as. When readable is true the management
// cluster serves the user; otherwise Rancher refuses the read of users and as
// is local://<id>.
func runNamedUserAs(t *testing.T, name, as string, readable bool) namedUserRun {
	t.Helper()
	o := unreadOptions{}
	if readable {
		o.user = namedUser(namedUserID)
	}
	run := runUnreadWith(t, name, pathImpersonated, as, namedUserID, o)
	require.NoError(t, run.err)
	return namedUserRun{res: run.res, sent: run.sentUsers(), subject: dataMap(t, run.res)["subject"].(map[string]any)}
}

// runNamedUserWhoCan runs access who-can over bindings that name the user
// namedUserID. When readable is true the management cluster serves the user;
// otherwise Rancher refuses the read of users.
func runNamedUserWhoCan(t *testing.T, readable bool) namedUserRun {
	t.Helper()
	serialFanOut(t)
	// candidates in team-a, sorted: group github_org://eng, group
	// system:masters, serviceaccount team-a:ci, user u-abc12, user user-vwq4j
	f := whoCanFactory(sarAnswer(false, ""), mastersAnswer(), sarAnswer(false, ""), sarAnswer(true, aliceReason), sarAnswer(true, adminReason))
	var local engine.ClusterClient = f.caller
	if readable {
		f.caller.Objects[namedUserID] = namedUser(namedUserID)
	} else {
		local, _ = refuseUsers(t, f.caller)
	}
	in := canInput(map[string]string{"namespace": "team-a"}, "get", "pods")
	in.bools = map[string]bool{"show-denied": true}
	res, err := NewWhoCan(f, attrRootsFor(f.caller), local).(runtime.ReadCommand).Execute(t.Context(), in, nil)
	require.NoError(t, err)
	var sent []string
	for _, r := range f.caller.Reviews {
		if user, ok, _ := unstructured.NestedString(r.Object.Object, "spec", "user"); ok && r.Kind == engine.ReviewSubjectAccess {
			sent = append(sent, user)
		}
	}
	var row map[string]any
	for _, r := range dataMap(t, res)["subjects"].([]any) {
		if m := r.(map[string]any); m["name"] == namedUserID {
			row = m
		}
	}
	require.NotNil(t, row, "a row for %s", namedUserID)
	return namedUserRun{res: res, sent: sent, subject: row}
}

// runNamedUserAsOf returns the function that runs the access command called
// name, which takes --as.
func runNamedUserAsOf(name string) func(t *testing.T, readable bool) namedUserRun {
	return func(t *testing.T, readable bool) namedUserRun {
		t.Helper()
		return runNamedUserAs(t, name, asFor(readable), readable)
	}
}

// namedUserRuns has one row for each constructor of accessCommands: the runs of
// that command about the user namedUserID, as the user is read or the read is
// refused, and a check of the text.
var namedUserRuns = map[string]struct {
	run func(t *testing.T, readable bool) namedUserRun
	// firstLine is the one line of the text that names the user, or nil for a
	// table (who-can).
	firstLine func(text string) string
	// line is that line with %s where the user is named.
	line string
}{
	"NewCan":      {run: runNamedUserAsOf("access can"), firstLine: firstLine, line: "allowed  %s can get pods in team-a on c-phmj7"},
	"NewExplain":  {run: runNamedUserAsOf("access explain"), firstLine: firstLine, line: "denied  %s cannot get pods in team-a on c-phmj7"},
	"NewList":     {run: runNamedUserAsOf("access list"), firstLine: firstLine, line: "rules for %s in namespace team-a on c-phmj7"},
	"NewClusters": {run: runNamedUserAsOf("access clusters"), firstLine: firstLine, line: "clusters you can list, reachability for %s"},
	"NewProjects": {run: runNamedUserAsOf("access projects"), firstLine: firstLine, line: "projects you can list, visibility for %s"},
	"NewWhoCan":   {run: runNamedUserWhoCan},
}

// asFor is the --as value of a run: the username of a readable user, and
// local://<id> when Rancher refuses the read of users, the one form that works
// for an id of any shape.
func asFor(readable bool) string {
	if readable {
		return namedUsername
	}
	return "local://" + namedUserID
}

// TestEveryAccessCommandCarriesTheUsernameOfAUserItRead asserts, for every
// access command in accessCommands, that a user the command read is named by
// its display name and username in the JSON (data.subject, or the who-can row)
// and in the text (the first line, or the USERNAME column of who-can), that
// the id stays the name, and that a user it could not read has neither a
// display name nor a username, in the JSON or in the text.
func TestEveryAccessCommandCarriesTheUsernameOfAUserItRead(t *testing.T) {
	var listed, rows []string
	for name := range accessCommands {
		listed = append(listed, name)
	}
	for name := range namedUserRuns {
		rows = append(rows, name)
	}
	slices.Sort(listed)
	slices.Sort(rows)
	require.Equal(t, listed, rows, "every constructor of accessCommands has a row of namedUserRuns")

	for _, name := range listed {
		row := namedUserRuns[name]
		t.Run(name+"/read", func(t *testing.T) {
			run := row.run(t, true)
			assert.Equal(t, namedUserID, run.subject["name"])
			assert.Equal(t, namedUserID, run.subject["id"])
			assert.Equal(t, namedDisplayName, run.subject["displayName"])
			assert.Equal(t, namedUsername, run.subject["username"])
			if row.firstLine != nil {
				line := row.firstLine(run.res.Text)
				assert.Equal(t, fmt.Sprintf(row.line, namedDisplayName+" ("+namedUserID+")"), line)
				assert.NotContains(t, line, namedUsername, "the display name is shown when there is one")
			} else {
				assertUsernameColumn(t, run.res.Text, namedDisplayName, namedUsername)
			}
		})
		t.Run(name+"/refused", func(t *testing.T) {
			run := row.run(t, false)
			assert.Equal(t, namedUserID, run.subject["name"])
			assert.Empty(t, run.subject["displayName"])
			assert.Empty(t, run.subject["username"])
			if row.firstLine != nil {
				_, has := run.subject["username"]
				assert.False(t, has, "data.subject has no username for a user that was not read")
				line := row.firstLine(run.res.Text)
				assert.Equal(t, fmt.Sprintf(row.line, namedUserID), line, "the id alone")
			} else {
				_, has := run.subject["username"]
				assert.True(t, has, "every who-can row has a username key")
				assert.NotContains(t, run.res.Text, namedDisplayName)
				assert.NotContains(t, run.res.Text, namedUsername)
				assert.Contains(t, run.res.Warnings, unreadUsersWarning(2))
				assert.Contains(t, unreadUsersWarning(2), "no display name or username is shown")
			}
		})
		t.Run(name+"/the username is never sent as a user", func(t *testing.T) {
			for _, readable := range []bool{true, false} {
				run := row.run(t, readable)
				assert.NotEmpty(t, run.sent, "the question was asked about the subject")
				assert.Contains(t, run.sent, namedUserID)
				assert.NotContains(t, run.sent, namedUsername, "the username is never sent as a user (readable %v)", readable)
				if row.firstLine != nil {
					for _, user := range run.sent {
						assert.Equal(t, namedUserID, user, "the user id is the only subject (readable %v)", readable)
					}
				}
			}
		})
	}
}

// TestTheCallersLineStaysYouAndItsJSONHasItsUsername asserts a question about
// the caller, named with --as, says "you" in the first line of every command
// that takes --as, and that data.subject carries the username of the caller
// when the CLI read the caller's user.
func TestTheCallersLineStaysYouAndItsJSONHasItsUsername(t *testing.T) {
	for _, name := range []string{"access can", "access explain", "access list", "access clusters", "access projects"} {
		t.Run(name, func(t *testing.T) {
			user := namedUser(unreadCallerID)
			run := runUnreadWith(t, name, pathImpersonated, namedUsername, unreadCallerID, unreadOptions{user: user})
			require.NoError(t, run.err)
			assert.Contains(t, firstLine(run.res.Text), "you")
			assert.NotContains(t, firstLine(run.res.Text), namedDisplayName)
			identity, _ := run.identityAndNote(t, name)
			assert.Equal(t, IdentityCaller, identity)
			subject := dataMap(t, run.res)["subject"].(map[string]any)
			assert.Equal(t, namedUsername, subject["username"])
			assert.Equal(t, unreadCallerID, subject["name"])
		})
	}
}

// assertUsernameColumn asserts the who-can table has the DISPLAY NAME column
// before the USERNAME column, and a row whose two cells are the display name
// and the username, one after the other.
func assertUsernameColumn(t *testing.T, text, display, username string) {
	t.Helper()
	var header string
	for line := range strings.SplitSeq(text, "\n") {
		if strings.Contains(line, "DECISION") {
			header = line
			break
		}
	}
	require.NotEmpty(t, header, text)
	assert.Regexp(t, `NAME +DISPLAY NAME +USERNAME +DECISION`, header)
	assert.Regexp(t, regexp.QuoteMeta(display)+` +`+regexp.QuoteMeta(username)+` +allowed`, text)
}
