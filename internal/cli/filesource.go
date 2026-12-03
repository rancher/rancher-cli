package cli

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"runtime"

	"github.com/rancher/rancher-cli/internal/engine"
	"golang.org/x/term"
)

// fileSource reads files and stdin. isTerminal tells whether an open file is a
// terminal; nil means the operating system's answer.
type fileSource struct {
	stdin      io.Reader
	isTerminal func(*os.File) bool
}

func newFileSource(stdin io.Reader) engine.FileSource { return fileSource{stdin: stdin} }

func (f fileSource) Read(path string) ([]byte, error) {
	if path == "-" {
		if f.stdin == nil {
			return nil, fmt.Errorf("no stdin available")
		}
		return io.ReadAll(f.stdin)
	}
	return os.ReadFile(path)
}

// ForValues returns the reader of files that become a secret value.
func (f fileSource) ForValues(limit int) engine.ValueFile {
	return &valueFile{fileSource: f, limit: limit, stdinPaths: map[string]bool{}}
}

// valueFile is a fileSource whose Read reads at most limit bytes and refuses a
// file that is a terminal. It remembers the paths that opened the stdin of the
// source. It is used by one command at a time.
type valueFile struct {
	fileSource
	limit      int
	stdinPaths map[string]bool
}

func (v *valueFile) Read(path string) ([]byte, error) {
	if path == "-" {
		if v.stdin == nil {
			return nil, fmt.Errorf("no stdin available")
		}
		return readAtMost(v.stdin, v.limit)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	terminal := v.isTerminal
	if terminal == nil {
		terminal = func(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }
	}
	if terminal(file) {
		return nil, engine.ErrFileIsTerminal
	}
	v.stdinPaths[path] = v.isStdin(file)
	return readAtMost(file, v.limit)
}

// isStdin reports whether file is the same file as the stdin of the source,
// which can be compared only when stdin is an *os.File. A path such as
// /dev/stdin opens a duplicate of descriptor 0 on some systems, and the two
// then share one read offset. What is compared: on every system except
// Windows, a file of any kind but a character device (a regular file stdin
// was redirected from, a pipe, a directory, a block device, a socket); on
// Windows, only a regular file, because no path opens a duplicate of a pipe
// there and Go gives every pipe and device the same identity: two
// different ones would compare equal. A character device is never compared:
// it has no read offset to share, and reading /dev/null or /dev/zero a second
// time gives the same bytes. The file is compared once open: a path such as
// /dev/fd/0 describes a different node to stat on some systems.
func (v *valueFile) isStdin(file *os.File) bool {
	std, ok := v.stdin.(*os.File)
	if !ok {
		return false
	}
	opened, err := file.Stat()
	if err != nil || !canShareReadOffset(opened.Mode(), runtime.GOOS) {
		return false
	}
	own, err := std.Stat()
	return err == nil && os.SameFile(opened, own)
}

// canShareReadOffset reports whether a file of this mode can be compared with
// stdin to tell if they share a read offset, on the operating system goos.
func canShareReadOffset(mode fs.FileMode, goos string) bool {
	switch {
	case mode&fs.ModeCharDevice != 0:
		return false
	case goos == "windows":
		return mode.IsRegular()
	}
	return true
}

// WasStdin reports whether path is "-" or the last Read of it opened the stdin
// of the source.
func (v *valueFile) WasStdin(path string) bool { return path == "-" || v.stdinPaths[path] }

// readAtMost reads r to its end and returns ErrFileTooLarge when it holds more
// than limit bytes; it never reads more than limit+1.
func readAtMost(r io.Reader, limit int) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		clear(b)
		return nil, err
	}
	if len(b) > limit {
		clear(b)
		return nil, engine.ErrFileTooLarge
	}
	return b, nil
}
