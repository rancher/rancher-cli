package projects

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/rancher/rancher-cli/internal/secret"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// envFileIn is the input of a create secret with --from-env-file arguments,
// and --from-file arguments for the refusal of the two together.
type envFileIn struct {
	memberIn
	words     []string
	fileWords []string
	terminal  bool
}

func (i envFileIn) Secrets(name string) []secret.Value {
	var words []string
	switch name {
	case flagFromEnvFile:
		words = i.words
	case flagFromFile:
		words = i.fileWords
	}
	var out []secret.Value
	for _, w := range words {
		out = append(out, secret.New(w))
	}
	return out
}

func (i envFileIn) StdinTerminal() bool { return i.terminal }

func namespacedEnvIn(words ...string) envFileIn {
	return envFileIn{s: map[string]string{"namespace": "team-a", "cluster": "c-x"}, a: []string{"app-env"}, words: words}
}

// envArg is the text of the first --from-env-file argument in a refusal.
const envArg = "the 1st --from-env-file"

// keyText is the refusal of a key of line n of the first argument; the
// refusal of a key with a NUL byte adds utf16Text.
func keyText(n int) string {
	return fmt.Sprintf("line %d of %s has a key that is not valid for a Secret or as an environment variable name; a key is up to 253 letters, digits, \"-\", \"_\" or \".\", does not start with a digit, is not \".\" and does not start with \"..\"", n, envArg)
}

const utf16Text = "; the file may be UTF-16 text: save it as UTF-8"

func quoteText(n int) string {
	return fmt.Sprintf("line %d of %s has a value in quotes; the quotes are stored as part of the value", n, envArg)
}

func noEqualsText(n int) string {
	return fmt.Sprintf("line %d of %s has no \"=\"; write the line as KEY=value", n, envArg)
}

func notUTF8Text(n int) string { return fmt.Sprintf("line %d of %s is not UTF-8 text", n, envArg) }

const noKeyText = "the file of " + envArg + " has no KEY=value line; it adds no key to the Secret"

const stdinNoKeyText = "the file read from stdin for " + envArg + " has no KEY=value line; it adds no key to the Secret"

// byteOrderMark is the UTF-8 byte order mark as text.
const byteOrderMarkText = "\xef\xbb\xbf"

// envFileRow is one line form of the syntax of an env file: the text of the
// file, and what a Secret takes from it (want and warnings) or the one
// refusal it gets (message). A row with stdin set gives the text as stdin, not
// as a file. The name of a row says the line of the source of
// kubectl or of Go that gives the behavior: env_file.go and env_file_test.go
// are k8s.io/kubectl/pkg/cmd/util, create_secret.go is k8s.io/kubectl/pkg/cmd/create,
// validation.go is k8s.io/apimachinery/pkg/util/validation and scan.go is
// bufio.
type envFileRow struct {
	name     string
	content  string
	want     map[string]string
	warnings []string
	message  string
	stdin    bool
}

