package cli

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

// ccValueRefusal is the error text of a Steve response that has a value of data.
const ccValueRefusal = "the Steve API returned a cloud credential value that the CLI asked it to leave out; report this as a defect in rancher-cli"

// ccSteveCredentialList is the Steve list of the Secrets of cattle-global-data
// with the one Secret stored: every value of data is "" when leftOut is true.
func ccSteveCredentialList(stored string, leftOut bool) string {
	var item map[string]any
	if err := json.Unmarshal([]byte(stored), &item); err != nil {
		panic(err)
	}
	meta, _ := item["metadata"].(map[string]any)
	meta["namespace"] = "cattle-global-data"
	item["id"], item["type"] = "cattle-global-data/"+meta["name"].(string), "secret"
	if data, ok := item["data"].(map[string]any); ok && leftOut {
		for k := range data {
			data[k] = ""
		}
	}
	raw, _ := json.Marshal(map[string]any{"type": "collection", "revision": "1", "count": 1, "data": []any{item}})
	return string(raw)
}

// ccValueRow is one command line of TestNoCloudCredentialCommandShowsAValue:
// the whole line before "-o", what it reads from stdin, the kind of its output
// and the Steve requests that a caller whose Kubernetes list is refused sends.
// refusal says that the row also runs with a Steve response that has a value.
type ccValueRow struct {
	name       string
	argv       []string
	stdin      string
	kind       string
	steveLists int
	refusal    bool
}

// ccValueRows are the commands that read the list of the cloud credentials,
// each run for every caller and format. A write runs with --dry-run.
var ccValueRows = []ccValueRow{
	{name: "get cloud-credential", argv: []string{"get", "cloud-credential"}, kind: "CloudCredentialList", steveLists: 1, refusal: true},
	{name: "get cloud-credential cc-abcde", argv: []string{"get", "cloud-credential", "cc-abcde"}, kind: "CloudCredential", steveLists: 1, refusal: true},
	{name: "get cloud-credential prod", argv: []string{"get", "cloud-credential", "prod"}, kind: "CloudCredential", steveLists: 1},
	{name: "get cloud-credential cattle-global-data:cc-abcde", argv: []string{"get", "cloud-credential", "cattle-global-data:cc-abcde"}, kind: "CloudCredential", steveLists: 1},
	{name: "create cloud-credential", argv: []string{"create", "cloud-credential", "amazonec2", "fresh", "--set", "accessKey=AKIAFAKEEXAMPLE", "--from-file", "secretKey=-", "--dry-run"},
		stdin: ccCanary + "\n", kind: "Effect", steveLists: 1, refusal: true},
	{name: "patch cloud-credential", argv: []string{"patch", "cloud-credential", "cc-abcde", "--description", "new", "--dry-run"}, kind: "Effect", steveLists: 1, refusal: true},
	{name: "patch cloud-credential --display-name", argv: []string{"patch", "cloud-credential", "cattle-global-data:cc-abcde", "--display-name", "renamed", "--dry-run"}, kind: "Effect", steveLists: 2},
	{name: "delete cloud-credential", argv: []string{"delete", "cloud-credential", "cc-abcde", "--dry-run"}, kind: "Effect", steveLists: 1, refusal: true},
}

// cloudCredentialReaderCallerRows maps "<file>:<function>" of each function of
// internal/engine/provisioning outside cloudcredread.go that calls
// listCredentials or readCredential to the rows of ccValueRows that run it.
var cloudCredentialReaderCallerRows = map[string][]string{
	"cloudcred.go:resolveCredential": {"get cloud-credential cc-abcde", "get cloud-credential prod", "get cloud-credential cattle-global-data:cc-abcde",
		"patch cloud-credential", "patch cloud-credential --display-name", "delete cloud-credential"},
	"cloudcred.go:getCloudCredCmd.Execute": {"get cloud-credential"},
	"cloudcred.go:selectCredentialByID":    {"patch cloud-credential", "patch cloud-credential --display-name", "delete cloud-credential"},
	"cloudcredwrite.go:checkDisplayName":   {"create cloud-credential", "patch cloud-credential --display-name"},
}

// ccCompletionRow is one Tab completion line of
// TestNoCloudCredentialCommandShowsAValue: the words before the current word,
// the candidates, and whether the site then reads the node drivers.
type ccCompletionRow struct {
	name        string
	words       []string
	want        []string
	nodeDrivers bool
}

