package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// severalInput is what one run of a get of several names types and what the
// server returns for it: the names, the flags, and the names whose read
// returns NOT_FOUND or the authorizer's refusal. noCluster is a cluster id or
// name that no cluster has: resolving it returns NOT_FOUND.
type severalInput struct {
	args             []string
	values           map[string]string
	bools            map[string]bool
	missing, refused []string
	noCluster        string
}

// severalRun is what one run of a get printed and returned: the output, the
// error, the names the command read, in order, and the number of requests it
// sent.
type severalRun struct {
	stdout   string
	ce       *clierr.Error
	read     []string
	requests int
}

// severalRow is one get command the rules for several names run on, with the
// flags it declares and the run of one input against its fakes.
type severalRow struct {
	command string
	flags   map[string]bool
	run     func(t *testing.T, in severalInput) severalRun
}

func (r severalRow) declares(flag string) bool { return r.flags[flag] }

// severalNamesKind is the kind row of a generated get, nil for a dedicated
// get.
func severalNamesKind(command string) *kinds.Kind {
	for _, k := range kinds.All() {
		if "get "+k.Name == command {
			return &k
		}
	}
	return nil
}

// severalNamesRows are the rows of every generated get of a kind row that has
// a get row in the scrub table, run through runScrubRow, and of the two
// dedicated gets.
func severalNamesRows(t *testing.T) []severalRow {
	t.Helper()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	entries := map[string]entry{}
	for _, e := range buildEntries() {
		entries[e.make(runDeps{}).Describe().Name] = e
	}
	declared := func(command string) map[string]bool {
		e, ok := entries[command]
		require.True(t, ok, "no command %q", command)
		out := map[string]bool{}
		for _, f := range e.make(runDeps{}).Describe().Flags {
			out[f.Name] = true
		}
		return out
	}
	var rows []severalRow
	for _, k := range kinds.All() {
		command := "get " + k.Name
		if _, ok := getUnrowedCommands[command]; ok {
			continue
		}
		rows = append(rows, severalRow{command: command, flags: declared(command), run: func(t *testing.T, in severalInput) severalRun {
			t.Helper()
			return runGeneratedSeveral(t, wr.reg, entries, k, in)
		}})
	}
	for _, d := range dedicatedGetRows() {
		rows = append(rows, severalRow{command: d.command, flags: declared(d.command), run: func(t *testing.T, in severalInput) severalRun {
			t.Helper()
			return d.run(t, wr.reg, entries, in)
		}})
	}
	return rows
}

// runGeneratedSeveral runs the generated get of k through runScrubRow: the
// routing flags of the scrub rows, then the flags of in.
func runGeneratedSeveral(t *testing.T, reg *runtime.Registry, entries map[string]entry, k kinds.Kind, in severalInput) severalRun {
	t.Helper()
	base := getRow(k, "several names", nil, getFlagInput{})
	values := base.flags.values()
	maps.Copy(values, in.values)
	row := base.scrubRow
	row.input = func(*plantSet) fieldCoverageInput {
		return fieldCoverageInput{args: in.args, values: values, bools: in.bools}
	}
	row.setup = func(f *scrubFake, _ *plantSet) {
		f.missingNames, f.refusedNames = nameSet(in.missing), nameSet(in.refused)
		if in.noCluster != "" {
			f.noClusters = nameSet([]string{in.noCluster})
		}
		if lookupKind(k) {
			f.list = func(gvr schema.GroupVersionResource) []unstructured.Unstructured {
				if !f.isKind(gvr) {
					return nil
				}
				obj := f.base(gvr, "", handleMatchName)
				for _, field := range k.Handle.Lookup {
					_ = unstructured.SetNestedField(obj.Object, handleMatchText, field.Path...)
				}
				return []unstructured.Unstructured{*obj}
			}
		}
	}
	run := runScrubRow(t, reg, entries, row, "json", 1)
	f := run.fake
	f.mu.Lock()
	defer f.mu.Unlock()
	out := severalRun{stdout: run.stdout, ce: run.ce, requests: len(f.gets) + len(f.lists) + len(f.writes)}
	for _, g := range f.gets {
		if f.isKind(g.gvr) {
			out.read = append(out.read, g.name)
		}
	}
	return out
}