// envFileSyntaxRows has a row for each line form kubectl reads, the cases of
// its own test among them, and each form this command reads or refuses
// differently.
var envFileSyntaxRows = []envFileRow{
	{name: "env_file.go:56 the first = splits the line", content: "A=b=c\n", want: map[string]string{"A": "b=c"}},
	{name: "env_file.go:56 an empty value", content: "A=\n", want: map[string]string{"A": ""}},
	{name: "env_file_test.go:47 a key with no value and leading white space", content: " x=", want: map[string]string{"x": ""}},
	{name: "scan.go:358 the last line needs no newline", content: "A=1\nB=2", want: map[string]string{"A": "1", "B": "2"}},
	{name: "scan.go:364 CRLF line ends read as LF", content: "A=1\r\nB=2\r\n", want: map[string]string{"A": "1", "B": "2"}},
	{name: "scan.go:368 a CR at the end of a last line", content: "A=1\r", want: map[string]string{"A": "1"}},
	{name: "scan.go:364 one CR is dropped before the LF", content: "A=1\r\r\nB=2\n", want: map[string]string{"A": "1\r", "B": "2"}},
	{name: "scan.go:364 a CR inside a line stays in the value", content: "A=1\r2\nB=3\n", want: map[string]string{"A": "1\r2", "B": "3"}},
	{name: "scan.go:358 CR line ends are one line", content: "A=1\rB=2\r", want: map[string]string{"A": "1\rB=2"}},
	{name: "env_file.go:49 leading white space is dropped", content: "  A=b\n\tB=c\n", want: map[string]string{"A": "b", "B": "c"}},
	{name: "env_file.go:49 leading Unicode white space is dropped", content: "\xc2\xa0A=b\n", want: map[string]string{"A": "b"}},
	{name: "env_file.go:49 trailing white space stays in the value", content: "A=b \t\n", want: map[string]string{"A": "b \t"}},
	{name: "env_file.go:58 white space after the key is refused", content: "A =b\n", message: keyText(1)},
	{name: "env_file.go:52 a comment line is skipped", content: "# c\nA=b\n", want: map[string]string{"A": "b"}},
	{name: "env_file.go:49 an indented comment line is skipped", content: "  # c\nA=b\n", want: map[string]string{"A": "b"}},
	{name: "env_file.go:52 a blank line is skipped", content: "\n \t \nA=b\n", want: map[string]string{"A": "b"}},
	{name: "env_file.go:56 a comment after a value is part of it", content: "A=b # c\n", want: map[string]string{"A": "b # c"}},
	{name: "env_file.go:56 double quotes stay in the value and are warned of", content: "A=\"b c\"\n", want: map[string]string{"A": "\"b c\""}, warnings: []string{quoteText(1)}},
	{name: "env_file.go:56 single quotes stay in the value and are warned of", content: "\n# c\nA='b'\n", want: map[string]string{"A": "'b'"}, warnings: []string{quoteText(3)}},
	{name: "env_file.go:56 two quote characters are a value in quotes", content: "A=\"\"\n", want: map[string]string{"A": "\"\""}, warnings: []string{quoteText(1)}},
	{name: "env_file.go:56 one quote character is no warning", content: "A=\"\n", want: map[string]string{"A": "\""}},
	{name: "env_file.go:56 two kinds of quote are no warning", content: "A=\"b'\n", want: map[string]string{"A": "\"b'"}},
	{name: "env_file.go:56 quotes after the first character are no warning", content: "A=b\"c\"\n", want: map[string]string{"A": "b\"c\""}},
	{name: "env_file.go:56 a value is not expanded or unescaped", content: "A=${B}\\n\n", want: map[string]string{"A": "${B}\\n"}},
	{name: "env_file.go:56 a NUL byte in a value is kept", content: "A=b\x00c\n", want: map[string]string{"A": "b\x00c"}},
	{name: "env_file.go:58 export is not part of the syntax", content: "export A=b\n", message: keyText(1)},
	{name: "env_file.go:58 a key with a dot and a dash", content: "my.env-name=v\n", want: map[string]string{"my.env-name": "v"}},
	{name: "env_file.go:58 a key that starts with a dot", content: ".env=v\n", want: map[string]string{".env": "v"}},
	{name: "env_file.go:58 a key that starts with a digit", content: "1A=b\n", message: keyText(1)},
	{name: "env_file.go:58 an empty key", content: "=b\n", message: keyText(1)},
	{name: "env_file.go:58 a key of one dot", content: ".=b\n", message: keyText(1)},
	{name: "env_file.go:58 a key of two dots", content: "..=b\n", message: keyText(1)},
	{name: "env_file.go:58 a key that starts with two dots", content: "..a=b\n", message: keyText(1)},
	{name: "validation.go:413 a key of 253 characters", content: strings.Repeat("a", 253) + "=b\n", want: map[string]string{strings.Repeat("a", 253): "b"}},
	{name: "validation.go:413 a key of 254 characters", content: strings.Repeat("a", 254) + "=b\n", message: keyText(1)},
	{name: "env_file_test.go:35 the byte order mark of the first line is trimmed", content: byteOrderMarkText + "a=c\n", want: map[string]string{"a": "c"}},
	{name: "env_file_test.go:38 the byte order mark of the second line is not", content: "x=1\n" + byteOrderMarkText + "a=c\n", message: keyText(2)},
	{name: "env_file.go:45 one mark only is trimmed from the first line", content: byteOrderMarkText + byteOrderMarkText + "a=c\n", message: keyText(1)},
	{name: "env_file.go:45 a first line of one mark is blank", content: byteOrderMarkText + "\nA=b\n", want: map[string]string{"A": "b"}},
	{name: "env_file.go:38 a line that is not UTF-8", content: "A=1\nB=\xff\n", message: notUTF8Text(2)},
	{name: "env_file.go:38 a comment line that is not UTF-8", content: "# \xff\nA=b\n", message: notUTF8Text(1)},
	{name: "env_file.go:87 the line number counts blank and comment lines", content: "# c\n\n  \nA=\xc3\n", message: notUTF8Text(4)},
	{name: "env_file.go:38 a UTF-16 file with a mark FF FE", content: "\xff\xfeA\x00=\x00b\x00\n\x00", message: "the file of " + envArg + " starts with a UTF-16 byte order mark; save the file as UTF-8"},
	{name: "env_file.go:38 a UTF-16 file with a mark FE FF", content: "\xfe\xff\x00A\x00=\x00b\x00\n", message: "the file of " + envArg + " starts with a UTF-16 byte order mark; save the file as UTF-8"},
	{name: "env_file.go:58 a UTF-16 file with no mark, little endian", content: "A\x00=\x00b\x00\n\x00", message: keyText(1) + utf16Text},
	{name: "env_file.go:58 a UTF-16 file with no mark, big endian", content: "\x00A\x00=\x00b\x00\n", message: keyText(1) + utf16Text},
	{name: "env_file.go:67 a line with no = is refused, not read from the environment", content: "HOME\n", message: noEqualsText(1)},
	{name: "env_file.go:67 a line with no = after other lines", content: "B=1\n\n# c\nPATH\n", message: noEqualsText(4)},
	{name: "env_file.go:58 export with no = is refused as a line with no =", content: "export A\n", message: noEqualsText(1)},
	{name: "env_file.go:58 a key with a bad character is refused before a missing =", content: "A B=c\nC\n", message: keyText(1)},
	{name: "create_secret.go:415 a key repeated in a file", content: "A=1\nB=2\nA=3\n", message: fmt.Sprintf("line 3 of %[1]s repeats the key of line 1 of %[1]s; give each key once", envArg)},
	{name: "create_secret.go:415 a key repeated after blank and comment lines", content: "# c\nA=1\n\nA=2\n", message: fmt.Sprintf("line 4 of %[1]s repeats the key of line 2 of %[1]s; give each key once", envArg)},
	{name: "create_secret.go:415 a repeated key is refused when its value is the same", content: "A=1\nA=1\n", message: fmt.Sprintf("line 2 of %[1]s repeats the key of line 1 of %[1]s; give each key once", envArg)},
	{name: "env_file.go:81 a line of 70 KiB is read and the next key is stored", content: "A=" + strings.Repeat("x", 70<<10) + "\nB=c\n", want: map[string]string{"A": strings.Repeat("x", 70<<10), "B": "c"}},
	{name: "env_file.go:81 a file of exactly 1 MiB is read", content: "A=" + strings.Repeat("y", 1<<20-3) + "\n", want: map[string]string{"A": strings.Repeat("y", 1<<20-3)}},
	{name: "env_file.go:38 stdin with a UTF-16 mark FF FE", stdin: true, content: "\xff\xfeA\x00=\x00b\x00\n\x00", message: "the file read from stdin for " + envArg + " starts with a UTF-16 byte order mark; save the file as UTF-8"},
	{name: "env_file.go:52 stdin of comments has no key", stdin: true, content: "# a\n", want: map[string]string{}, warnings: []string{stdinNoKeyText}},
	{name: "env_file.go:102 an empty file has no key", content: "", want: map[string]string{}, warnings: []string{noKeyText}},
	{name: "env_file.go:52 a file of comments and blank lines has no key", content: "# a\n\n  # b\n", want: map[string]string{}, warnings: []string{noKeyText}},
}