// ccCompletionRows are the six sites that complete a cloud credential. Each
// runs for the administrator and for a caller whose Kubernetes list is refused.
var ccCompletionRows = []ccCompletionRow{
	{name: "get cloud-credential", words: []string{"get", "cloud-credential"}, want: []string{"cc-abcde:prod", "prod:cc-abcde"}},
	{name: "patch cloud-credential", words: []string{"patch", "cloud-credential"}, want: []string{"cc-abcde:prod"}},
	{name: "delete cloud-credential", words: []string{"delete", "cloud-credential"}, want: []string{"cc-abcde:prod"}},
	{name: "create cluster --cloud-credential", words: []string{"create", "cluster", "node-1", "--cloud-credential"}, want: []string{"cc-abcde:prod"}},
	{name: "patch cloud-credential --set", words: []string{"patch", "cloud-credential", "cc-abcde", "--set"}, want: []string{"accessKey=", "defaultRegion="}, nodeDrivers: true},
	{name: "patch cloud-credential --from-file", words: []string{"patch", "cloud-credential", "cc-abcde", "--from-file"}, want: []string{"secretKey="}, nodeDrivers: true},
}

// ccCompletionServer serves what the completion of a cloud credential reads
// and records "GET " and the request URI of every request. The Steve list has
// the stored credential, with every value of data "" when the query is
// excludeValues=data and steveIgnoresQuery is false. The Kubernetes list has
// the stored values, or responds with 403 when listRefused is true.
func ccCompletionServer(t *testing.T, listRefused, steveIgnoresQuery bool) (*httptest.Server, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, "GET "+r.URL.RequestURI())
		mu.Unlock()
		switch r.URL.Path {
		case ccSteveSecrets:
			leftOut := r.URL.Query().Get("excludeValues") == "data" && !steveIgnoresQuery
			writeKubeJSON(w, http.StatusOK, ccSteveCredentialList(ccStoredSecret(false, "amazonec2"), leftOut))
		case ccSteveNodeDrv:
			writeKubeJSON(w, http.StatusOK, ccSteveNodeDriverList(false))
		case ccSecrets:
			if listRefused {
				writeKubeJSON(w, http.StatusForbidden, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403,"message":"secrets is forbidden: User cannot list"}`)
				return
			}
			writeKubeJSON(w, http.StatusOK, `{"apiVersion":"v1","kind":"SecretList","items":[`+ccStoredSecret(false, "amazonec2")+`]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// ccConfigFiles returns the content of every file under dir.
func ccConfigFiles(dir string) string {
	var b strings.Builder
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			raw, _ := os.ReadFile(p)
			b.Write(raw)
		}
		return nil
	})
	return b.String()
}

// ccCompletionCheck runs the Tab completion of row against ccCompletionServer
// and asserts the candidates, the requests, and that no form of the stored
// value or of the stored annotation is in the candidates, the trace or the
// files under the config directory.
func ccCompletionCheck(t *testing.T, row ccCompletionRow, listRefused, steveIgnoresQuery bool) {
	t.Helper()
	srv, requests := ccCompletionServer(t, listRefused, steveIgnoresQuery)
	configDir := completionFixture(t, srv.URL, true)
	t.Setenv(config.EnvCompletionDebug, "1")
	stdout, trace := runCompletionTraced(t, row.words)

	want := []string{"GET " + ccSteveSecrets + "?excludeValues=data"}
	var candidates []string
	if !steveIgnoresQuery {
		candidates = row.want
		if row.nodeDrivers {
			want = append(want, "GET "+ccSteveNodeDrv)
		}
	}
	got := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	if stdout == "" {
		got = nil
	}
	assert.ElementsMatch(t, candidates, got)
	assert.Equal(t, want, requests(), "the Steve list with the values left out, and nothing else of the credentials")
	files := ccConfigFiles(configDir)
	for _, secret := range []string{ccStoredData, ccAnnotation} {
		for _, form := range ccForms(secret) {
			assert.NotContains(t, stdout, form, "stdout")
			assert.NotContains(t, trace, form, "the trace")
			assert.NotContains(t, files, form, "the files under the config directory")
		}
	}
}