// handleMatchName is the id of the one object a get of a kind with a Handle
// lists, and handleMatchText the text that every field a user knows the object
// by has: a get of that text finds no object and the lookup names the object.
const (
	handleMatchName = "handle-match"
	handleMatchText = "missing"
)

// lookupKind reports whether a name that is not found on k is explained by a
// lookup of the objects: a kind with a Handle, except the project, whose
// missing name the project lister explains.
func lookupKind(k kinds.Kind) bool { return k.Handle != nil && k.Key != "project" }

func nameSet(names []string) map[string]bool {
	out := map[string]bool{}
	for _, n := range names {
		out[n] = true
	}
	return out
}

// dedicatedGetRow is a get command no kind row generates the run of, with a
// fake of the server it reads.
type dedicatedGetRow struct {
	command string
	run     func(t *testing.T, reg *runtime.Registry, entries map[string]entry, in severalInput) severalRun
}

// dedicatedGetRows are the gets in getUnrowedCommands that take several
// names.
func dedicatedGetRows() []dedicatedGetRow {
	return []dedicatedGetRow{
		{command: "get clusterregistrationtoken", run: func(t *testing.T, reg *runtime.Registry, entries map[string]entry, in severalInput) severalRun {
			t.Helper()
			root := &crtSeveralRoot{missing: nameSet(in.missing), refused: nameSet(in.refused)}
			values := map[string]string{"namespace": scrubCluster}
			maps.Copy(values, in.values)
			run := runDedicatedGet(t, reg, entries, "get clusterregistrationtoken", runDeps{roots: root}, in, values)
			run.read, run.requests = root.requested()
			return run
		}},
		{command: "get cloud-credential", run: func(t *testing.T, reg *runtime.Registry, entries map[string]entry, in severalInput) severalRun {
			t.Helper()
			f := &credentialSeveralFake{scrubFake: &scrubFake{}, missing: nameSet(in.missing), refused: nameSet(in.refused)}
			run := runDedicatedGet(t, reg, entries, "get cloud-credential", runDeps{clients: f, roots: fieldCoverageRoots{}}, in, in.values)
			run.read, run.requests = f.requested()
			return run
		}},
	}
}

// runDedicatedGet runs command with deps and the input in through the
// pipeline, in json.
func runDedicatedGet(t *testing.T, reg *runtime.Registry, entries map[string]entry, command string, deps runDeps, in severalInput, values map[string]string) severalRun {
	t.Helper()
	e, ok := entries[command]
	require.True(t, ok, "no command %q", command)
	var out, errOut bytes.Buffer
	_, ce := runtime.Run(t.Context(), e.make(deps), fieldCoverageInput{args: in.args, values: values, bools: in.bools},
		runtime.IO{Out: &out, Err: &errOut, Format: "json", Capability: scrubAllowAll{}, Projects: scrubProjects{}}, reg.Binding(command))
	return severalRun{stdout: out.String(), ce: ce}
}

// crtSeveralRoot responds to the Steve read of one cluster registration token
// with a token of that name, NOT_FOUND for a missing name and the
// authorizer's refusal for a refused one, and records the names read.
type crtSeveralRoot struct {
	missing, refused map[string]bool
	mu               sync.Mutex
	paths            []string
}

const crtSeveralPath = "/v1/management.cattle.io.clusterregistrationtokens/"

func (r *crtSeveralRoot) Root() (engine.RootClient, error) { return r, nil }

func (r *crtSeveralRoot) GetJSON(_ context.Context, path string) ([]byte, error) {
	r.mu.Lock()
	r.paths = append(r.paths, path)
	r.mu.Unlock()
	rest, ok := strings.CutPrefix(path, crtSeveralPath)
	ns, name, named := strings.Cut(rest, "/")
	switch {
	case !ok || !named:
		return nil, clierr.New(clierr.CodeGeneric, "unexpected read "+path)
	case r.missing[name]:
		return nil, clierr.New(clierr.CodeNotFound, "clusterregistrationtoken not found: "+name)
	case r.refused[name]:
		return nil, clierr.New(clierr.CodeRBAC, "clusterregistrationtokens "+name+" is forbidden")
	}
	return json.Marshal(map[string]any{
		"id":       ns + "/" + name,
		"metadata": map[string]any{"namespace": ns, "name": name},
		"spec":     map[string]any{"clusterName": ns},
		"status":   map[string]any{"token": "tok-" + name, "expiresAt": "2099-01-01T00:00:00Z"},
	})
}