// decodedData returns the data field of obj with each value decoded.
func decodedData(t *testing.T, obj *unstructured.Unstructured) map[string]string {
	t.Helper()
	encodedData, _, err := unstructured.NestedStringMap(obj.Object, "data")
	require.NoError(t, err)
	out := map[string]string{}
	for k, v := range encodedData {
		b, err := base64.StdEncoding.DecodeString(v)
		require.NoError(t, err)
		out[k] = string(b)
	}
	return out
}

// planEnvFile plans the create of a Secret from the env files in files, given
// as the paths in words, in team-a on c-x.
func planEnvFile(t *testing.T, files map[string][]byte, words ...string) (*memberClient, safety.Effect, error) {
	t.Helper()
	client := &memberClient{}
	cmd := NewCreateSecret(stubFactory{c: client}, &mapSource{files: files})
	eff, _, err := planMember(t, t.Context(), cmd, namespacedEnvIn(words...))
	return client, eff, err
}

// TestCreateSecretFromEnvFileSyntax asserts, for every line form of
// envFileSyntaxRows, the Secret data and the warnings the file gives, or the
// one refusal with its text, and that a refused file plans no Secret.
func TestCreateSecretFromEnvFileSyntax(t *testing.T) {
	t.Parallel()
	for _, row := range envFileSyntaxRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			path := "app.env"
			if row.stdin {
				path = "-"
			}
			client, eff, err := planEnvFile(t, map[string][]byte{path: []byte(row.content)}, path)
			if row.message != "" {
				ce, ok := errors.AsType[*clierr.Error](err)
				require.True(t, ok, "%v", err)
				assert.Equal(t, clierr.CodeValidation, ce.Code)
				assert.Equal(t, row.message, ce.Message)
				assert.Nil(t, client.created, "nothing was planned for creation")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, row.want, decodedData(t, client.created))
			assert.Equal(t, row.warnings, eff.Warnings)
			assert.NotContains(t, client.created.Object, "stringData")
		})
	}
}

// envFileRefusalRow is one refusal that does not depend on a line of a file:
// the input, the files and the stdin source, and the message.
type envFileRefusalRow struct {
	name    string
	in      envFileIn
	files   map[string][]byte
	message string
}

