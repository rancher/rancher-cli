package cli

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/term"
)

// valueFileOf returns the reader of files that become a secret value, bound to
// limit bytes, over src.
func valueFileOf(t *testing.T, src fileSource, limit int) engine.ValueFile {
	t.Helper()
	vs, ok := engine.FileSource(src).(engine.ValueFileSource)
	require.True(t, ok, "the file source is a ValueFileSource")
	return vs.ForValues(limit)
}

// TestValueFileReadsAtMostTheLimit asserts that a file of exactly the limit is
// read, that a file of one byte more is refused with engine.ErrFileTooLarge, and
// that stdin is bound the same way. It runs on every platform.
func TestValueFileReadsAtMostTheLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	exact, over := filepath.Join(dir, "exact"), filepath.Join(dir, "over")
	require.NoError(t, os.WriteFile(exact, []byte("0123456789"), 0o600))
	require.NoError(t, os.WriteFile(over, []byte("0123456789a"), 0o600))

	got, err := valueFileOf(t, fileSource{stdin: strings.NewReader("0123456789")}, 10).Read(exact)
	require.NoError(t, err)
	assert.Equal(t, "0123456789", string(got))

	_, err = valueFileOf(t, fileSource{}, 10).Read(over)
	require.ErrorIs(t, err, engine.ErrFileTooLarge)

	got, err = valueFileOf(t, fileSource{stdin: strings.NewReader("0123456789")}, 10).Read("-")
	require.NoError(t, err)
	assert.Equal(t, "0123456789", string(got))
	_, err = valueFileOf(t, fileSource{stdin: strings.NewReader("0123456789a")}, 10).Read("-")
	require.ErrorIs(t, err, engine.ErrFileTooLarge)

	_, err = valueFileOf(t, fileSource{}, 10).Read(filepath.Join(dir, "absent"))
	require.Error(t, err)
	assert.NotErrorIs(t, err, engine.ErrFileTooLarge)
}

// endlessReader yields the byte a forever and counts the bytes it gave.
type endlessReader struct{ read int }

func (e *endlessReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'a'
	}
	e.read += len(p)
	return len(p), nil
}

// TestValueFileReadsNoMoreThanTheLimitPlusOne asserts that a source that never
// ends is read for at most one byte more than the limit: memory is bounded by
// the limit and not by the size of what the path holds. It runs on every
// platform.
func TestValueFileReadsNoMoreThanTheLimitPlusOne(t *testing.T) {
	t.Parallel()
	endless := &endlessReader{}
	_, err := valueFileOf(t, fileSource{stdin: endless}, 1000).Read("-")
	require.ErrorIs(t, err, engine.ErrFileTooLarge)
	assert.LessOrEqual(t, endless.read, 1000+512, "the read stops at the limit, within one buffer")
}

// TestValueFileDoesNotReadAnEndlessFile asserts that a device that never ends
// is refused after the limit, not read until memory runs out.
func TestValueFileDoesNotReadAnEndlessFile(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, "Windows has no endless device file; the limit is asserted on a regular file")
	_, err := valueFileOf(t, fileSource{}, 4096).Read("/dev/zero")
	require.ErrorIs(t, err, engine.ErrFileTooLarge)
}

// TestValueFileRefusesATerminal asserts that a file that opens to a terminal
// is refused with engine.ErrFileIsTerminal before anything is read, and that
// the same file is read when it is not one. The answer of the operating system
// is replaced here by a function: the test runs on every platform.
func TestValueFileRefusesATerminal(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "f")
	require.NoError(t, os.WriteFile(path, []byte("value"), 0o600))

	_, err := valueFileOf(t, fileSource{isTerminal: func(*os.File) bool { return true }}, 100).Read(path)
	require.ErrorIs(t, err, engine.ErrFileIsTerminal)

	got, err := valueFileOf(t, fileSource{isTerminal: func(*os.File) bool { return false }}, 100).Read(path)
	require.NoError(t, err)
	assert.Equal(t, "value", string(got))
}

// TestValueFileRefusesTheControllingTerminal asserts that the device of the
// controlling terminal (/dev/tty, or CONIN$ on Windows) is refused when the
// test run has one. It skips where the device cannot be opened, as in a CI job
// with no terminal.
func TestValueFileRefusesTheControllingTerminal(t *testing.T) {
	t.Parallel()
	device := "/dev/tty"
	if testfs.OnWindows() {
		device = "CONIN$"
	}
	f, err := os.Open(device)
	if err != nil {
		t.Skipf("no controlling terminal: %v", err)
	}
	isTerminal := term.IsTerminal(int(f.Fd()))
	require.NoError(t, f.Close())
	if !isTerminal {
		t.Skipf("%s is not a terminal here", device)
	}

	_, err = valueFileOf(t, fileSource{}, 100).Read(device)
	require.ErrorIs(t, err, engine.ErrFileIsTerminal)
}

