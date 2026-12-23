package cli

import (
	"os"
	"regexp"
)

// cygwinPtyPipeNamePattern matches the name of a pipe that the terminal of
// Git Bash (mintty) or another Cygwin or MSYS shell gives a program in place
// of a console: \{msys,cygwin}-<hex>-pty<digits>-{from,to}-master, with -nat
// after master for the pipes of a program that is not a Cygwin or MSYS
// program, as Git for Windows runs this one.
var cygwinPtyPipeNamePattern = regexp.MustCompile(`^\\(msys|cygwin)-[0-9a-f]+-pty[0-9]+-(from|to)-master(-nat)?$`)

// isCygwinPtyPipeName reports whether name is the name of such a pipe.
func isCygwinPtyPipeName(name string) bool {
	return cygwinPtyPipeNamePattern.MatchString(name)
}

// fileIsCygwinPty reports whether v is a file that is the pipe of a Cygwin or
// MSYS terminal. It is false on every system but Windows, and for anything
// that is not an *os.File.
func fileIsCygwinPty(v any) bool {
	f, ok := v.(*os.File)
	return ok && isCygwinPtyPipe(f)
}