var envFileRefusalRows = []envFileRefusalRow{
	{name: "a missing file", in: namespacedEnvIn("nope.env"), message: envArg + " cannot be read: no such file or directory"},
	{name: "a missing file that is the canary", in: namespacedEnvIn(fileCanary), message: envArg + " cannot be read: no such file or directory"},
	{name: "the second argument cannot be read", in: namespacedEnvIn("a.env", fileCanary), files: map[string][]byte{"a.env": []byte("A=1\n")}, message: "the 2nd --from-env-file cannot be read: no such file or directory"},
	{name: "stdin that cannot be read", in: namespacedEnvIn("-"), message: "cannot read stdin for " + envArg},
	{name: "stdin that is empty", in: namespacedEnvIn("-"), files: map[string][]byte{"-": nil}, message: "the file read from stdin for " + envArg + " is empty; pipe a non-empty file on stdin"},
	{name: "stdin that is only marks", in: namespacedEnvIn("a.env", "-"), files: map[string][]byte{"a.env": []byte("A=1\n"), "-": []byte(byteOrderMarkText + byteOrderMarkText)}, message: "the file read from stdin for the 2nd --from-env-file is empty; pipe a non-empty file on stdin"},
	{name: "a file that is a terminal", in: namespacedEnvIn("a.env", "/dev/tty"), files: map[string][]byte{"a.env": []byte("A=1\n")}, message: "the file of the 2nd --from-env-file is a terminal; give a file, or give a path of - and pipe the file on stdin"},
	{name: "a file over the size of a Secret", in: namespacedEnvIn("big.env"), files: map[string][]byte{"big.env": make([]byte, maxSecretValueSize+1)}, message: "the file of " + envArg + " is larger than 1 MiB, the size limit of a Secret"},
	{name: "stdin over the size of a Secret", in: namespacedEnvIn("-"), files: map[string][]byte{"-": make([]byte, maxSecretValueSize+1)}, message: "the file read from stdin for " + envArg + " is larger than 1 MiB, the size limit of a Secret"},
	{name: "a path of stdin after stdin", in: namespacedEnvIn("-", "/dev/stdin"), files: map[string][]byte{"-": []byte("A=1\n"), "/dev/stdin": []byte("B=2\n")}, message: "the 2nd --from-env-file reads stdin, which an earlier --from-env-file already read; stdin can be read once"},
	{name: "stdin after a path of stdin", in: namespacedEnvIn("/dev/stdin", "-"), files: map[string][]byte{"-": []byte("A=1\n"), "/dev/stdin": []byte("B=2\n")}, message: "the 2nd --from-env-file reads stdin, which an earlier --from-env-file already read; stdin can be read once"},
	{name: "a path of stdin twice", in: namespacedEnvIn("/dev/stdin", "/dev/stdin"), files: map[string][]byte{"/dev/stdin": []byte("B=2\n")}, message: "the 2nd --from-env-file reads stdin, which an earlier --from-env-file already read; stdin can be read once"},
	{name: "a key repeated across two files", in: namespacedEnvIn("a.env", "b.env"), files: map[string][]byte{"a.env": []byte("# c\nA=1\n"), "b.env": []byte("B=1\nA=2\n")}, message: "line 2 of the 2nd --from-env-file repeats the key of line 2 of the 1st --from-env-file; give each key once"},
	{name: "a line refusal in the second file", in: namespacedEnvIn("a.env", "b.env"), files: map[string][]byte{"a.env": []byte("A=1\n"), "b.env": []byte("B\n")}, message: "line 1 of the 2nd --from-env-file has no \"=\"; write the line as KEY=value"},
}

// TestCreateSecretFromEnvFileReadRefusals asserts that a file or stdin that
// cannot be read, or is refused for its size, its kind or its position among the
// arguments, is refused with VALIDATION and the position of its argument,
// never its path, and that no Secret is planned. A refusal that is only known
// after a read (an empty stdin, a line) comes after the cluster is found.
func TestCreateSecretFromEnvFileReadRefusals(t *testing.T) {
	t.Parallel()
	for _, row := range envFileRefusalRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := &memberClient{}
			stdin := map[string]bool{"/dev/stdin": true}
			files := row.files
			if files == nil {
				files = map[string][]byte{}
			}
			src := valueSource{mapSource: &mapSource{files: files}, stdin: stdin, terminals: map[string]bool{"/dev/tty": true}}
			cmd := NewCreateSecret(stubFactory{c: client}, src)
			_, _, err := planMember(t, t.Context(), cmd, row.in)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, row.message, ce.Message)
			assert.Nil(t, client.created, "nothing was planned for creation")
			assert.NotContains(t, ce.Message, fileCanary)
			assert.NotContains(t, ce.Message, "/dev/")
			assert.NotContains(t, ce.Hint, fileCanary)
		})
	}
}

// envFileBeforeReadRows are the refusals that come before any request and any
// read: the flag with --from-file or --from-literal, and stdin given twice or
// from a terminal.
var envFileBeforeReadRows = []envFileRefusalRow{
	{name: "with --from-file", in: envFileIn{memberIn: namespacedEnvIn().memberIn, words: []string{"a.env"}, fileWords: []string{"k=" + fileCanary}}, message: "--from-env-file cannot be combined with --from-file or --from-literal"},
	{name: "with --from-literal", in: envFileIn{s: map[string]string{"namespace": "team-a", "cluster": "c-x", "from-literal": "k=" + fileCanary}, a: []string{"app-env"}, words: []string{"a.env"}}, message: "--from-env-file cannot be combined with --from-file or --from-literal"},
	{name: "with a --from-literal that is malformed", in: envFileIn{s: map[string]string{"namespace": "team-a", "cluster": "c-x", "from-literal": "pw=" + fileCanary + ","}, a: []string{"app-env"}, words: []string{"a.env"}}, message: "--from-env-file cannot be combined with --from-file or --from-literal"},
	{name: "with a --from-file that is malformed", in: envFileIn{memberIn: namespacedEnvIn().memberIn, words: []string{"a.env"}, fileWords: []string{"=" + fileCanary}}, message: "--from-env-file cannot be combined with --from-file or --from-literal"},
	{name: "stdin twice", in: namespacedEnvIn("-", "-"), message: "--from-env-file is given a path of - more than once; stdin can be read once"},
	{name: "stdin from a terminal", in: envFileIn{memberIn: namespacedEnvIn().memberIn, words: []string{"a.env", "-"}, terminal: true}, message: "--from-env-file reads stdin, which is a terminal; pipe the file on stdin or give a file"},
}

