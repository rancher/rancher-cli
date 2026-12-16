package cli

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// revokeScopeCase is one scope of revoke: the flags that select it, the kind
// of its bindings, where its bindings are listed and the name of the field
// that has the binding's role.
type revokeScopeCase struct {
	name      string
	flags     []string
	kind      string
	namespace string
	roleField string
}

var revokeScopeCases = []revokeScopeCase{
	{"global", []string{"--global"}, "globalrolebinding", "", "globalRoleName"},
	{"cluster", []string{"--cluster", "c-x"}, "clusterroletemplatebinding", "c-x", "roleTemplateName"},
	{"project", []string{"--project", "p-x", "--cluster", "c-x"}, "projectroletemplatebinding", "p-x", "roleTemplateName"},
}

// hostileRole has a newline that would start a forged line, a terminal
// escape and a right-to-left override.
const hostileRole = "x\ny/forged deleted\x1b[31m\u202eb"

// revokeRoleSets are the roles of the bindings of a run, one set for each row
// of the guard. The bindings are named b-00, b-01 and so on in this order, and
// no name says its role. An empty role stands for a binding that has none.
var revokeRoleSets = []struct {
	name  string
	roles []string
}{
	{"one binding", []string{"role-a"}},
	{"three bindings", []string{"role-c", "role-b", "role-a"}},
	{"seven bindings", []string{"role-g", "role-f", "role-e", "role-d", "role-c", "role-b", "role-a"}},
	{"a binding with no role", []string{"role-b", "", "role-a"}},
	{"only a binding with no role", []string{""}},
	{"a role with hostile text", []string{hostileRole, "role-b", ""}},
}

// bindings builds a binding of the scope for u-abc for each role, and the
// objects a revoke lists for them (with no outcome).
func (c revokeScopeCase) bindings(roles []string) (items []map[string]any, want []safety.Object) {
	for i, role := range roles {
		name := fmt.Sprintf("b-%02d", i)
		items = append(items, grBindingItem(c.namespace, name, fmt.Sprintf("rv%d", i), c.roleField, role, "userName", "u-abc"))
		want = append(want, safety.Object{Kind: c.kind, Name: name, Role: new(role)})
	}
	return items, want
}

func (c revokeScopeCase) opts(items []map[string]any) *serverOpts {
	o := &serverOpts{}
	switch c.kind {
	case "globalrolebinding":
		o.grbItems = items
	case "clusterroletemplatebinding":
		o.crtbItems = items
	default:
		o.prtbItems = items
	}
	return o
}

// withOutcomes is objs with the outcomes given, repeating the last one.
func withOutcomes(objs []safety.Object, outcomes ...string) []safety.Object {
	out := make([]safety.Object, len(objs))
	for i, o := range objs {
		o.Outcome = outcomes[min(i, len(outcomes)-1)]
		out[i] = o
	}
	return out
}