// ccValueCheck runs the line of row with format and asserts its exit code, the
// warning of a list read through the Steve API, the Steve requests of a caller
// whose list is refused, and that no form of the stored value or of the stored
// annotation, or of the value on stdin, is in stdout, stderr, the decoded
// envelope, its warnings and error, or the files the run left, the telemetry
// events included.
func ccValueCheck(t *testing.T, newRoot func() *Command, opts ccOptions, listRefused bool, row ccValueRow, format, errMessage string, wantWarning bool) {
	t.Helper()
	ccEnableRecording(t)
	var posts []string
	stdout, stderr, code, files, dir := ccRunIn(t, newRoot, ccStubWith(opts, ccNorman{}, &posts, listRefused), append(slices.Clone(row.argv), "-o", format), row.stdin)
	require.Empty(t, posts, "a read and a preview send no write")
	if errMessage == "" {
		require.Zero(t, code, stderr)
	} else {
		require.Equal(t, clierr.New(clierr.CodeGeneric, "x").ExitCode(), code, stderr)
	}
	var decoded []string
	var envelope map[string]any
	switch {
	case format == "json" && errMessage == "":
		require.NoError(t, json.Unmarshal([]byte(stdout), &envelope), stdout)
	case format == "yaml" && errMessage == "":
		require.NoError(t, yaml.Unmarshal([]byte(stdout), &envelope), stdout)
	case format == "json":
		require.NoError(t, json.Unmarshal([]byte(stderr), &envelope), stderr)
	case format == "yaml":
		require.NoError(t, yaml.Unmarshal([]byte(stderr), &envelope), stderr)
	}
	if envelope != nil {
		decoded = ccStringLeaves(envelope)
		if errMessage == "" {
			assert.Equal(t, row.kind, envelope["kind"])
		} else {
			data, _ := envelope["data"].(map[string]any)
			errBody, _ := data["error"].(map[string]any)
			assert.Equal(t, clierr.CodeGeneric, errBody["code"])
			assert.Equal(t, errMessage, errBody["message"])
		}
	}
	if format == "table" && errMessage != "" {
		assert.Contains(t, stderr, errMessage)
	}
	warnings := stderr
	if envelope != nil {
		raw, _ := envelope["warnings"].([]any)
		warnings = strings.Join(ccStringLeaves(raw), "\n")
	}
	if wantWarning {
		assert.Contains(t, warnings, "only the cloud credentials you have permission to get are listed")
	} else {
		assert.NotContains(t, warnings, "only the cloud credentials you have permission to get are listed")
	}
	secrets := []string{ccStoredData, ccAnnotation}
	if row.stdin != "" {
		secrets = append(secrets, ccCanary)
	}
	for _, secret := range secrets {
		for _, form := range ccForms(secret) {
			assert.NotContains(t, stdout, form, "stdout")
			assert.NotContains(t, stderr, form, "stderr")
			assert.NotContains(t, strings.Join(decoded, "\n"), form, "the decoded envelope")
			assert.NotContains(t, files, form, "the files the run left")
		}
	}
	assert.NotEmpty(t, storedRuns(t, dir), "recording is on: the run left an event")
	if listRefused && opts.credentialsViaSteve {
		var steve []string
		for _, r := range secretSeen.all() {
			if strings.Contains(r, ccSteveSecrets) {
				steve = append(steve, r)
			}
		}
		want := make([]string, row.steveLists)
		for i := range want {
			want[i] = "GET " + ccSteveSecrets + "?excludeValues=data"
		}
		assert.Equal(t, want, steve, "each Steve list leaves the values out")
	}
}

