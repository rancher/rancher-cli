package projects

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/rancher/rancher-cli/internal/secret"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// fileCanary is a value that no refusal, preview or result the CLI writes may
// show.
const fileCanary = "s3cretcanary9"

// mapSource is the file source of these tests: the files it holds by path, and
// stdin under "-". Every read is recorded.
type mapSource struct {
	files map[string][]byte
	reads []string
}

func (m *mapSource) Read(path string) ([]byte, error) {
	m.reads = append(m.reads, path)
	b, ok := m.files[path]
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: path, Err: errors.New("no such file or directory")}
	}
	return slices.Clone(b), nil
}

// valueSource is a mapSource that is also an engine.ValueFileSource: the
// paths in stdin open to the invocation's own stdin and the paths in terminals
// open to a terminal. A file over the limit it is bound to is refused.
type valueSource struct {
	*mapSource
	stdin, terminals map[string]bool
}

func (v valueSource) ForValues(limit int) engine.ValueFile {
	return valueFiles{valueSource: v, limit: limit}
}

type valueFiles struct {
	valueSource
	limit int
}

func (f valueFiles) Read(path string) ([]byte, error) {
	if f.terminals[path] {
		f.reads = append(f.reads, path)
		return nil, engine.ErrFileIsTerminal
	}
	b, err := f.mapSource.Read(path)
	if err == nil && len(b) > f.limit {
		return nil, engine.ErrFileTooLarge
	}
	return b, err
}

func (f valueFiles) WasStdin(path string) bool { return path == "-" || f.stdin[path] }

// fileIn is the input of a create secret with --from-file arguments.
type fileIn struct {
	memberIn
	words    []string
	terminal bool
}

func (i fileIn) Secrets(name string) []secret.Value {
	if name != flagFromFile {
		return nil
	}
	var out []secret.Value
	for _, w := range i.words {
		out = append(out, secret.New(w))
	}
	return out
}

func (i fileIn) StdinTerminal() bool { return i.terminal }

func namespacedFileIn(literal string, words ...string) fileIn {
	s := map[string]string{"namespace": "team-a", "cluster": "c-x"}
	if literal != "" {
		s["from-literal"] = literal
	}
	return withFiles(memberIn{s: s, a: []string{"app-secret"}}, words...)
}

// withFiles adds --from-file arguments to a create secret input.
func withFiles(m memberIn, words ...string) fileIn {
	return fileIn{memberIn: m, words: words}
}