// revokeDataObjects decodes data.objects and data.deleted of a JSON envelope.
func revokeDataObjects(t *testing.T, stdout []byte) (objects []safety.Object, deleted []string) {
	t.Helper()
	var env struct {
		Data struct {
			Objects []safety.Object `json:"objects"`
			Deleted []string        `json:"deleted"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(stdout, &env))
	return env.Data.Objects, env.Data.Deleted
}

// roleClause is what the text of a preview or an error writes after the name
// of a binding: the role written as a value with escapes, and nothing for a
// binding that has no role.
func roleClause(o safety.Object) string {
	if *o.Role == "" {
		return ""
	}
	return " (role " + clierr.ValueText(*o.Role) + ")"
}

// TestRevokeNamesTheRoleOfEveryBinding asserts that the dry-run preview and
// the result list every binding with its name and role, in JSON and in text.
// It runs every scope (global, cluster, project) with one, three and seven
// bindings, a binding with no role and a role with hostile text. No list is
// cut to a count or to a number of names, and no role forges a line.
func TestRevokeNamesTheRoleOfEveryBinding(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	for _, sc := range revokeScopeCases {
		for _, rs := range revokeRoleSets {
			t.Run(sc.name+" "+rs.name, func(t *testing.T) {
				t.Parallel()
				roots := wiredRoots(t)
				items, want := sc.bindings(rs.roles)
				args := append([]string{"revoke", "u-abc"}, sc.flags...)

				srv := httptest.NewTLSServer(grHandler(sc.opts(items)))
				defer srv.Close()
				dir := grConfigDir(t, srv)

				stdout, _, err := grRun(t, roots(), dir, append(args, "--dry-run", "-o", "json")...)
				require.NoError(t, err)
				objects, _ := revokeDataObjects(t, stdout)
				assert.Equal(t, withOutcomes(want, safety.OutcomeWillBeDeleted), objects, "the Effect lists every binding with its role")

				stdout, _, err = grRun(t, roots(), dir, append(args, "--dry-run")...)
				require.NoError(t, err)
				var preview, lines []string
				for _, o := range want {
					preview = append(preview, "    will be deleted: "+clierr.ValueText(o.Name)+roleClause(o))
				}
				all := strings.Split(strings.TrimSuffix(string(stdout), "\n"), "\n")
				for _, l := range all {
					if strings.HasPrefix(l, "    ") {
						lines = append(lines, l)
					}
				}
				assert.Equal(t, preview, lines, "the preview has a line for every binding")
				assert.Len(t, all, len(want)+6, "the preview has no other line: a headline, the profile, the URL, the cluster, the kind and the gate")

				stdout, _, err = grRun(t, roots(), dir, append(args, "--apply", "--yes", "-o", "json")...)
				require.NoError(t, err)
				objects, deleted := revokeDataObjects(t, stdout)
				assert.Equal(t, withOutcomes(want, safety.OutcomeDeleted), objects, "the result lists every binding with its role")
				names := make([]string, len(want))
				for i, o := range want {
					names[i] = o.Name
				}
				assert.Equal(t, names, deleted)

				stdout, _, err = grRun(t, roots(), dir, append(args, "--apply", "--yes")...)
				require.NoError(t, err)
				var result []string
				for _, o := range want {
					line := o.Kind + "/" + o.Name + " deleted"
					if *o.Role != "" {
						line += " (role " + output.Printable(*o.Role) + ")"
					}
					result = append(result, line)
				}
				resultText := string(stdout)
				assert.Equal(t, strings.Join(result, "\n")+"\n", strings.ReplaceAll(resultText, clierr.RemovalMark, ""), "the result has a line for every binding, and a role cannot add a line")
				assert.Equal(t, len(want), strings.Count(resultText, "\n"))
				assert.NotContains(t, resultText, "\x1b")
			})
		}
	}
}

// TestRevokeStoppedPartWayListsEveryBindingWithItsRole asserts what the error
// says when the third of five bindings is not deleted, in every scope: the
// server refuses the delete with a conflict, or the response to it is lost.
// The error lists each binding with its role and outcome, in JSON and in
// text. Each list of names in the text has two names, and a binding with no
// role and a role with hostile text are among them.
func TestRevokeStoppedPartWayListsEveryBindingWithItsRole(t *testing.T) {
	t.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
	roles := []string{hostileRole, "", "role-c", "role-d", "role-e"}
	for _, sc := range revokeScopeCases {
		for _, tc := range []struct {
			name    string
			opts    func(*serverOpts)
			outcome string
			code    string
			label   string
		}{
			{"a refused delete", func(o *serverOpts) { o.failRealDeleteAt = 3 }, safety.OutcomeFailed, "CONFLICT", "failed"},
			{"a lost response", func(o *serverOpts) { o.loseRealDeleteAt = 3 }, safety.OutcomeUnknown, "GENERIC", "unknown"},
		} {
			t.Run(sc.name+" "+tc.name, func(t *testing.T) {
				items, want := sc.bindings(roles)
				newOpts := func() *serverOpts {
					o := sc.opts(items)
					tc.opts(o)
					return o
				}
				args := append([]string{"revoke", "u-abc"}, sc.flags...)
				wantObjects := withOutcomes(want, safety.OutcomeDeleted, safety.OutcomeDeleted, tc.outcome, safety.OutcomeNotAttempted)

				srv := httptest.NewTLSServer(grHandler(newOpts()))
				defer srv.Close()
				dir := grConfigDir(t, srv)

				stdout, stderr, err := grRun(t, grRoot(t), dir, append(args, "--apply", "--yes", "-o", "json")...)
				require.Error(t, err)
				assert.Empty(t, stdout)
				var env struct {
					Data struct {
						Error struct {
							Details struct {
								Deleted []string `json:"deleted"`
								Failed  struct {
									Name           string `json:"name"`
									OutcomeUnknown bool   `json:"outcomeUnknown"`
								} `json:"failed"`
								Unattempted []string        `json:"unattempted"`
								Objects     []safety.Object `json:"objects"`
							} `json:"details"`
						} `json:"error"`
					} `json:"data"`
				}
				require.NoError(t, json.Unmarshal(stderr, &env), "stderr: %s", stderr)
				details := env.Data.Error.Details
				require.Len(t, details.Objects, 5)
				assert.Equal(t, tc.code, details.Objects[2].Code)
				assert.NotEmpty(t, details.Objects[2].Message)
				for i := range details.Objects {
					details.Objects[i].Code, details.Objects[i].Message = "", ""
				}
				assert.Equal(t, wantObjects, details.Objects, "the error lists every binding with its role and outcome")
				assert.Equal(t, []string{want[0].Name, want[1].Name}, details.Deleted)
				assert.Equal(t, want[2].Name, details.Failed.Name)
				assert.Equal(t, tc.outcome == safety.OutcomeUnknown, details.Failed.OutcomeUnknown)
				assert.Equal(t, []string{want[3].Name, want[4].Name}, details.Unattempted)

				srv2 := httptest.NewTLSServer(grHandler(newOpts()))
				defer srv2.Close()
				_, stderr, err = grRun(t, grRoot(t), grConfigDir(t, srv2), append(args, "--apply", "--yes")...)
				require.Error(t, err)
				text := string(stderr)
				assert.Contains(t, text, "\n  deleted: "+want[0].Name+roleClause(want[0])+", "+want[1].Name+roleClause(want[1])+"\n")
				assert.Contains(t, text, "\n  "+tc.label+": "+want[2].Name+roleClause(want[2])+" ("+tc.code+": ")
				assert.Contains(t, text, "\n  not attempted: "+want[3].Name+roleClause(want[3])+", "+want[4].Name+roleClause(want[4])+"\n")
				assert.NotContains(t, text, "forged deleted\x1b")
			})
		}
	}
}