// TestNoCloudCredentialCommandShowsAValue asserts, for each command that reads the
// list of the cloud credentials (the get, and the preview of create, patch and
// delete), as an administrator whose Kubernetes list responds without an error
// and as a caller whose list is refused and read through the Steve API, in
// text, json and yaml, that no form of a value of data, of a stored annotation
// or of a value on stdin reaches any output or the config directory, that the
// refused caller sends each Steve request with the values left out, and that a
// Steve response that has a value ends with GENERIC and the fixed refusal. The
// same holds for the Tab completion of each cloud credential site, which sends
// one Steve request with the values left out and offers nothing when the
// response has a value. It also asserts that each function that calls
// listCredentials or readCredential has rows here, and that no call of a
// function that takes the root client has the identifier nil as that argument.
// create cluster has no row here: its Plan sends a request that the stub of the
// cloud credential does not serve, and
// TestCreateClusterListsCloudCredentialsThroughSteveAfterA403 asserts its Steve
// request. Not parallel: it sets the environment.
func TestNoCloudCredentialCommandShowsAValue(t *testing.T) {
	restoreRawArgv(t)
	roots := wiredRoots(t)
	callers := map[string]struct {
		opts        ccOptions
		listRefused bool
	}{
		"administrator":           {opts: ccOptions{stored: true}},
		"caller refused the list": {opts: ccOptions{stored: true, credentialsViaSteve: true}, listRefused: true},
	}
	for _, row := range ccValueRows {
		for caller, c := range callers {
			for _, format := range []string{"table", "json", "yaml"} {
				t.Run(row.name+"/"+caller+"/"+format, func(t *testing.T) {
					wantWarning := c.listRefused && slices.Equal(row.argv, []string{"get", "cloud-credential"})
					ccValueCheck(t, roots, c.opts, c.listRefused, row, format, "", wantWarning)
				})
			}
		}
	}
	for _, row := range ccValueRows {
		if !row.refusal {
			continue
		}
		for _, format := range []string{"table", "json", "yaml"} {
			t.Run("a Steve response with a value/"+row.name+"/"+format, func(t *testing.T) {
				row.steveLists = 1
				ccValueCheck(t, roots, ccOptions{stored: true, credentialsViaSteve: true, steveIgnoresQuery: true}, true, row, format, ccValueRefusal, false)
			})
		}
	}

	for _, row := range ccCompletionRows {
		for caller, listRefused := range map[string]bool{"administrator": false, "caller refused the list": true} {
			t.Run("completion/"+row.name+"/"+caller, func(t *testing.T) {
				ccCompletionCheck(t, row, listRefused, false)
			})
		}
		t.Run("completion/"+row.name+"/a Steve response with a value", func(t *testing.T) {
			ccCompletionCheck(t, row, true, true)
		})
	}

	callsOf := ccReaderCalls(t)
	t.Run("every caller of the reader has rows", func(t *testing.T) {
		rowNames := map[string]bool{}
		for _, row := range ccValueRows {
			rowNames[row.name] = true
		}
		found := map[string]bool{}
		for _, call := range callsOf {
			if !ccReaderCallees[call.callee] {
				continue
			}
			found[call.function] = true
			assert.Contains(t, cloudCredentialReaderCallerRows, call.function, "%s calls %s and has no row in cloudCredentialReaderCallerRows", call.function, call.callee)
		}
		for function, rows := range cloudCredentialReaderCallerRows {
			assert.True(t, found[function], "%s has rows and calls neither listCredentials nor readCredential", function)
			for _, name := range rows {
				assert.True(t, rowNames[name], "%s names the row %q, which is not a row of ccValueRows", function, name)
			}
		}
	})
	// The scan sees only the identifier nil as the third argument of a call
	// inside internal/engine/provisioning. It does not see a nil that reaches
	// the commands through a constructor in the wiring; the rows above, which
	// run patch, delete and create with a refused list, fail for such a nil
	// because they assert the Steve request.
	t.Run("no call has nil as the root client", func(t *testing.T) {
		for _, call := range callsOf {
			if ccRootCallees[call.callee] {
				assert.False(t, call.nilRoots, "%s calls %s with nil as the root client", call.function, call.callee)
			}
		}
	})
}