func (r *crtSeveralRoot) requested() ([]string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var names []string
	for _, p := range r.paths {
		rest, _ := strings.CutPrefix(p, crtSeveralPath)
		_, name, _ := strings.Cut(rest, "/")
		names = append(names, name)
	}
	return names, len(r.paths)
}

// credentialSeveralFake serves the cloud credential Secrets of
// cattle-global-data to a caller who may not list them: the list is refused,
// and the command reads each name with one Get, which returns a credential of
// that name, NOT_FOUND for a missing name and the authorizer's refusal for a
// refused one.
type credentialSeveralFake struct {
	*scrubFake
	missing, refused map[string]bool
	names            []string
	listed           int
}

var credentialSecrets = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

func (f *credentialSeveralFake) Cluster(context.Context, string) (engine.ClusterClient, error) {
	return f, nil
}

func (f *credentialSeveralFake) List(_ context.Context, gvr schema.GroupVersionResource, ns, _ string) (*unstructured.UnstructuredList, error) {
	f.mu.Lock()
	f.listed++
	f.mu.Unlock()
	return nil, scrubRefusal(gvr, ns, "")
}

func (f *credentialSeveralFake) Get(_ context.Context, _ schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	f.mu.Lock()
	f.names = append(f.names, name)
	f.mu.Unlock()
	switch {
	case f.refused[name]:
		return nil, scrubRefusal(credentialSecrets, ns, name)
	case f.missing[name]:
		return nil, clierr.New(clierr.CodeNotFound, "secrets "+name+" not found")
	}
	obj := credentialSecret(ns, name)
	return &obj, nil
}

func (f *credentialSeveralFake) requested() ([]string, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.names), f.listed + len(f.names)
}

// credentialSecret is a cloud credential Secret named name.
func credentialSecret(ns, name string) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": name, "namespace": ns, "annotations": map[string]any{"field.cattle.io/name": name}},
		"data":     map[string]any{"amazonec2credentialConfig-accessKey": "a2V5"},
	}}
}

// credentialSteveRoot serves the Steve list of the Secrets of
// cattle-global-data with one credential, named name, and records the paths.
type credentialSteveRoot struct {
	name  string
	mu    sync.Mutex
	paths []string
}

func (r *credentialSteveRoot) Root() (engine.RootClient, error) { return r, nil }

func (r *credentialSteveRoot) GetJSON(_ context.Context, path string) ([]byte, error) {
	r.mu.Lock()
	r.paths = append(r.paths, path)
	r.mu.Unlock()
	if path != "/v1/secrets/cattle-global-data?excludeValues=data" {
		return nil, clierr.New(clierr.CodeGeneric, "unexpected read "+path)
	}
	item := map[string]any{
		"metadata": map[string]any{"name": r.name, "namespace": "cattle-global-data", "annotations": map[string]any{"field.cattle.io/name": r.name}},
		"data":     map[string]any{"amazonec2credentialConfig-accessKey": ""},
	}
	return json.Marshal(map[string]any{"type": "collection", "revision": "1", "count": 1, "data": []any{item}})
}