func encoded(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// TestCreateSecretFromFileStoresTheBytesInData asserts that a file given as
// key=path, and as a path alone, goes into the data field with the bytes of
// the file as they are (a final newline, CRLF line ends, a byte order mark and
// bytes that are not UTF-8 included), beside the stringData of --from-literal.
func TestCreateSecretFromFileStoresTheBytesInData(t *testing.T) {
	t.Parallel()
	binary := string([]byte{0xef, 0xbb, 0xbf, 0x00, 0xff, 0xfe, 'a'})
	src := &mapSource{files: map[string][]byte{
		"a.json":                      []byte("{\r\n\"auth\": \"x\"\r\n}\r\n"),
		filepath.Join("dir", "b.pem"): []byte(binary),
		"empty":                       nil,
	}}
	client := &memberClient{}
	cmd := NewCreateSecret(stubFactory{c: client}, src)

	_, _, err := planMember(t, t.Context(), cmd, namespacedFileIn("lit=v", ".dockerconfigjson=a.json", filepath.Join("dir", "b.pem"), "blank=empty"))
	require.NoError(t, err)

	data, _, _ := unstructured.NestedStringMap(client.created.Object, "data")
	assert.Equal(t, map[string]string{
		".dockerconfigjson": encoded("{\r\n\"auth\": \"x\"\r\n}\r\n"),
		"b.pem":             encoded(binary),
		"blank":             "",
	}, data, "the key of a path alone is the last element of the path")
	stringData, _, _ := unstructured.NestedStringMap(client.created.Object, "stringData")
	assert.Equal(t, map[string]string{"lit": "v"}, stringData)
}

// TestCreateSecretFromFileProjectScoped asserts that a file value reaches the
// data field of a project-scoped Secret.
func TestCreateSecretFromFileProjectScoped(t *testing.T) {
	t.Parallel()
	client := &memberClient{gets: map[string]*unstructured.Unstructured{"c-x/p-1": projectWithBackingNS("p-1", "p-backing-ns")}}
	cmd := NewCreateSecret(stubFactory{c: client}, &mapSource{files: map[string][]byte{"t.txt": []byte("tok")}})
	in := withFiles(memberIn{s: map[string]string{"project": "web", "cluster": "c-x"}, a: []string{"shared"}}, "token=t.txt")

	_, _, err := planMember(t, webProjectCtx(t), cmd, in)
	require.NoError(t, err)
	assert.Equal(t, "p-backing-ns", client.createdNS)
	data, _, _ := unstructured.NestedStringMap(client.created.Object, "data")
	assert.Equal(t, map[string]string{"token": encoded("tok")}, data)
	assert.NotContains(t, client.created.Object, "stringData")
}

// TestCreateSecretFromStdinDropsLeadingByteOrderMarks asserts that stdin read
// through key=- loses every UTF-8 byte order mark at its start and keeps a mark inside
// the text, a final newline and the line ends.
func TestCreateSecretFromStdinDropsLeadingByteOrderMarks(t *testing.T) {
	t.Parallel()
	const mark = "\ufeff"
	for name, tc := range map[string]struct{ stdin, want string }{
		"no mark":          {"line\r\nz\r\n", "line\r\nz\r\n"},
		"one mark":         {mark + "line\r\nz\r\n", "line\r\nz\r\n"},
		"two marks":        {mark + mark + "line\r\nz\r\n", "line\r\nz\r\n"},
		"a mark inside":    {"li" + mark + "ne\n", "li" + mark + "ne\n"},
		"a mark on line 2": {"line\n" + mark + "z", "line\n" + mark + "z"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &memberClient{}
			cmd := NewCreateSecret(stubFactory{c: client}, &mapSource{files: map[string][]byte{"-": []byte(tc.stdin)}})
			_, _, err := planMember(t, t.Context(), cmd, namespacedFileIn("", "k=-"))
			require.NoError(t, err)
			data, _, _ := unstructured.NestedStringMap(client.created.Object, "data")
			assert.Equal(t, map[string]string{"k": encoded(tc.want)}, data)
		})
	}
}

// TestCreateSecretFromFileRefusalsComeBeforeAnyRequestOrRead asserts that a
// malformed argument, a repeated key, stdin read twice or from a terminal and a
// bare - are VALIDATION errors with a fixed message, that none reads a file or
// stdin or makes a request, and that none quotes what was typed.
func TestCreateSecretFromFileRefusalsComeBeforeAnyRequestOrRead(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in      fileIn
		message string
	}{
		"an empty key":                         {namespacedFileIn("", "="+fileCanary), "the 1st --from-file has an empty key"},
		"an empty path":                        {namespacedFileIn("", fileCanary+"="), "the 1st --from-file has an empty path"},
		"more than one equals":                 {namespacedFileIn("", "a=b=c"+fileCanary), "the 1st --from-file has more than one \"=\"; a key and a path cannot contain \"=\""},
		"a bare dash":                          {namespacedFileIn("", "-"), "the 1st --from-file reads stdin and needs a key; give <key>=-"},
		"an empty word":                        {namespacedFileIn("", ""), "the 1st --from-file has an empty path"},
		"the second argument is bad":           {namespacedFileIn("", "a=b", "="+fileCanary), "the 2nd --from-file has an empty key"},
		"a key given twice":                    {namespacedFileIn("", "k=a", "k=b"), "the 1st --from-file and the 2nd --from-file give the same key; give each key once"},
		"a key given twice, not next to":       {namespacedFileIn("", "k=a", "x=b", "k=c"), "the 1st --from-file and the 3rd --from-file give the same key; give each key once"},
		"a key that is the canary":             {namespacedFileIn("", fileCanary+" x=f"), "the 1st --from-file has a key that is not valid for a Secret"},
		"a key that starts with two dots":      {namespacedFileIn("", "..a=f"), "the 1st --from-file has a key that is not valid for a Secret"},
		"a key that is not valid for a Secret": {namespacedFileIn("", "a b="+fileCanary), "the 1st --from-file has a key that is not valid for a Secret"},
		"a key that is two dots":               {namespacedFileIn("", "..=f"), "the 1st --from-file has a key that is not valid for a Secret"},
		"a path alone with a bad name":         {namespacedFileIn("", "dir/my file.txt"), "the 1st --from-file has a key that is not valid for a Secret"},
		"a key given by a path twice":          {namespacedFileIn("", "x/f", "y/f"), "the 1st --from-file and the 2nd --from-file give the same key; give each key once"},
		"a key that a literal has":             {namespacedFileIn("k=v", "k=a"), "the 1st --from-file and --from-literal give the same key; give each key once"},
		"stdin twice":                          {namespacedFileIn("", "a=-", "b=-"), "--from-file is given a path of - more than once; stdin can be read once"},
		"stdin from a terminal":                {fileIn{memberIn: namespacedFileIn("", "a=-").memberIn, words: []string{"a=-"}, terminal: true}, "--from-file reads stdin, which is a terminal; pipe the value on stdin or give a file"},
		"a literal the command refuses":        {namespacedFileIn("pw="+fileCanary+",", "a=b"), "malformed --from-literal value"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := &mapSource{}
			cmd := NewCreateSecret(noRequestFactory{t: t}, src)
			_, _, err := planMember(t, t.Context(), cmd, tc.in)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Contains(t, ce.Message, tc.message)
			assert.NotContains(t, ce.Message, fileCanary)
			assert.NotContains(t, ce.Hint, fileCanary)
			assert.Empty(t, src.reads, "no file or stdin was read")
		})
	}
}