// TestCreateClusterListsCloudCredentialsThroughSteveAfterA403 asserts that
// create cluster --cloud-credential, run through the command tree with
// --dry-run by a caller whose Kubernetes list of the Secrets responds with 403,
// sends one Steve list with the values left out and no write, then reads the
// Secret once by its name, and ends with exit code 0 after the dry-run create
// of the cluster, whose body has the id of the credential. Not parallel: it
// sets the environment.
func TestCreateClusterListsCloudCredentialsThroughSteveAfterA403(t *testing.T) {
	restoreRawArgv(t)
	roots := wiredRoots(t)
	var posts []string
	argv := []string{"create", "cluster", "node-1", "--machine-config", "amazonec2config/mycfg", "--cloud-credential", "cc-abcde", "--k8s-version", "v1.30.5+rke2r1", "--worker", "--dry-run"}
	stub := ccStubWith(ccOptions{stored: true, credentialsViaSteve: true}, ccNorman{}, &posts, true)
	var clusterBodies []string
	serve := func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/provisioning.cattle.io/v1/namespaces/fleet-default/clusters") {
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			clusterBodies = append(clusterBodies, string(body))
			writeKubeJSON(w, http.StatusCreated, string(body))
			return true
		}
		return stub(w, r)
	}
	_, stderr, code, _, _ := ccRunIn(t, roots, serve, argv, "")
	require.Empty(t, posts)
	assert.Zero(t, code, stderr)

	steveList := "GET " + ccSteveSecrets + "?excludeValues=data"
	secretGet := "GET " + ccSecrets + "/cc-abcde"
	var steve, gets, creates []int
	for i, r := range secretSeen.all() {
		switch {
		case strings.Contains(r, ccSteveSecrets):
			assert.Equal(t, steveList, r)
			steve = append(steve, i)
		case r == secretGet:
			gets = append(gets, i)
		case strings.HasPrefix(r, "POST ") && strings.Contains(r, "/provisioning.cattle.io/v1/namespaces/fleet-default/clusters"):
			creates = append(creates, i)
		}
	}
	require.Len(t, steve, 1, stderr)
	require.Len(t, gets, 1, "the GET of the Secret is sent once")
	require.Len(t, creates, 1, "the dry-run create of the cluster is sent once")
	assert.Less(t, steve[0], gets[0], "the GET of the Secret follows the Steve list")
	assert.Less(t, gets[0], creates[0], "the create follows the GET of the Secret")
	require.Len(t, clusterBodies, 1)
	var cluster map[string]any
	require.NoError(t, json.Unmarshal([]byte(clusterBodies[0]), &cluster))
	spec, _ := cluster["spec"].(map[string]any)
	assert.Equal(t, "cattle-global-data:cc-abcde", spec["cloudCredentialSecretName"])
}

// ccReaderCallees are the functions that read the Secrets of cattle-global-data
// for a command; each function that calls one needs rows in
// cloudCredentialReaderCallerRows.
var ccReaderCallees = map[string]bool{"listCredentials": true, "readCredential": true}

// ccRootCallees are the functions that take the root client as their third
// argument.
var ccRootCallees = map[string]bool{
	"listCredentials": true, "resolveCredential": true, "ResolveCloudCredential": true, "readStoredCredential": true, "checkDisplayName": true,
}

// ccReaderCall is one call of a function that reads the cloud credentials in a
// production file of internal/engine/provisioning: the enclosing function as
// "<file>:<function>", the callee, and whether the third argument, the root
// client of a callee in ccRootCallees, is the identifier nil.
type ccReaderCall struct {
	function, callee string
	nilRoots         bool
}

// ccReaderCalls parses the production files of internal/engine/provisioning
// and returns every call of a function of ccReaderCallees or ccRootCallees
// outside cloudcredread.go, which declares the reader.
func ccReaderCalls(t *testing.T) []ccReaderCall {
	t.Helper()
	dir := filepath.Join("..", "engine", "provisioning")
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var calls []ccReaderCall
	scanned := false
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "cloudcredread.go" {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		scanned = scanned || name == "cloudcred.go"
		for _, decl := range file.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			function := name + ":" + ccFuncName(fd)
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				id, ok := call.Fun.(*ast.Ident)
				if !ok || (!ccReaderCallees[id.Name] && !ccRootCallees[id.Name]) {
					return true
				}
				found := ccReaderCall{function: function, callee: id.Name}
				if ccRootCallees[id.Name] && len(call.Args) >= 3 {
					roots, isIdent := call.Args[2].(*ast.Ident)
					found.nilRoots = isIdent && roots.Name == "nil"
				}
				calls = append(calls, found)
				return true
			})
		}
	}
	require.True(t, scanned, "the scan reads cloudcred.go")
	return calls
}

// ccFuncName is "Type.Method" for a method and the name alone for a function.
func ccFuncName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	typ := fd.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	if id, ok := typ.(*ast.Ident); ok {
		return id.Name + "." + fd.Name.Name
	}
	return fd.Name.Name
}