// TestValueFileWasStdin asserts which paths are the stdin of the invocation
// once read: "-", a path to the very pipe stdin is, and the regular file stdin
// was redirected from, by its own path; another regular file is not, a path
// never read is not, and neither is anything when stdin is not an *os.File. The
// regular file half runs on every platform.
func TestValueFileWasStdin(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	regular := filepath.Join(dir, "regular")
	require.NoError(t, os.WriteFile(regular, []byte("x"), 0o600))
	another := filepath.Join(dir, "another")
	require.NoError(t, os.WriteFile(another, []byte("x"), 0o600))
	file, err := os.Open(regular)
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })

	assert.True(t, valueFileOf(t, fileSource{}, 10).WasStdin("-"))
	redirected := valueFileOf(t, fileSource{stdin: file}, 10)
	_, err = redirected.Read(regular)
	require.NoError(t, err)
	assert.True(t, redirected.WasStdin(regular), "the regular file stdin was redirected from is stdin")
	_, err = redirected.Read(another)
	require.NoError(t, err)
	assert.False(t, redirected.WasStdin(another), "another regular file is not")
	notFile := valueFileOf(t, fileSource{stdin: strings.NewReader("x")}, 10)
	_, err = notFile.Read(regular)
	require.NoError(t, err)
	assert.False(t, notFile.WasStdin(regular))
	assert.False(t, notFile.WasStdin(filepath.Join(dir, "never-read")))

	testfs.SkipOnWindows(t, "Windows has no path to an open pipe")
	r, w, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	pipePath := fmt.Sprintf("/dev/fd/%d", r.Fd())
	vf := valueFileOf(t, fileSource{stdin: r}, 100)
	assert.False(t, vf.WasStdin(pipePath), "a path that was not read")
	_, err = w.WriteString("piped")
	require.NoError(t, err)
	require.NoError(t, w.Close())
	got, err := vf.Read(pipePath)
	require.NoError(t, err)
	assert.Equal(t, "piped", string(got))
	assert.True(t, vf.WasStdin(pipePath), "a path to the pipe that is stdin")

	other, ow, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close(); _ = ow.Close() })
	require.NoError(t, ow.Close())
	otherPath := fmt.Sprintf("/dev/fd/%d", other.Fd())
	_, err = vf.Read(otherPath)
	require.NoError(t, err)
	assert.False(t, vf.WasStdin(otherPath), "a path to another pipe")
}

// TestValueFileTakesADescriptorPathOfARedirectedFileForStdin asserts that a
// path to the descriptor of stdin is stdin when stdin was redirected from a
// regular file: the descriptor can be a duplicate that shares the read offset
// of stdin, and a value read through it after "-" would then be empty. It runs where
// /dev/fd exists.
func TestValueFileTakesADescriptorPathOfARedirectedFileForStdin(t *testing.T) {
	t.Parallel()
	testfs.SkipOnWindows(t, "Windows has no /dev/fd path to an open file")
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte("hunter2"), 0o600))
	stdin, err := os.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stdin.Close() })
	vf := valueFileOf(t, fileSource{stdin: stdin}, 100)

	got, err := vf.Read("-")
	require.NoError(t, err)
	assert.Equal(t, "hunter2", string(got))
	_, err = vf.Read(fmt.Sprintf("/dev/fd/%d", stdin.Fd()))
	require.NoError(t, err)
	assert.True(t, vf.WasStdin(fmt.Sprintf("/dev/fd/%d", stdin.Fd())), "the descriptor path of a redirected file is stdin")
}

// TestValueFileDoesNotTakeADeviceForStdin asserts that a character device is
// read as a file even when stdin is the same device (/dev/null, or NUL on
// Windows): it gives an empty value and WasStdin is false. It runs on every
// platform.
func TestValueFileDoesNotTakeADeviceForStdin(t *testing.T) {
	t.Parallel()
	device := nullDevice()
	stdin, err := os.Open(device)
	require.NoError(t, err)
	t.Cleanup(func() { _ = stdin.Close() })
	vf := valueFileOf(t, fileSource{stdin: stdin}, 10)

	got, err := vf.Read(device)
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.False(t, vf.WasStdin(device), "a device is read as a file")
}

// TestCanShareReadOffset asserts which files are compared with stdin: never a
// character device, on Windows only a regular file, and on every other system
// any other kind (a regular file, a pipe, a directory, a block device, a
// socket, an irregular file). Windows gives every pipe and device the same
// identity: two different ones would compare equal there.
func TestCanShareReadOffset(t *testing.T) {
	t.Parallel()
	device := fs.ModeDevice | fs.ModeCharDevice
	for name, tc := range map[string]struct {
		mode fs.FileMode
		goos string
		want bool
	}{
		"a regular file on unix":        {0o600, "linux", true},
		"a regular file on macOS":       {0o600, "darwin", true},
		"a regular file on Windows":     {0o600, "windows", true},
		"a pipe on unix":                {fs.ModeNamedPipe, "linux", true},
		"a pipe on Windows":             {fs.ModeNamedPipe, "windows", false},
		"a pipe on macOS":               {fs.ModeNamedPipe, "darwin", true},
		"a directory on unix":           {fs.ModeDir, "linux", true},
		"a directory on macOS":          {fs.ModeDir, "darwin", true},
		"a directory on Windows":        {fs.ModeDir, "windows", false},
		"a block device on unix":        {fs.ModeDevice, "linux", true},
		"a block device on macOS":       {fs.ModeDevice, "darwin", true},
		"a block device on Windows":     {fs.ModeDevice, "windows", false},
		"a socket on unix":              {fs.ModeSocket, "linux", true},
		"a socket on macOS":             {fs.ModeSocket, "darwin", true},
		"a socket on Windows":           {fs.ModeSocket, "windows", false},
		"an irregular file on unix":     {fs.ModeIrregular, "linux", true},
		"an irregular file on macOS":    {fs.ModeIrregular, "darwin", true},
		"an irregular file on Windows":  {fs.ModeIrregular, "windows", false},
		"a character device on unix":    {device, "linux", false},
		"a character device on macOS":   {device, "darwin", false},
		"a character device on Windows": {device, "windows", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, canShareReadOffset(tc.mode, tc.goos))
		})
	}
}