// TestCreateSecretFromEnvFileRefusalsComeBeforeAnyRequestOrRead asserts that
// the flag given with --from-file or --from-literal, and stdin given twice or
// from a terminal, are refused with VALIDATION and a fixed message, that no
// file or stdin is read and no request is made, and that no text typed is
// quoted.
func TestCreateSecretFromEnvFileRefusalsComeBeforeAnyRequestOrRead(t *testing.T) {
	t.Parallel()
	for _, row := range envFileBeforeReadRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			src := &mapSource{}
			cmd := NewCreateSecret(noRequestFactory{t: t}, src)
			_, _, err := planMember(t, t.Context(), cmd, row.in)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, row.message, ce.Message)
			assert.NotContains(t, ce.Message, fileCanary)
			assert.NotContains(t, ce.Hint, fileCanary)
			assert.Empty(t, src.reads, "no file or stdin was read")
		})
	}
}

var (
	envArgumentText = regexp.MustCompile("the [0-9]+(?:st|nd|rd|th) --from-env-file")
	envLineText     = regexp.MustCompile("line [0-9]+")
)

// envTextShape is a refusal or warning text with the position of its
// arguments and its line numbers replaced.
func envTextShape(text string) string {
	return envLineText.ReplaceAllString(envArgumentText.ReplaceAllString(text, "<argument>"), "line N")
}

// envFileTextShapes is every refusal and warning text of --from-env-file, with
// the arguments and line numbers replaced by envTextShape. It is written here
// and not read from the code: a reworded text fails
// TestCreateSecretFromEnvFileEveryTextHasARow until its row is changed, and a
// new site of a text fails TestCreateSecretFromEnvFileEveryTextSiteIsCounted.
var envFileTextShapes = []string{
	"--from-env-file cannot be combined with --from-file or --from-literal",
	"--from-env-file is given a path of - more than once; stdin can be read once",
	"--from-env-file reads stdin, which is a terminal; pipe the file on stdin or give a file",
	"<argument> cannot be read: no such file or directory",
	"the file of <argument> has no KEY=value line; it adds no key to the Secret",
	"the file read from stdin for <argument> has no KEY=value line; it adds no key to the Secret",
	"<argument> reads stdin, which an earlier --from-env-file already read; stdin can be read once",
	"the file of <argument> starts with a UTF-16 byte order mark; save the file as UTF-8",
	"the file read from stdin for <argument> starts with a UTF-16 byte order mark; save the file as UTF-8",
	"cannot read stdin for <argument>",
	"line N of <argument> has a key that is not valid for a Secret or as an environment variable name; a key is up to 253 letters, digits, \"-\", \"_\" or \".\", does not start with a digit, is not \".\" and does not start with \"..\"",
	"line N of <argument> has a key that is not valid for a Secret or as an environment variable name; a key is up to 253 letters, digits, \"-\", \"_\" or \".\", does not start with a digit, is not \".\" and does not start with \"..\"" + utf16Text,
	"line N of <argument> has a value in quotes; the quotes are stored as part of the value",
	"line N of <argument> has no \"=\"; write the line as KEY=value",
	"line N of <argument> is not UTF-8 text",
	"line N of <argument> repeats the key of line N of <argument>; give each key once",
	"the file of <argument> is a terminal; give a file, or give a path of - and pipe the file on stdin",
	"the file of <argument> is larger than 1 MiB, the size limit of a Secret",
	"the file read from stdin for <argument> is empty; pipe a non-empty file on stdin",
	"the file read from stdin for <argument> is larger than 1 MiB, the size limit of a Secret",
}

// TestCreateSecretFromEnvFileEveryTextHasARow asserts that the refusals and
// warnings of the three tables are exactly the texts of envFileTextShapes:
// each text has a row, and no row has another text.
func TestCreateSecretFromEnvFileEveryTextHasARow(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, row := range envFileSyntaxRows {
		for _, text := range append([]string{row.message}, row.warnings...) {
			if text != "" {
				seen[envTextShape(text)] = true
			}
		}
	}
	for _, rows := range [][]envFileRefusalRow{envFileRefusalRows, envFileBeforeReadRows} {
		for _, row := range rows {
			seen[envTextShape(row.message)] = true
		}
	}
	var got []string
	for shape := range seen {
		got = append(got, shape)
	}
	slices.Sort(got)
	want := slices.Sorted(slices.Values(envFileTextShapes))
	assert.Equal(t, want, got)
}

