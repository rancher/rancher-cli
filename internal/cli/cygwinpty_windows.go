//go:build windows

package cli

import (
	"encoding/binary"
	"os"

	"golang.org/x/sys/windows"
)

// isCygwinPtyPipe reports whether f is a pipe of a Cygwin or MSYS terminal
// (mintty without winpty). Such a terminal gives a Go program a named pipe in
// place of a console, and term.IsTerminal is false for it. The pipe is read by
// its name, as go-isatty does.
func isCygwinPtyPipe(f *os.File) bool {
	handle := windows.Handle(f.Fd())
	if kind, err := windows.GetFileType(handle); err != nil || kind != windows.FILE_TYPE_PIPE {
		return false
	}
	// FILE_NAME_INFO: the length of the name in bytes, then the name in UTF-16.
	buf := make([]byte, 4+2*windows.MAX_PATH)
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileNameInfo, &buf[0], uint32(len(buf))); err != nil {
		return false
	}
	size := int(binary.LittleEndian.Uint32(buf))
	if size%2 != 0 || size > len(buf)-4 {
		return false
	}
	name := make([]uint16, size/2)
	for i := range name {
		name[i] = binary.LittleEndian.Uint16(buf[4+2*i:])
	}
	return isCygwinPtyPipeName(windows.UTF16ToString(name))
}