// TestCreateSecretFromFileReadRefusals asserts that a file that cannot be
// read is refused with the position of its argument and the reason of the
// operating system and never its path, with or without a key, that a stdin
// that is empty or holds only byte order marks is refused with the position of
// its argument, and that the Secret was not created. The files are read after
// the cluster and the project are resolved; a mistyped one is refused first.
func TestCreateSecretFromFileReadRefusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		in      fileIn
		files   map[string][]byte
		message string
	}{
		"a missing file":                          {namespacedFileIn("", "k=nope.txt"), nil, "the 1st --from-file cannot be read: no such file or directory"},
		"a missing file by path only":             {namespacedFileIn("", "nope.txt"), nil, "the 1st --from-file cannot be read: no such file or directory"},
		"a missing path that is the canary":       {namespacedFileIn("", fileCanary), nil, "the 1st --from-file cannot be read: no such file or directory"},
		"a missing keyed path that is the canary": {namespacedFileIn("", "k="+fileCanary), nil, "the 1st --from-file cannot be read: no such file or directory"},
		"the second argument cannot be read":      {namespacedFileIn("", "a=b.txt", "c="+fileCanary), map[string][]byte{"b.txt": []byte("x")}, "the 2nd --from-file cannot be read: no such file or directory"},
		"stdin that holds nothing":                {namespacedFileIn("", "k=-"), map[string][]byte{"-": nil}, "the value read from stdin for the 1st --from-file is empty; pipe a non-empty value on stdin"},
		"stdin that holds only marks":             {namespacedFileIn("", "a=b.txt", "k=-"), map[string][]byte{"b.txt": []byte("x"), "-": []byte("\ufeff\ufeff")}, "the value read from stdin for the 2nd --from-file is empty; pipe a non-empty value on stdin"},
		"a file over the size of a Secret":        {namespacedFileIn("", "k=big.bin"), map[string][]byte{"big.bin": make([]byte, maxSecretValueSize+1)}, "the file of the 1st --from-file is larger than 1 MiB, the size limit of a Secret"},
		"stdin over the size of a Secret":         {namespacedFileIn("", "k=-"), map[string][]byte{"-": make([]byte, maxSecretValueSize+1)}, "the value read from stdin for the 1st --from-file is larger than 1 MiB, the size limit of a Secret"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &memberClient{}
			cmd := NewCreateSecret(stubFactory{c: client}, &mapSource{files: tc.files})
			_, _, err := planMember(t, t.Context(), cmd, tc.in)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, tc.message, ce.Message)
			assert.Nil(t, client.created, "nothing was planned for creation")
			assert.NotContains(t, ce.Message, fileCanary)
			assert.NotContains(t, ce.Hint, fileCanary)
		})
	}
}