// TestCreateSecretFromEnvFileStoresValuesInData asserts that the keys of
// several env files go in the data field as base64 text of their values, in
// a Secret of a namespace and in a project-scoped Secret, with the type of
// --type, and that nothing goes in stringData.
func TestCreateSecretFromEnvFileStoresValuesInData(t *testing.T) {
	t.Parallel()
	files := map[string][]byte{
		"a.env": []byte("# registry\nUSER=ann\nPASSWORD=p=w d\n"),
		"b.env": []byte("TOKEN=t\r\nEMPTY=\r\n"),
	}
	want := map[string]string{"USER": "ann", "PASSWORD": "p=w d", "TOKEN": "t", "EMPTY": ""}

	t.Run("a namespace", func(t *testing.T) {
		t.Parallel()
		client := &memberClient{}
		in := namespacedEnvIn("a.env", "b.env")
		in.s["type"] = "kubernetes.io/basic-auth"
		eff, _, err := planMember(t, t.Context(), NewCreateSecret(stubFactory{c: client}, &mapSource{files: files}), in)
		require.NoError(t, err)
		assert.Equal(t, want, decodedData(t, client.created))
		assert.NotContains(t, client.created.Object, "stringData")
		typ, _, _ := unstructured.NestedString(client.created.Object, "type")
		assert.Equal(t, "kubernetes.io/basic-auth", typ)
		assert.Equal(t, "team-a", client.createdNS)
		assert.Empty(t, eff.Warnings)
	})

	t.Run("a project", func(t *testing.T) {
		t.Parallel()
		client := &memberClient{gets: map[string]*unstructured.Unstructured{"c-x/p-1": projectWithBackingNS("p-1", "p-backing-ns")}}
		in := envFileIn{s: map[string]string{"project": "web", "cluster": "c-x"}, a: []string{"shared"}, words: []string{"a.env", "b.env"}}
		_, _, err := planMember(t, webProjectCtx(t), NewCreateSecret(stubFactory{c: client}, &mapSource{files: files}), in)
		require.NoError(t, err)
		assert.Equal(t, "p-backing-ns", client.createdNS)
		assert.Equal(t, want, decodedData(t, client.created))
		assert.NotContains(t, client.created.Object, "stringData")
	})
}

// TestCreateSecretFromEnvFileReadsStdinOnce asserts that a path of - reads the
// env file from stdin with every UTF-8 byte order mark at its start dropped,
// beside a file, and that a path that is the stdin of the invocation is read
// the same way.
func TestCreateSecretFromEnvFileReadsStdinOnce(t *testing.T) {
	t.Parallel()
	const mark = byteOrderMarkText
	for name, tc := range map[string]struct {
		words []string
		stdin string
		want  map[string]string
	}{
		"no mark":                {[]string{"-"}, "A=1\r\nB=2\r\n", map[string]string{"A": "1", "B": "2"}},
		"one mark":               {[]string{"-"}, mark + "A=1\n", map[string]string{"A": "1"}},
		"two marks":              {[]string{"-"}, mark + mark + "A=1\n", map[string]string{"A": "1"}},
		"beside a file":          {[]string{"a.env", "-"}, mark + "B=2", map[string]string{"A": "1", "B": "2"}},
		"a path of stdin":        {[]string{"/dev/stdin"}, mark + mark + "A=1\n", map[string]string{"A": "1"}},
		"a path of stdin, first": {[]string{"/dev/stdin", "a.env"}, "B=2\n", map[string]string{"A": "1", "B": "2"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &memberClient{}
			files := map[string][]byte{"a.env": []byte("A=1\n"), "-": []byte(tc.stdin), "/dev/stdin": []byte(tc.stdin)}
			src := valueSource{mapSource: &mapSource{files: files}, stdin: map[string]bool{"/dev/stdin": true}}
			_, _, err := planMember(t, t.Context(), NewCreateSecret(stubFactory{c: client}, src), namespacedEnvIn(tc.words...))
			require.NoError(t, err)
			assert.Equal(t, tc.want, decodedData(t, client.created))
		})
	}
}

// TestCreateSecretFromEnvFileReadsNothingBeforeTheClusterAndProjectAreFound
// asserts that a cluster that cannot be resolved and a project that cannot be
// resolved are each refused with their own error before any file or stdin is
// read, and that nothing is planned for creation.
func TestCreateSecretFromEnvFileReadsNothingBeforeTheClusterAndProjectAreFound(t *testing.T) {
	t.Parallel()
	lost := runtime.WithProjectLookup(t.Context(), func(context.Context) (runtime.Project, error) {
		return runtime.Project{}, clierr.New(clierr.CodeNotFound, "no project matches the typed value")
	})
	files := map[string][]byte{"f.env": []byte("A=1\n"), "-": []byte("B=2\n")}
	projectIn := envFileIn{s: map[string]string{"project": "web", "cluster": "c-x"}, a: []string{"shared"}, words: []string{"f.env", "-"}}
	for name, tc := range map[string]struct {
		ctx     context.Context
		factory func(*memberClient) engine.ClusterClientFactory
		in      envFileIn
		message string
	}{
		"a cluster that cannot be resolved": {t.Context(), func(c *memberClient) engine.ClusterClientFactory { return unresolvedClusters{stubFactory{c: c}} },
			namespacedEnvIn("f.env", "-"), "no cluster matches the typed value"},
		"a cluster that cannot be resolved, project-scoped": {t.Context(), func(c *memberClient) engine.ClusterClientFactory { return unresolvedClusters{stubFactory{c: c}} },
			projectIn, "no cluster matches the typed value"},
		"a project that cannot be resolved": {lost, func(c *memberClient) engine.ClusterClientFactory { return stubFactory{c: c} },
			projectIn, "no project matches the typed value"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := &mapSource{files: files}
			client := &memberClient{}
			_, _, err := planMember(t, tc.ctx, NewCreateSecret(tc.factory(client), src), tc.in)
			require.ErrorContains(t, err, tc.message)
			assert.Empty(t, src.reads, "no file or stdin was read")
			assert.Nil(t, client.created)
		})
	}
}