// TestGetCloudCredentialReportsEveryMissingNameAfterASteveList asserts that,
// in a get cloud-credential whose list was read through the Steve API, a name
// that is not in that list and whose read responds with 403 is a missing name:
// the get reads every name and ends with one NOT_FOUND that has every missing
// name, and one such name alone ends with the NOT_FOUND of the list.
func TestGetCloudCredentialReportsEveryMissingNameAfterASteveList(t *testing.T) {
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	entries := map[string]entry{}
	for _, e := range buildEntries() {
		entries[e.make(runDeps{}).Describe().Name] = e
	}
	for _, tt := range []struct {
		name    string
		args    []string
		message string
	}{
		{name: "refused, found, missing", args: []string{"refused", scrubObjectName, "gone"},
			message: "2 of the 3 cloud credentials you named were not found: 'refused', 'gone'"},
		{name: "one refused name", args: []string{"refused"},
			message: "cloud credential not found among the cloud credentials you have permission to get: refused"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := &credentialSeveralFake{scrubFake: &scrubFake{}, missing: nameSet([]string{"gone"}), refused: nameSet([]string{"refused"})}
			root := &credentialSteveRoot{name: scrubObjectName}
			in := severalInput{args: tt.args}
			run := runDedicatedGet(t, wr.reg, entries, "get cloud-credential", runDeps{clients: f, roots: root}, in, nil)
			run.read, run.requests = f.requested()
			require.NotNil(t, run.ce, "the refused name fails the command")
			assert.Equal(t, clierr.CodeNotFound, run.ce.Code, run.ce.Message)
			assert.Equal(t, 4, run.ce.ExitCode())
			assert.Equal(t, tt.message, run.ce.Message)
			assert.Equal(t, tt.args, readNames(run.read, tt.args...), "every name is read")
			for _, p := range root.paths {
				assert.Equal(t, "/v1/secrets/cattle-global-data?excludeValues=data", p)
			}
			assert.Len(t, root.paths, len(tt.args), "one Steve list for each name read")
			requireNoObjectPrinted(t, "get cloud-credential", run)
		})
	}
}

// severalNamesNotChecked are the flags a rule for several names refuses that
// a get does not declare, by command, each with the reason the variant does
// not run there.
var severalNamesNotChecked = map[string]string{
	"get clusterregistrationtoken --wait":    "reads one Steve response and never waits",
	"get clusterregistrationtoken --for":     "reads one Steve response and never waits",
	"get clusterregistrationtoken --timeout": "reads one Steve response and never waits",
	"get cloud-credential --wait":            "declares no flags",
	"get cloud-credential --for":             "declares no flags",
	"get cloud-credential --timeout":         "declares no flags",
	"get cloud-credential --" + flagSelector: "declares no flags",
}

const flagSelector = "selector"

// requireRefusedBeforeAnyRequest asserts a VALIDATION refusal (exit 2) and no
// request.
func requireRefusedBeforeAnyRequest(t *testing.T, command string, run severalRun) {
	t.Helper()
	require.NotNil(t, run.ce, "%s: want a refusal", command)
	assert.Equal(t, clierr.CodeValidation, run.ce.Code, "%s: %s", command, run.ce.Message)
	assert.Equal(t, 2, run.ce.ExitCode(), command)
	assert.Zero(t, run.requests, "%s: no request before the refusal", command)
}

// requireNoObjectPrinted asserts the output is the error envelope alone.
func requireNoObjectPrinted(t *testing.T, command string, run severalRun) {
	t.Helper()
	if run.stdout == "" {
		return
	}
	var env output.Envelope
	require.NoError(t, json.Unmarshal([]byte(run.stdout), &env), command)
	assert.Equal(t, "Error", env.Kind, "%s: only the error is printed", command)
}

