package cli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCreateSecretFromFileSendsTheBytesOfRealFiles asserts that a create
// secret with --from-file reads files from disk and sends their bytes as they
// are in the data field: CRLF line ends, a final newline, a byte order mark and
// bytes that are not UTF-8. A key typed before the path is the key; a path alone
// gives the last element of the path. The literal goes in stringData. Not
// parallel: it sets the process environment.
func TestCreateSecretFromFileSendsTheBytesOfRealFiles(t *testing.T) {
	restoreRawArgv(t)
	seen := &docSeen{}
	secretServer(t, secretCreateStub(seen), secretBearer)
	dir := t.TempDir()
	text := "{\r\n  \"auths\": {}\r\n}\r\n"
	binary := "\xef\xbb\xbf\x00\xff\xfe\r\n"
	textPath := filepath.Join(dir, "config.json")
	binaryPath := filepath.Join(dir, "store.p12")
	require.NoError(t, os.WriteFile(textPath, []byte(text), 0o600))
	require.NoError(t, os.WriteFile(binaryPath, []byte(binary), 0o600))

	stdout, stderr, code := runWithStdin(t, []string{"-o", "json", "create", "secret", "s", "--cluster", "c-x", "--namespace", "d",
		"--from-literal", "lit=v", "--from-file", ".dockerconfigjson=" + textPath, "--from-file", binaryPath, "--apply", "--yes"}, "")
	require.Zero(t, code, "stdout: %s stderr: %s", stdout, stderr)

	obj := seen.committed(t)
	data, _ := obj["data"].(map[string]any)
	require.Len(t, data, 2)
	for key, want := range map[string]string{".dockerconfigjson": text, "store.p12": binary} {
		encoded, _ := data[key].(string)
		got, err := base64.StdEncoding.DecodeString(encoded)
		require.NoError(t, err, key)
		assert.Equal(t, want, string(got), key)
	}
	stringData, _ := obj["stringData"].(map[string]any)
	assert.Equal(t, map[string]any{"lit": "v"}, stringData)
}

// assertNoPathInRefusal asserts that no string of the decoded error envelope of
// a refusal (every field and every key: data.error with its details and
// candidates, and the top-level warnings and summary) and no part of stdout
// holds path. It compares the decoded strings: a path with backslashes is
// escaped in the JSON the CLI writes and would pass a search of the rendered
// text.
func assertNoPathInRefusal(t *testing.T, path, stdout, stderr string) {
	t.Helper()
	var envelope map[string]any
	require.NoError(t, json.Unmarshal([]byte(stderr), &envelope), "stderr: %s", stderr)
	data, _ := envelope["data"].(map[string]any)
	require.NotEmpty(t, data["error"], "the envelope holds an error")
	for _, text := range stringsIn(envelope) {
		assert.NotContains(t, text, path, "no string of the envelope repeats the path")
	}
	assert.NotContains(t, stdout, path)
}

// stringsIn returns every string in a decoded JSON value: the strings of its
// arrays and objects, and the keys of its objects.
func stringsIn(v any) []string {
	switch x := v.(type) {
	case string:
		return []string{x}
	case []any:
		var out []string
		for _, e := range x {
			out = append(out, stringsIn(e)...)
		}
		return out
	case map[string]any:
		var out []string
		for k, e := range x {
			out = append(out, k)
			out = append(out, stringsIn(e)...)
		}
		return out
	}
	return nil
}