// TestCreateSecretFromFileValueFileRefusals asserts that a source that bounds
// its reads has its refusals shown by position: a file that is a terminal, a
// file over the limit, and a path that names stdin once stdin has been read, in
// either order. None repeats a path, and no Secret is planned.
func TestCreateSecretFromFileValueFileRefusals(t *testing.T) {
	t.Parallel()
	files := map[string][]byte{"ok.txt": []byte("x"), "-": []byte("piped"), "/dev/stdin": []byte("piped"), fileCanary: []byte("piped"), "big.bin": make([]byte, maxSecretValueSize+1), "/dev/big": make([]byte, maxSecretValueSize+1)}
	for name, tc := range map[string]struct {
		in      fileIn
		message string
	}{
		"a file that is a terminal":                {namespacedFileIn("", "a=ok.txt", "k=/dev/tty"), "the file of the 2nd --from-file is a terminal; give a file, or pipe the value on stdin with <key>=-"},
		"a file that is a terminal, path only":     {namespacedFileIn("", "/dev/tty"), "the file of the 1st --from-file is a terminal; give a file, or pipe the value on stdin with <key>=-"},
		"a file over the limit":                    {namespacedFileIn("", "k=big.bin"), "the file of the 1st --from-file is larger than 1 MiB, the size limit of a Secret"},
		"a path of stdin after stdin":              {namespacedFileIn("", "a=-", "b=/dev/stdin"), "the 2nd --from-file reads stdin, which an earlier --from-file already read; stdin can be read once"},
		"stdin after a path of stdin":              {namespacedFileIn("", "a=/dev/stdin", "b=-"), "the 2nd --from-file reads stdin, which an earlier --from-file already read; stdin can be read once"},
		"a path of stdin twice":                    {namespacedFileIn("", "a=/dev/stdin", "b=/dev/stdin"), "the 2nd --from-file reads stdin, which an earlier --from-file already read; stdin can be read once"},
		"a path of stdin that is the canary":       {namespacedFileIn("", "a=-", "b="+fileCanary), "the 2nd --from-file reads stdin, which an earlier --from-file already read; stdin can be read once"},
		"a path of stdin over the limit":           {namespacedFileIn("", "k=/dev/big"), "the value read from stdin for the 1st --from-file is larger than 1 MiB, the size limit of a Secret"},
		"the second of two files that are too big": {namespacedFileIn("", "a=ok.txt", "b=big.bin"), "the file of the 2nd --from-file is larger than 1 MiB, the size limit of a Secret"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &memberClient{}
			stdin := map[string]bool{"/dev/stdin": true, fileCanary: true, "/dev/big": true}
			src := valueSource{mapSource: &mapSource{files: files}, stdin: stdin, terminals: map[string]bool{"/dev/tty": true}}
			cmd := NewCreateSecret(stubFactory{c: client}, src)
			_, _, err := planMember(t, t.Context(), cmd, tc.in)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, tc.message, ce.Message)
			assert.NotContains(t, ce.Message, fileCanary)
			assert.NotContains(t, ce.Message, "/dev/")
			assert.Nil(t, client.created, "nothing was planned for creation")
		})
	}
}

// TestCreateSecretFromFileReadsAPathOfStdinAsStdin asserts that a path that
// names the stdin of the invocation drops the UTF-8 byte order marks at the
// start of what it reads and refuses an empty value, as the path - does, and
// that a file of exactly 1 MiB is stored.
func TestCreateSecretFromFileReadsAPathOfStdinAsStdin(t *testing.T) {
	t.Parallel()
	largest := make([]byte, maxSecretValueSize)
	src := valueSource{
		mapSource: &mapSource{files: map[string][]byte{"/dev/stdin": []byte("\ufeffpiped"), "largest.bin": largest}},
		stdin:     map[string]bool{"/dev/stdin": true},
	}
	client := &memberClient{}
	cmd := NewCreateSecret(stubFactory{c: client}, src)

	eff, _, err := planMember(t, t.Context(), cmd, namespacedFileIn("", "a=/dev/stdin", "b=largest.bin"))
	require.NoError(t, err)

	data, _, _ := unstructured.NestedStringMap(client.created.Object, "data")
	assert.Equal(t, encoded("piped"), data["a"], "the mark is dropped")
	assert.Equal(t, encoded(string(largest)), data["b"])
	assert.Empty(t, eff.Warnings)

	empty := valueSource{mapSource: &mapSource{files: map[string][]byte{"/dev/stdin": []byte("\ufeff")}}, stdin: map[string]bool{"/dev/stdin": true}}
	_, _, err = planMember(t, t.Context(), NewCreateSecret(stubFactory{c: &memberClient{}}, empty), namespacedFileIn("", "a=/dev/stdin"))
	require.ErrorContains(t, err, "the value read from stdin for the 1st --from-file is empty")
}

