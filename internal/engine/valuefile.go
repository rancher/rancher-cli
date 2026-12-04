package engine

import (
	"errors"
	"io/fs"
)

// ErrFileIsTerminal is the error of a ValueFile for a path that opens to a
// terminal: reading it would wait for typed input.
var ErrFileIsTerminal = errors.New("the file is a terminal")

// ErrFileTooLarge is the error of a ValueFile for a file that holds more bytes
// than the limit it was made with.
var ErrFileTooLarge = errors.New("the file is larger than the limit")

// ValueFileSource is a FileSource that can also read files whose bytes become a
// secret value, with the bounds a value needs.
type ValueFileSource interface {
	FileSource
	// ForValues returns the source for those files, bound to limit bytes.
	ForValues(limit int) ValueFile
}

// ValueFile reads a file that becomes a secret value. Its Read returns
// ErrFileTooLarge for a file with more bytes than the limit, having read no
// more than limit+1, and ErrFileIsTerminal for a path that opens to a
// terminal.
type ValueFile interface {
	FileSource
	// WasStdin reports whether path is "-" or the last Read of it opened the
	// invocation's own stdin: the same file as stdin that can share its read
	// offset, such as the regular file stdin was redirected from, or a pipe
	// reached by a path such as /dev/stdin. A character device never is, and
	// on Windows only a regular file is.
	WasStdin(path string) bool
}

// UnreadableFileText is the text of the refusal of a file, or of stdin, that
// cannot be read. argument is the text that names the --from-file argument by
// its flag and position, such as "--from-file argument #2" or "the 2nd
// --from-file". The text never quotes what the user typed, because a path that
// names no file may be a pasted secret. For a file the text adds the reason the
// operating system gives, never the path; the reason differs between operating
// systems. fromStdin is true when the argument read stdin.
func UnreadableFileText(argument string, fromStdin bool, err error) string {
	if fromStdin {
		return "cannot read stdin for " + argument
	}
	text := argument + " cannot be read"
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		text += ": " + pe.Err.Error()
	}
	return text
}