// TestGetRulesForSeveralNamesHoldForEveryGet asserts, for the get of every
// kind row and for the dedicated gets, that two names are refused with a
// usage error before any request when a name is given twice, with --wait, with
// --for, with --timeout and with --selector. A get that does not declare one
// of those flags skips that run, and the skips are exactly the rows of
// severalNamesNotChecked. Every get of the manifest with no row here takes no
// argument.
func TestGetRulesForSeveralNamesHoldForEveryGet(t *testing.T) {
	two := []string{scrubObjectName, scrubSecondName}
	variants := []struct {
		name, flag string
		in         severalInput
	}{
		{name: "a name typed twice", in: severalInput{args: []string{scrubObjectName, scrubObjectName}}},
		{name: "two names with --wait", flag: "wait", in: severalInput{args: two, bools: map[string]bool{"wait": true}}},
		{name: "two names with --for", flag: "for", in: severalInput{args: two, values: map[string]string{"for": "condition=Ready"}}},
		{name: "two names with --timeout", flag: "timeout", in: severalInput{args: two, values: map[string]string{"timeout": "5m"}}},
		{name: "two names with --selector", flag: flagSelector, in: severalInput{args: two, values: map[string]string{flagSelector: "app=web"}}},
	}
	skipped := map[string]bool{}
	rows := severalNamesRows(t)
	require.NotEmpty(t, rows)
	for _, row := range rows {
		for _, v := range variants {
			if v.flag != "" && !row.declares(v.flag) {
				skipped[row.command+" --"+v.flag] = true
				continue
			}
			t.Run(row.command+"/"+v.name, func(t *testing.T) {
				requireRefusedBeforeAnyRequest(t, row.command, row.run(t, v.in))
			})
		}
	}
	m, err := buildManifest("v-test")
	require.NoError(t, err)
	covered := map[string]bool{}
	for _, row := range rows {
		covered[row.command] = true
	}
	for _, c := range m.Commands {
		if strings.HasPrefix(c.Name, "get ") && !covered[c.Name] {
			assert.Empty(t, c.Args, "%s takes a name and has no row here", c.Name)
		}
	}
	assert.Equal(t, slices.Sorted(maps.Keys(severalNamesNotChecked)), slices.Sorted(maps.Keys(skipped)),
		"the gets that skip a run are the rows of severalNamesNotChecked")
	for key, reason := range severalNamesNotChecked {
		assert.NotEmpty(t, reason, key)
	}
}

// severalNamesProjectNotChecked are the gets that take --project but do not
// check a name against the project, each with the reason; every other get
// that takes --project checks each name.
func severalNamesProjectNotChecked(k kinds.Kind) (string, bool) {
	switch {
	case k.ProjectBackingNamespace:
		return "--project names the namespace the objects are read in; a name is not checked against the project", true
	case k.Policy == kinds.NSPlain:
		return "--namespace must be one of the project's namespaces, and every name is read in it", true
	}
	return "", false
}

// TestGetSeveralNamesUnderAProjectChecksEveryName asserts that a get that
// checks a name against --project refuses two names when the second is
// outside the project, with the refusal a get of that name alone gets. The
// gets that take --project and check no name are exactly those
// severalNamesProjectNotChecked names.
func TestGetSeveralNamesUnderAProjectChecksEveryName(t *testing.T) {
	project := map[string]string{"project": scrubProjectID}
	checked := 0
	for _, row := range severalNamesRows(t) {
		if !row.declares("project") {
			continue
		}
		k := severalNamesKind(row.command)
		require.NotNil(t, k, "%s takes --project and is not a kind row; give it a row here", row.command)
		if reason, skip := severalNamesProjectNotChecked(*k); skip {
			assert.NotEmpty(t, reason)
			continue
		}
		checked++
		t.Run(row.command, func(t *testing.T) {
			alone := row.run(t, severalInput{args: []string{scrubSecondName}, values: project})
			require.NotNil(t, alone.ce, "%s: %s is outside the project", row.command, scrubSecondName)
			run := row.run(t, severalInput{args: []string{"ns1", scrubSecondName}, values: project})
			require.NotNil(t, run.ce, "%s: the second name is outside the project", row.command)
			assert.Equal(t, alone.ce.Code, run.ce.Code)
			assert.Equal(t, alone.ce.Message, run.ce.Message)
			requireNoObjectPrinted(t, row.command, run)
		})
	}
	assert.Equal(t, 1, checked, "the namespace kind checks each name against the project")
}