// unresolvedClusters is a cluster factory that cannot resolve the typed
// cluster.
type unresolvedClusters struct{ stubFactory }

func (unresolvedClusters) ResolveCluster(context.Context, string) (string, error) {
	return "", clierr.New(clierr.CodeNotFound, "no cluster matches the typed value")
}

// TestCreateSecretFromFileReadsNothingBeforeTheClusterAndProjectAreFound
// asserts that a cluster that cannot be resolved and a project that cannot be
// resolved are each refused with their own error before any file or stdin is
// read, and that nothing is planned for creation.
func TestCreateSecretFromFileReadsNothingBeforeTheClusterAndProjectAreFound(t *testing.T) {
	t.Parallel()
	lost := runtime.WithProjectLookup(t.Context(), func(context.Context) (runtime.Project, error) {
		return runtime.Project{}, clierr.New(clierr.CodeNotFound, "no project matches the typed value")
	})
	files := map[string][]byte{"f.txt": []byte("x"), "-": []byte("x")}
	for name, tc := range map[string]struct {
		ctx     context.Context
		factory func(*memberClient) engine.ClusterClientFactory
		in      fileIn
		message string
	}{
		"a cluster that cannot be resolved": {t.Context(), func(c *memberClient) engine.ClusterClientFactory { return unresolvedClusters{stubFactory{c: c}} },
			namespacedFileIn("", "a=f.txt", "b=-"), "no cluster matches the typed value"},
		"a cluster that cannot be resolved, project-scoped": {t.Context(), func(c *memberClient) engine.ClusterClientFactory { return unresolvedClusters{stubFactory{c: c}} },
			withFiles(memberIn{s: map[string]string{"project": "web", "cluster": "c-x"}, a: []string{"shared"}}, "a=f.txt", "b=-"), "no cluster matches the typed value"},
		"a project that cannot be resolved": {lost, func(c *memberClient) engine.ClusterClientFactory { return stubFactory{c: c} },
			withFiles(memberIn{s: map[string]string{"project": "web", "cluster": "c-x"}, a: []string{"shared"}}, "a=f.txt", "b=-"), "no project matches the typed value"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := &mapSource{files: files}
			client := &memberClient{}
			cmd := NewCreateSecret(tc.factory(client), src)
			_, _, err := planMember(t, tc.ctx, cmd, tc.in)
			require.ErrorContains(t, err, tc.message)
			assert.Empty(t, src.reads, "no file or stdin was read")
			assert.Nil(t, client.created)
		})
	}
}

// TestFileWordFormatsHidden asserts that every verb prints neither the key nor
// the path of a --from-file argument, alone and inside a slice or a struct. The
// verb %p is left out: fmt handles %p without calling Format, and prints the
// fields of a value that is not a pointer.
func TestFileWordFormatsHidden(t *testing.T) {
	t.Parallel()
	w := fileWord{key: fileCanary, path: fileCanary + ".txt", position: 2}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%t", "%f", "%T"} {
		for _, got := range []string{fmt.Sprintf(verb, w), fmt.Sprintf(verb, []fileWord{w}), fmt.Sprintf(verb, struct{ W fileWord }{w}), fmt.Sprintf(verb, &w)} {
			assert.NotContains(t, got, fileCanary, verb)
		}
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%t"} {
		assert.Equal(t, "<hidden>", fmt.Sprintf(verb, w), verb)
	}
	assert.Equal(t, "<hidden>", fmt.Sprint(w))
}

