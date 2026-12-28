package cli

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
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

// ccValueRow is one command line of TestNoCloudCredentialCommandShowsAValue.
type ccValueRow struct {
	name string
	args []string
	kind string
}

// ccValueRows are the reads of a cloud credential that the test runs for each
// caller and format.
var ccValueRows = []ccValueRow{
	{name: "get cloud-credential", kind: "CloudCredentialList"},
	{name: "get cloud-credential cc-abcde", args: []string{"cc-abcde"}, kind: "CloudCredential"},
	{name: "get cloud-credential prod", args: []string{"prod"}, kind: "CloudCredential"},
	{name: "get cloud-credential cattle-global-data:cc-abcde", args: []string{"cattle-global-data:cc-abcde"}, kind: "CloudCredential"},
}

// cloudCredentialReaderCallerRows maps "<file>:<function>" of each function of
// internal/engine/provisioning outside cloudcredread.go that calls
// listCredentials to the rows of ccValueRows that run it.
var cloudCredentialReaderCallerRows = map[string][]string{
	"cloudcred.go:resolveCredential":       {"get cloud-credential cc-abcde", "get cloud-credential prod", "get cloud-credential cattle-global-data:cc-abcde"},
	"cloudcred.go:getCloudCredCmd.Execute": {"get cloud-credential"},
}

// cloudCredentialListsWithoutSteve maps "<file>:<function>" of each call of
// resolveCredential or listCredentials in internal/engine/provisioning that
// passes nil as the root client, to the reason. The list is then never read
// through the Steve API.
var cloudCredentialListsWithoutSteve = map[string]string{
	"cloudcred.go:ResolveCloudCredential": "the lookup of a write reads the Kubernetes list only",
	"cloudcred.go:readStoredCredential":   "the lookup of a write reads the Kubernetes list only",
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

// ccValueCheck runs argv with format and asserts its exit code, the warning of
// a list read through the Steve API, and that no form of the stored value or of
// the stored annotation is in stdout, stderr, the decoded envelope, its
// warnings and error, or the files the run left, the telemetry events included.
func ccValueCheck(t *testing.T, newRoot func() *Command, opts ccOptions, listRefused bool, argv []string, format, kind, errMessage string, wantWarning bool) {
	t.Helper()
	ccEnableRecording(t)
	var posts []string
	stdout, stderr, code, files, dir := ccRunIn(t, newRoot, ccStubWith(opts, ccNorman{}, &posts, listRefused), append(slices.Clone(argv), "-o", format), "")
	require.Empty(t, posts, "a read sends no write")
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
			assert.Equal(t, kind, envelope["kind"])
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
	for _, secret := range []string{ccStoredData, ccAnnotation} {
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
		assert.Equal(t, []string{"GET " + ccSteveSecrets + "?excludeValues=data"}, steve, "one Steve list with the values left out")
	}
}

// TestNoCloudCredentialCommandShowsAValue asserts, for each read of a cloud
// credential, as an administrator whose Kubernetes list responds without an error and as a
// caller whose list is refused and read through the Steve API, in text, json
// and yaml, that no form of a value of data or of a stored annotation reaches
// any output or the config directory, and that a Steve response that has a value
// ends with GENERIC and the fixed refusal. The same holds for the Tab
// completion of each cloud credential site, which sends one Steve request with
// the values left out and offers nothing when the response has a value. It also
// asserts that each caller of
// listCredentials has rows here, and that each call of the reader that passes
// no root client is listed with its reason. Not parallel: it sets the
// environment.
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
					argv := append([]string{"get", "cloud-credential"}, row.args...)
					wantWarning := c.listRefused && len(row.args) == 0
					ccValueCheck(t, roots, c.opts, c.listRefused, argv, format, row.kind, "", wantWarning)
				})
			}
		}
	}
	for _, args := range [][]string{nil, {"cc-abcde"}} {
		for _, format := range []string{"table", "json", "yaml"} {
			t.Run("a Steve response with a value/"+strings.Join(args, " ")+"/"+format, func(t *testing.T) {
				argv := append([]string{"get", "cloud-credential"}, args...)
				ccValueCheck(t, roots, ccOptions{stored: true, credentialsViaSteve: true, steveIgnoresQuery: true}, true, argv, format, "", ccValueRefusal, false)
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
			if call.callee != "listCredentials" {
				continue
			}
			found[call.function] = true
			assert.Contains(t, cloudCredentialReaderCallerRows, call.function, "%s calls listCredentials and has no row in cloudCredentialReaderCallerRows", call.function)
		}
		for function, rows := range cloudCredentialReaderCallerRows {
			assert.True(t, found[function], "%s has rows and does not call listCredentials", function)
			for _, name := range rows {
				assert.True(t, rowNames[name], "%s names the row %q, which is not a row of ccValueRows", function, name)
			}
		}
	})
	t.Run("every call without the root client is listed", func(t *testing.T) {
		found := map[string]bool{}
		for _, call := range callsOf {
			if !call.nilRoots {
				continue
			}
			found[call.function] = true
			assert.Contains(t, cloudCredentialListsWithoutSteve, call.function, "%s calls %s with nil roots and has no row in cloudCredentialListsWithoutSteve", call.function, call.callee)
		}
		for function := range cloudCredentialListsWithoutSteve {
			assert.True(t, found[function], "%s is in cloudCredentialListsWithoutSteve and passes no nil root client; remove the row", function)
		}
	})
}

// ccReaderCall is one call of listCredentials or resolveCredential in a
// production file of internal/engine/provisioning: the enclosing function as
// "<file>:<function>", the callee, and whether the root client argument is the
// identifier nil.
type ccReaderCall struct {
	function, callee string
	nilRoots         bool
}

// ccReaderCalls parses the production files of internal/engine/provisioning
// and returns every call of listCredentials and resolveCredential outside
// cloudcredread.go, which declares the reader.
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
				if !ok || (id.Name != "listCredentials" && id.Name != "resolveCredential") || len(call.Args) < 3 {
					return true
				}
				roots, isIdent := call.Args[2].(*ast.Ident)
				calls = append(calls, ccReaderCall{function: function, callee: id.Name, nilRoots: isIdent && roots.Name == "nil"})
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