// TestCreateSecretFromEnvFileNeverShowsTheValue asserts that the preview diff
// of a Secret with values from a file and from stdin shows each key with the
// value hidden, that neither a value, its base64 text, a key nor a path is in
// the Effect, its warnings or the result of the create, and that the data the
// server echoes is hidden.
func TestCreateSecretFromEnvFileNeverShowsTheValue(t *testing.T) {
	t.Parallel()
	src := &mapSource{files: map[string][]byte{
		fileCanary + ".env": []byte("FILEKEY=" + fileCanary + "-file\nQUOTED=\"" + fileCanary + "-quoted\"\n"),
		"-":                 []byte("STDINKEY=" + fileCanary + "-stdin\n"),
	}}
	client := &memberClient{}
	cmd := NewCreateSecret(stubFactory{c: client}, src)

	eff, exec, err := planMember(t, t.Context(), cmd, namespacedEnvIn(fileCanary+".env", "-"))
	require.NoError(t, err)

	assert.Equal(t, []safety.DiffEntry{
		{Path: "/data/FILEKEY", To: "<redacted>"},
		{Path: "/data/QUOTED", To: "<redacted>"},
		{Path: "/data/STDINKEY", To: "<redacted>"},
		{Path: "/metadata/namespace", To: "team-a"},
		{Path: "/type", To: "Opaque"},
	}, eff.Diff)
	assert.Equal(t, []string{"line 2 of the 1st --from-env-file has a value in quotes; the quotes are stored as part of the value"}, eff.Warnings)
	rendered, err := json.Marshal(eff)
	require.NoError(t, err)
	res, err := exec(t.Context())
	require.NoError(t, err)
	renderedResult, err := json.Marshal(res)
	require.NoError(t, err)
	obj, ok := res.Data.(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, obj, "data", "the result of a create hides the data the server echoes")
	for _, text := range []string{string(rendered), string(renderedResult)} {
		for _, v := range []string{fileCanary, encoded(fileCanary + "-file"), encoded(fileCanary + "-stdin"), encoded(fileCanary + "-quoted")} {
			assert.NotContains(t, text, v)
		}
	}
}

// TestCreateSecretFromEnvFileRefusalsNeverShowAPathAKeyAValueOrALine asserts
// that a refusal of a file with the canary as its path, as a key, as a value
// and as the text of a line, and a refusal of stdin with the canary in it,
// has the canary and its base64 text in no message and no hint.
func TestCreateSecretFromEnvFileRefusalsNeverShowAPathAKeyAValueOrALine(t *testing.T) {
	t.Parallel()
	c := fileCanary
	for name, tc := range map[string]struct {
		files map[string][]byte
		words []string
	}{
		"a missing path":                         {nil, []string{c}},
		"a key that is invalid":                  {map[string][]byte{"f": []byte(c + " x=v\n")}, []string{"f"}},
		"a key that is too long":                 {map[string][]byte{"f": []byte(strings.Repeat("a", 254) + c + "=v\n")}, []string{"f"}},
		"a key given twice":                      {map[string][]byte{"f": []byte(c + "=1\n" + c + "=2\n")}, []string{"f"}},
		"a key given twice across files":         {map[string][]byte{"f": []byte(c + "=1\n"), "g": []byte(c + "=2\n")}, []string{"f", "g"}},
		"a line with no equals":                  {map[string][]byte{"f": []byte(c + "\n")}, []string{"f"}},
		"a line with no equals and an export":    {map[string][]byte{"f": []byte("export " + c + "\n")}, []string{"f"}},
		"a line that is not UTF-8":               {map[string][]byte{"f": []byte("k=" + c + "\xff\n")}, []string{"f"}},
		"a comment line that is not UTF-8":       {map[string][]byte{"f": []byte("# " + c + "\xff\n")}, []string{"f"}},
		"a UTF-16 file":                          {map[string][]byte{"f": []byte("\xff\xfe" + c)}, []string{"f"}},
		"a file with the canary in a long line":  {map[string][]byte{"f": []byte(strings.Repeat("x", 100) + c)}, []string{"f"}},
		"stdin with an invalid key":              {map[string][]byte{"-": []byte(c + " x=v\n")}, []string{"-"}},
		"stdin with a line with no equals":       {map[string][]byte{"-": []byte(c + "\n")}, []string{"-"}},
		"stdin with a line that is not UTF-8":    {map[string][]byte{"-": []byte(c + "\xff\n")}, []string{"-"}},
		"a second file that is the canary":       {map[string][]byte{"f": []byte("a=1\n")}, []string{"f", c}},
		"a file over the limit with the canary":  {map[string][]byte{"f": append([]byte(c), make([]byte, maxSecretValueSize)...)}, []string{"f"}},
		"stdin over the limit with the canary":   {map[string][]byte{"-": append([]byte(c), make([]byte, maxSecretValueSize)...)}, []string{"-"}},
		"a key that is the canary and has a NUL": {map[string][]byte{"f": []byte(c + "\x00=v\n")}, []string{"f"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client, _, err := planEnvFile(t, tc.files, tc.words...)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok, "%v", err)
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Nil(t, client.created)
			for _, form := range canaryTextForms(c) {
				assert.NotContains(t, ce.Message, form)
				assert.NotContains(t, ce.Hint, form)
			}
		})
	}
}