// TestCreateSecretFromFileRefusesAFileItCannotRead asserts that a missing file,
// a directory, a path below a plain file and a path typed with a drive letter
// or with backslashes are VALIDATION errors that name the argument by its
// position and never repeat the path, with no request to the server, whether the
// argument has a key or only a path. A path typed with a drive letter or
// backslashes and no key is refused for its key outside Windows, where a
// backslash is not a separator. The reason the operating system gives differs
// by platform; only the part before it is asserted. The paths are compared in
// the decoded error, not in the rendered text. Not parallel: it sets the process
// environment.
func TestCreateSecretFromFileRefusesAFileItCannotRead(t *testing.T) {
	restoreRawArgv(t)
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.txt")
	require.NoError(t, os.WriteFile(plain, []byte("x"), 0o600))
	directory := filepath.Join(dir, "d")
	testfs.DirectoryInPlaceOfFile(t, directory)
	for name, path := range map[string]string{
		"a missing file":                              filepath.Join(dir, "absent.txt"),
		"a directory in place of a file":              directory,
		"a path below a file that is not a directory": filepath.Join(plain, "below.txt"),
		"a drive letter path":                         `C:\Users\me\kc.pem`,
		"a backslash path":                            `.\token.txt`,
	} {
		for form, word := range map[string]string{"with a key": "k=" + path, "with a path only": path} {
			t.Run(name+" "+form, func(t *testing.T) {
				seen := &docSeen{}
				secretServer(t, secretCreateStub(seen), secretBearer)
				stdout, stderr, code := runWithStdin(t, []string{"-o", "json", "create", "secret", "s", "--cluster", "c-x", "--namespace", "d",
					"--from-file", word, "--dry-run"}, "")
				require.NotZero(t, code, stderr)
				ce := renderedError(t, "json", stderr)
				assert.Equal(t, "VALIDATION", string(ce.Code))
				want := "--from-file argument #1 cannot be read"
				if form == "with a path only" && !testfs.OnWindows() && strings.Contains(path, `\`) {
					want = "--from-file argument #1 has a key that a Secret cannot hold"
				}
				assert.Contains(t, ce.Message, want)
				assertNoPathInRefusal(t, path, stdout, stderr)
				assert.Empty(t, seen.writes, "a refused file sends no request")
			})
		}
	}
}

// TestCreateSecretFromFileRefusesAFileOverTheSizeOfASecret asserts that a file
// of more than 1 MiB is refused by its position with a message that names the
// limit, that the file of exactly 1 MiB is read, that no request is sent for the
// refused one and that its path is in no decoded part of the error. It runs on
// every platform. Not parallel: it sets the process environment.
func TestCreateSecretFromFileRefusesAFileOverTheSizeOfASecret(t *testing.T) {
	restoreRawArgv(t)
	dir := t.TempDir()
	over := filepath.Join(dir, "over.bin")
	require.NoError(t, os.WriteFile(over, make([]byte, 1<<20+1), 0o600))
	exact := filepath.Join(dir, "exact.bin")
	require.NoError(t, os.WriteFile(exact, make([]byte, 1<<20), 0o600))

	seen := &docSeen{}
	secretServer(t, secretCreateStub(seen), secretBearer)
	stdout, stderr, code := runWithStdin(t, []string{"-o", "json", "create", "secret", "s", "--cluster", "c-x", "--namespace", "d",
		"--from-file", "k=" + over, "--dry-run"}, "")
	require.NotZero(t, code, stderr)
	ce := renderedError(t, "json", stderr)
	assert.Equal(t, "VALIDATION", string(ce.Code))
	assert.Equal(t, "the file of --from-file argument #1 is larger than 1 MiB, the size limit of a Secret", ce.Message)
	assertNoPathInRefusal(t, over, stdout, stderr)
	assert.Empty(t, seen.writes, "a refused file sends no request")

	stdout, stderr, code = runWithStdin(t, []string{"-o", "json", "create", "secret", "s", "--cluster", "c-x", "--namespace", "d",
		"--from-file", "k=" + exact, "--dry-run"}, "")
	require.Zero(t, code, "stdout: %s stderr: %s", stdout, stderr)
}

// TestCreateSecretFromFileDoesNotReadAnEndlessFile asserts that a device that
// never ends is refused by its position after the limit, not read until memory
// runs out. Not parallel: it sets the process environment.
func TestCreateSecretFromFileDoesNotReadAnEndlessFile(t *testing.T) {
	testfs.SkipOnWindows(t, "Windows has no endless device file; the limit is asserted on a regular file")
	restoreRawArgv(t)
	seen := &docSeen{}
	secretServer(t, secretCreateStub(seen), secretBearer)

	stdout, stderr, code := runWithStdin(t, []string{"-o", "json", "create", "secret", "s", "--cluster", "c-x", "--namespace", "d",
		"--from-file", "k=/dev/zero", "--dry-run"}, "")
	require.NotZero(t, code, stderr)
	ce := renderedError(t, "json", stderr)
	assert.Equal(t, "the file of --from-file argument #1 is larger than 1 MiB, the size limit of a Secret", ce.Message)
	assertNoPathInRefusal(t, "/dev/zero", stdout, stderr)
	assert.Empty(t, seen.writes)
}

// TestCreateSecretFromFileReadsARedirectedFileOnce asserts that when stdin is a
// regular file (a shell redirect from a file) a --from-file path that is the
// descriptor of stdin counts as a second read of stdin and is refused by its
// position, before any request. A read through the descriptor after "-" would
// give an empty value on systems where the path opens a duplicate that shares
// the read offset. It runs where /dev/fd exists. Not parallel: it sets the
// process environment.
func TestCreateSecretFromFileReadsARedirectedFileOnce(t *testing.T) {
	testfs.SkipOnWindows(t, "Windows has no /dev/fd path to an open file")
	restoreRawArgv(t)
	seen := &docSeen{}
	secretServer(t, secretCreateStub(seen), secretBearer)
	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte("hunter2"), 0o600))
	stdin, err := os.Open(token)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stdin.Close() })
	descriptor := fmt.Sprintf("/dev/fd/%d", stdin.Fd())

	stdout, stderr, code := runWithReader(t, []string{"-o", "json", "create", "secret", "s", "--cluster", "c-x", "--namespace", "d",
		"--from-file", "a=-", "--from-file", "b=" + descriptor, "--dry-run"}, stdin)
	require.NotZero(t, code, "stdout: %s stderr: %s", stdout, stderr)
	ce := renderedError(t, "json", stderr)
	assert.Equal(t, "--from-file argument #2 reads stdin, which an earlier argument already read; stdin can be read once", ce.Message)
	assertNoPathInRefusal(t, descriptor, stdout, stderr)
	assert.Empty(t, seen.writes)
}

// TestStringsInWalksTheWholeError asserts that the helper behind
// assertNoPathInRefusal returns every string of a decoded envelope: the strings
// of nested objects and arrays, as in details, candidates and warnings, and
// object keys.
func TestStringsInWalksTheWholeError(t *testing.T) {
	t.Parallel()
	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(`{"message":"m","details":{"inner":["d1",{"deep":"d2"}]},"candidates":["c1","c2"],"warnings":["w1"],"n":3}`), &decoded))
	assert.ElementsMatch(t, []string{"message", "m", "details", "inner", "d1", "deep", "d2", "candidates", "c1", "c2", "warnings", "w1", "n"}, stringsIn(decoded))
}

// TestCreateSecretFromFileRefusesARedirectedFileNamedByItsPathAndStdin asserts
// that when stdin is a regular file (a shell redirect from a file), naming that
// file by its own path and reading stdin with "-" are two reads of stdin, in
// either order: the second argument is refused by its position, with no
// request and no path in the refusal. A regular file compares by its file
// identity on every platform: the test runs on Windows too. Not parallel: it sets
// the process environment.
func TestCreateSecretFromFileRefusesARedirectedFileNamedByItsPathAndStdin(t *testing.T) {
	restoreRawArgv(t)
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte("hunter2"), 0o600))
	for name, words := range map[string][]string{
		"its path then stdin": {"a=" + path, "b=-"},
		"stdin then its path": {"a=-", "b=" + path},
	} {
		t.Run(name, func(t *testing.T) {
			seen := &docSeen{}
			secretServer(t, secretCreateStub(seen), secretBearer)
			stdin, err := os.Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = stdin.Close() })

			stdout, stderr, code := runWithReader(t, []string{"-o", "json", "create", "secret", "s", "--cluster", "c-x", "--namespace", "d",
				"--from-file", words[0], "--from-file", words[1], "--dry-run"}, stdin)
			require.NotZero(t, code, "stdout: %s stderr: %s", stdout, stderr)
			ce := renderedError(t, "json", stderr)
			assert.Equal(t, "--from-file argument #2 reads stdin, which an earlier argument already read; stdin can be read once", ce.Message)
			assertNoPathInRefusal(t, path, stdout, stderr)
			assert.Empty(t, seen.writes)
		})
	}
}

// TestCreateSecretFromFileStoresADeviceOfStdinAsAnEmptyValue asserts that a
// character device named by its path is read as a file even when stdin is the
// same device: /dev/null (NUL on Windows) gives an empty value, as in kubectl,
// and is never taken for stdin, which would refuse it as an empty stdin value.
// Not parallel: it sets the process environment.
func TestCreateSecretFromFileStoresADeviceOfStdinAsAnEmptyValue(t *testing.T) {
	restoreRawArgv(t)
	seen := &docSeen{}
	secretServer(t, secretCreateStub(seen), secretBearer)
	device := nullDevice()
	stdin, err := os.Open(device)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stdin.Close() })

	stdout, stderr, code := runWithReader(t, []string{"-o", "json", "create", "secret", "s", "--cluster", "c-x", "--namespace", "d",
		"--from-file", "k=" + device, "--apply", "--yes"}, stdin)
	require.Zero(t, code, "stdout: %s stderr: %s", stdout, stderr)
	data, _ := seen.committed(t)["data"].(map[string]any)
	assert.Equal(t, map[string]any{"k": ""}, data)
}

// nullDevice is the path of the device that is always empty.
func nullDevice() string {
	if testfs.OnWindows() {
		return "NUL"
	}
	return "/dev/null"
}