// TestGetSeveralNamesFailsWhenANameIsMissing asserts, for every get that takes
// several names, that one missing name among others fails the command with
// the error a get of that name alone gets (NOT_FOUND, exit 4), that two
// missing names give one NOT_FOUND that names both, and that no object is
// printed. Every name is read, in the order typed.
func TestGetSeveralNamesFailsWhenANameIsMissing(t *testing.T) {
	for _, row := range severalNamesRows(t) {
		t.Run(row.command, func(t *testing.T) {
			alone := row.run(t, severalInput{args: []string{"missing"}, missing: []string{"missing"}})
			require.NotNil(t, alone.ce, row.command)

			run := row.run(t, severalInput{args: []string{scrubObjectName, "missing"}, missing: []string{"missing"}})
			require.NotNil(t, run.ce, "%s: a missing name fails the command", row.command)
			assert.Equal(t, clierr.CodeNotFound, run.ce.Code)
			assert.Equal(t, 4, run.ce.ExitCode())
			assert.Equal(t, alone.ce.Message, run.ce.Message)
			assert.Equal(t, alone.ce.Hint, run.ce.Hint)
			assert.Equal(t, alone.ce.Candidates, run.ce.Candidates)
			if k := severalNamesKind(row.command); k != nil && lookupKind(*k) {
				assert.NotEmpty(t, alone.ce.Candidates, "%s: the lookup names the object the missing name is the text of", row.command)
			}
			requireNoObjectPrinted(t, row.command, run)

			run = row.run(t, severalInput{args: []string{"gone-1", scrubObjectName, "gone-2"}, missing: []string{"gone-1", "gone-2"}})
			require.NotNil(t, run.ce, "%s: two missing names fail the command", row.command)
			assert.Equal(t, clierr.CodeNotFound, run.ce.Code)
			assert.Contains(t, run.ce.Message, "2 of the 3 ")
			assert.Contains(t, run.ce.Message, "'gone-1', 'gone-2'")
			assert.Equal(t, []string{"gone-1", scrubObjectName, "gone-2"}, readNames(run.read, "gone-1", scrubObjectName, "gone-2"), row.command)
			requireNoObjectPrinted(t, row.command, run)
		})
	}
}