// TestCreateSecretFromFileNeverShowsTheValue asserts that the preview diff of
// a Secret with a value from a file and one from stdin lists each key with the
// value hidden, and that neither the text nor its base64 is in the Effect.
func TestCreateSecretFromFileNeverShowsTheValue(t *testing.T) {
	t.Parallel()
	src := &mapSource{files: map[string][]byte{"f.txt": []byte(fileCanary + "-file"), "-": []byte(fileCanary + "-stdin")}}
	client := &memberClient{}
	cmd := NewCreateSecret(stubFactory{c: client}, src)

	eff, exec, err := planMember(t, t.Context(), cmd, namespacedFileIn("", "a=f.txt", "b=-"))
	require.NoError(t, err)

	assert.Equal(t, []safety.DiffEntry{
		{Path: "/data/a", To: "<redacted>"},
		{Path: "/data/b", To: "<redacted>"},
		{Path: "/metadata/namespace", To: "team-a"},
		{Path: "/type", To: "Opaque"},
	}, eff.Diff)
	rendered, err := json.Marshal(eff)
	require.NoError(t, err)
	for _, v := range []string{fileCanary + "-file", fileCanary + "-stdin"} {
		assert.NotContains(t, string(rendered), v)
		assert.NotContains(t, string(rendered), encoded(v))
	}

	res, err := exec(t.Context())
	require.NoError(t, err)
	obj, ok := res.Data.(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, obj, "data", "the result of a create hides the data the server echoes")
	renderedResult, err := json.Marshal(res)
	require.NoError(t, err)
	assert.NotContains(t, string(renderedResult), encoded(fileCanary+"-file"))
}

// TestSplitFileWord asserts the key and path of every form of the argument, as
// kubectl create secret generic splits them. A path typed with a drive letter
// or with backslashes has the last element as its key only on Windows, where
// the backslash separates elements; elsewhere the whole word is the key and is
// refused as a key that is not valid for a Secret.
func TestSplitFileWord(t *testing.T) {
	t.Parallel()
	nested := filepath.Join("some", "dir", "tls.crt")
	for name, tc := range map[string]struct {
		word      string
		key, path string
	}{
		"a key and a path":              {"ssh-privatekey=id_rsa", "ssh-privatekey", "id_rsa"},
		"a path alone":                  {"id_rsa", "id_rsa", "id_rsa"},
		"a nested path alone":           {nested, "tls.crt", nested},
		"a dot file":                    {".env", ".env", ".env"},
		"a key and stdin":               {"token=-", "token", "-"},
		"a key and a comma":             {"a=b,c", "a", "b,c"},
		"a key and a drive letter path": {`tls=C:\certs\tls.crt`, "tls", `C:\certs\tls.crt`},
		"a key and a backslash path":    {`tls=.\certs\tls.crt`, "tls", `.\certs\tls.crt`},
		"a key and a path with a space": {"tls=my certs/tls.crt", "tls", "my certs/tls.crt"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := splitFileWord(secret.New(tc.word), 3)
			require.NoError(t, err)
			assert.Equal(t, fileWord{key: tc.key, path: tc.path, position: 3}, got)
		})
	}

	for name, word := range map[string]string{
		"a drive letter path alone": `C:\certs\tls.crt`,
		"a backslash path alone":    `.\certs\tls.crt`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := splitFileWord(secret.New(word), 1)
			if testfs.OnWindows() {
				require.NoError(t, err)
				assert.Equal(t, fileWord{key: "tls.crt", path: word, position: 1}, got)
				return
			}
			require.ErrorContains(t, err, "the 1st --from-file has a key that is not valid for a Secret")
			assert.NotContains(t, err.Error(), "certs")
		})
	}
}

// markedFiles holds a file of each kind of start: no mark, the UTF-8 mark, the
// two UTF-16 marks and a lone FF byte, which is no mark.
func markedFiles() map[string][]byte {
	return map[string][]byte{
		"plain.txt": []byte("value"), "utf8.txt": []byte("\ufeffvalue"),
		"utf16le.txt": []byte("\xff\xfev\x00a\x00"), "utf16be.txt": []byte("\xfe\xff\x00v\x00a"),
		"ff.txt": []byte("\xffvalue"), "-": []byte("\ufeffvalue"),
	}
}