// canaryTextForms returns the canary as typed and as base64 text of it at
// each of the three alignments.
func canaryTextForms(canary string) []string {
	forms := []string{canary}
	for pad := range 3 {
		enc := strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", pad)+canary)), "=")
		start := (8*pad + 5) / 6
		end := 8 * (pad + len(canary)) / 6
		forms = append(forms, enc[start:end])
	}
	return forms
}

// TestEnvFileWordFormatsHidden asserts that every verb prints no path of a
// --from-env-file argument, alone and inside a slice or a struct.
func TestEnvFileWordFormatsHidden(t *testing.T) {
	t.Parallel()
	w := envFileWord{path: fileCanary + ".env", position: 2}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%t", "%f", "%T"} {
		for _, got := range []string{fmt.Sprintf(verb, w), fmt.Sprintf(verb, []envFileWord{w}), fmt.Sprintf(verb, struct{ W envFileWord }{w}), fmt.Sprintf(verb, &w)} {
			assert.NotContains(t, got, fileCanary, verb)
		}
	}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d", "%t"} {
		assert.Equal(t, "<hidden>", fmt.Sprintf(verb, w), verb)
	}
}

// TestCreateSecretFromEnvFileProjectNeverShowsTheValue asserts that the
// preview and the result of a project-scoped Secret made from an env file
// have no value, key or base64 text of a value, and that the diff shows each
// key with its value hidden.
func TestCreateSecretFromEnvFileProjectNeverShowsTheValue(t *testing.T) {
	t.Parallel()
	src := &mapSource{files: map[string][]byte{"p.env": []byte("TOKEN=" + fileCanary + "\n")}}
	client := &memberClient{gets: map[string]*unstructured.Unstructured{"c-x/p-1": projectWithBackingNS("p-1", "p-backing-ns")}}
	in := envFileIn{s: map[string]string{"project": "web", "cluster": "c-x"}, a: []string{"shared"}, words: []string{"p.env"}}

	eff, exec, err := planMember(t, webProjectCtx(t), NewCreateSecret(stubFactory{c: client}, src), in)
	require.NoError(t, err)

	assert.Contains(t, eff.Diff, safety.DiffEntry{Path: "/data/TOKEN", To: "<redacted>"})
	rendered, err := json.Marshal(eff)
	require.NoError(t, err)
	res, err := exec(t.Context())
	require.NoError(t, err)
	renderedResult, err := json.Marshal(res)
	require.NoError(t, err)
	for _, text := range []string{string(rendered), string(renderedResult)} {
		assert.NotContains(t, text, fileCanary)
		assert.NotContains(t, text, encoded(fileCanary))
	}
}

// TestCreateSecretFromEnvFileKeepsACommaInAPath asserts that the value of
// --from-env-file is one path, whatever it has in it: a comma is part of the path,
// where kubectl splits the value at commas.
func TestCreateSecretFromEnvFileKeepsACommaInAPath(t *testing.T) {
	t.Parallel()
	files := map[string][]byte{"dir,1/a,b.env": []byte("A=1\n"), "dir": []byte("B=2\n")}
	client, _, err := planEnvFile(t, files, "dir,1/a,b.env")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"A": "1"}, decodedData(t, client.created))
}

// envFileTextSites is the number of places in secretenvfile.go that build a
// refusal or a warning: a call of a function of package clierr other than
// FlagArgument, a call of a method whose name starts with With, a call of
// fmt.Errorf or errors.New, and an append to a warnings field. A new place
// changes the count, and the test below fails until the number is changed with
// the row of the new text in envFileSyntaxRows or envFileRefusalRows and its
// entry in envFileTextShapes.
const envFileTextSites = 16

// TestCreateSecretFromEnvFileEveryTextSiteIsCounted asserts that the number of
// places in secretenvfile.go that build a refusal or a warning is
// envFileTextSites: a new refusal or warning cannot be added without a
// change to this file. An error built by a function that is not one of those
// of envFileTextSites is not counted.
func TestCreateSecretFromEnvFileEveryTextSiteIsCounted(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "secretenvfile.go", nil, parser.AllErrors)
	require.NoError(t, err)
	sites := 0
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			if strings.HasPrefix(fn.Sel.Name, "With") {
				sites++
				return true
			}
			pkg, ok := fn.X.(*ast.Ident)
			if !ok {
				return true
			}
			switch {
			case pkg.Name == "clierr" && fn.Sel.Name != "FlagArgument",
				pkg.Name == "fmt" && fn.Sel.Name == "Errorf",
				pkg.Name == "errors" && fn.Sel.Name == "New":
				sites++
			}
		case *ast.Ident:
			if fn.Name != "append" || len(call.Args) == 0 {
				return true
			}
			if first, ok := call.Args[0].(*ast.SelectorExpr); ok && first.Sel.Name == "warnings" {
				sites++
			}
		}
		return true
	})
	assert.Equal(t, envFileTextSites, sites, "secretenvfile.go has a new place that builds a refusal or a warning: add its row to envFileSyntaxRows or envFileRefusalRows, its text to envFileTextShapes and change envFileTextSites")
}