// readNames keeps the names of want among read, in the order read: a lookup
// after a name is not found may read other objects.
func readNames(read []string, want ...string) []string {
	var out []string
	for _, n := range read {
		if slices.Contains(want, n) && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// TestGetSeveralNamesARefusalIsTheOnlyErrorShown asserts, for every get that
// takes several names, that a refusal of the read of one name stops the
// command and is the only error shown (RBAC, exit 6), whether a missing name
// comes before it or after it, and that the names after the refused one are
// not read.
func TestGetSeveralNamesARefusalIsTheOnlyErrorShown(t *testing.T) {
	for _, row := range severalNamesRows(t) {
		t.Run(row.command, func(t *testing.T) {
			for _, tt := range []struct {
				name  string
				args  []string
				reads []string
			}{
				{name: "missing, then refused", args: []string{"gone", "refused", scrubObjectName}, reads: []string{"gone", "refused"}},
				{name: "refused, then missing", args: []string{"refused", "gone", scrubObjectName}, reads: []string{"refused"}},
			} {
				run := row.run(t, severalInput{args: tt.args, missing: []string{"gone"}, refused: []string{"refused"}})
				require.NotNil(t, run.ce, "%s %s: the refusal fails the command", row.command, tt.name)
				assert.Equal(t, clierr.CodeRBAC, run.ce.Code, "%s %s: %s", row.command, tt.name, run.ce.Message)
				assert.Equal(t, 6, run.ce.ExitCode())
				assert.Equal(t, tt.reads, readNames(run.read, tt.args...), "%s %s: the names read", row.command, tt.name)
				requireNoObjectPrinted(t, row.command, run)
			}
		})
	}
}

// dedicatedGetProblems returns a message for each command of commands that is
// in unrowed, has an argument, and either does not repeat its last argument or
// has no row in rows: a get no kind row generates takes several names and has
// a row of its own.
func dedicatedGetProblems(commands []runtime.SchemaCommand, unrowed map[string]string, rows map[string]bool) []string {
	var problems []string
	for _, c := range commands {
		if _, ok := unrowed[c.Name]; !ok || len(c.Args) == 0 {
			continue
		}
		if !runtime.RepeatsLastArg(c.Args) {
			problems = append(problems, c.Name+" takes one name: its last argument must be of type stringSlice")
		}
		if !rows[c.Name] {
			problems = append(problems, c.Name+" takes a name and has no row in dedicatedGetRows")
		}
	}
	return problems
}

// TestGetSeveralNamesAFailureOfRoutingIsTheOnlyErrorShown asserts, for every
// get that declares --cluster, that a cluster id or name that no cluster has
// (NOT_FOUND, like a missing name) given with two names fails the command with
// the error a get of one name gives: not counted as missing names, and with no
// read of any name. A get that does not declare --cluster has no cluster to
// fail on, and a get of objects in a project's backing namespace takes
// --cluster only with --project, which names the cluster the project is in.
func TestGetSeveralNamesAFailureOfRoutingIsTheOnlyErrorShown(t *testing.T) {
	checked := 0
	for _, row := range severalNamesRows(t) {
		if !row.declares("cluster") {
			continue
		}
		if k := severalNamesKind(row.command); k != nil && k.ProjectBackingNamespace {
			continue
		}
		checked++
		t.Run(row.command, func(t *testing.T) {
			values := map[string]string{"cluster": "nope"}
			alone := row.run(t, severalInput{args: []string{scrubObjectName}, values: values, noCluster: "nope"})
			require.NotNil(t, alone.ce, row.command)
			require.Equal(t, clierr.CodeNotFound, alone.ce.Code, "%s: %s", row.command, alone.ce.Message)

			run := row.run(t, severalInput{args: []string{scrubObjectName, scrubSecondName}, values: values, noCluster: "nope"})
			require.NotNil(t, run.ce, row.command)
			assert.Equal(t, alone.ce.Code, run.ce.Code)
			assert.Equal(t, alone.ce.Message, run.ce.Message)
			assert.NotContains(t, run.ce.Message, "were not found", row.command)
			assert.Empty(t, run.read, "%s: no name is read", row.command)
			requireNoObjectPrinted(t, row.command, run)
		})
	}
	assert.NotZero(t, checked)
}

// TestDedicatedGetProblemsNamesAGetThatTakesOneName asserts that
// dedicatedGetProblems reports a get with a string argument, and a get with
// a repeating argument and no row.
func TestDedicatedGetProblemsNamesAGetThatTakesOneName(t *testing.T) {
	commands := []runtime.SchemaCommand{
		{Name: "get one", Args: []runtime.ArgSpec{{Name: "name", Type: "string"}}},
		{Name: "get several", Args: []runtime.ArgSpec{{Name: "name", Type: "stringSlice"}}},
		{Name: "get none"},
	}
	unrowed := map[string]string{"get one": "reason", "get several": "reason", "get none": "reason"}
	problems := dedicatedGetProblems(commands, unrowed, map[string]bool{"get one": true})
	assert.Equal(t, []string{
		"get one takes one name: its last argument must be of type stringSlice",
		"get several takes a name and has no row in dedicatedGetRows",
	}, problems)
}

// TestDedicatedGetsReadEveryName asserts that each get that no kind row
// generates and that takes a name has a row in dedicatedGetRows and a
// repeating argument, and that each row reads every name and returns the
// objects in the order typed.
func TestDedicatedGetsReadEveryName(t *testing.T) {
	m, err := buildManifest("v-test")
	require.NoError(t, err)
	rows := map[string]bool{}
	for _, d := range dedicatedGetRows() {
		rows[d.command] = true
	}
	assert.Empty(t, dedicatedGetProblems(m.Commands, getUnrowedCommands, rows))
	for _, row := range severalNamesRows(t) {
		if !rows[row.command] {
			continue
		}
		t.Run(row.command, func(t *testing.T) {
			run := row.run(t, severalInput{args: []string{scrubSecondName, scrubObjectName}})
			require.Nil(t, run.ce, "%s: %v", row.command, run.ce)
			var env struct {
				Kind string           `json:"kind"`
				Data []map[string]any `json:"data"`
			}
			require.NoError(t, json.Unmarshal([]byte(run.stdout), &env))
			assert.True(t, strings.HasSuffix(env.Kind, "List"), env.Kind)
			var got []string
			for _, obj := range env.Data {
				name, _ := obj["name"].(string) // a cluster registration token
				if secretName, ok := obj["secretName"].(string); ok {
					name = secretName // a cloud credential
				}
				got = append(got, name)
			}
			assert.Equal(t, []string{scrubSecondName, scrubObjectName}, got)
			assert.Equal(t, []string{scrubSecondName, scrubObjectName}, readNames(run.read, scrubSecondName, scrubObjectName))
		})
	}
}