// TestCreateSecretFromFileWarnsOfAByteOrderMark asserts that a file that starts
// with the UTF-8 mark or a UTF-16 mark is stored as it is and named by the
// position of its argument in a warning of the preview, that a file without a
// mark, a file that starts with a lone FF byte and stdin that starts with the
// UTF-8 mark give no warning, and that no warning holds the path. Stdin that
// starts with a UTF-16 mark is asserted by its own test.
func TestCreateSecretFromFileWarnsOfAByteOrderMark(t *testing.T) {
	t.Parallel()
	client := &memberClient{}
	cmd := NewCreateSecret(stubFactory{c: client}, &mapSource{files: markedFiles()})

	eff, _, err := planMember(t, t.Context(), cmd,
		namespacedFileIn("", "a=plain.txt", "b=utf8.txt", "c=utf16le.txt", "d=utf16be.txt", "e=ff.txt", "f=-"))
	require.NoError(t, err)

	assert.Equal(t, []string{
		"the file of the 2nd --from-file starts with a UTF-8 byte order mark, which is stored as part of the value",
		"the file of the 3rd --from-file starts with a UTF-16 byte order mark; the value is stored as UTF-16 bytes, mark included",
		"the file of the 4th --from-file starts with a UTF-16 byte order mark; the value is stored as UTF-16 bytes, mark included",
	}, eff.Warnings)
	data, _, _ := unstructured.NestedStringMap(client.created.Object, "data")
	assert.Equal(t, encoded("\ufeffvalue"), data["b"], "the mark of a file is stored")
	assert.Equal(t, encoded("\xff\xfev\x00a\x00"), data["c"], "the UTF-16 mark of a file is stored")
	assert.Equal(t, encoded("\xfe\xff\x00v\x00a"), data["d"])
	assert.Equal(t, encoded("value"), data["f"], "the mark of stdin is dropped")
}

// TestCreateSecretFromFileWarnsOfAUTF16MarkOnStdin asserts that stdin that
// starts with either UTF-16 mark is stored as it is and named by the position
// of its argument in a warning of the preview, with no key and no path.
func TestCreateSecretFromFileWarnsOfAUTF16MarkOnStdin(t *testing.T) {
	t.Parallel()
	for name, stdin := range map[string]string{
		"FF FE": "\xff\xfev\x00a\x00",
		"FE FF": "\xfe\xff\x00v\x00a",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &memberClient{}
			cmd := NewCreateSecret(stubFactory{c: client}, &mapSource{files: map[string][]byte{"plain.txt": []byte("value"), "-": []byte(stdin)}})

			eff, _, err := planMember(t, t.Context(), cmd, namespacedFileIn("", "a=plain.txt", fileCanary+"=-"))
			require.NoError(t, err)

			assert.Equal(t, []string{"the value read from stdin for the 2nd --from-file starts with a UTF-16 byte order mark; the value is stored as UTF-16 bytes, mark included"}, eff.Warnings)
			data, _, _ := unstructured.NestedStringMap(client.created.Object, "data")
			assert.Equal(t, encoded(stdin), data[fileCanary], "the UTF-16 mark of stdin is stored")
		})
	}
}

// TestCreateSecretFromFileProjectScopedWarnsOfAByteOrderMark asserts that the
// warning of a file that starts with a byte order mark is in the preview of a
// project-scoped Secret too.
func TestCreateSecretFromFileProjectScopedWarnsOfAByteOrderMark(t *testing.T) {
	t.Parallel()
	client := &memberClient{gets: map[string]*unstructured.Unstructured{"c-x/p-1": projectWithBackingNS("p-1", "p-backing-ns")}}
	cmd := NewCreateSecret(stubFactory{c: client}, &mapSource{files: markedFiles()})
	in := withFiles(memberIn{s: map[string]string{"project": "web", "cluster": "c-x"}, a: []string{"shared"}}, "a=plain.txt", "b=utf8.txt", "c=utf16le.txt")

	eff, _, err := planMember(t, webProjectCtx(t), cmd, in)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"the file of the 2nd --from-file starts with a UTF-8 byte order mark, which is stored as part of the value",
		"the file of the 3rd --from-file starts with a UTF-16 byte order mark; the value is stored as UTF-16 bytes, mark included",
	}, eff.Warnings)
}
