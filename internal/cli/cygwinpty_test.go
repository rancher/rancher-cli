package cli

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestIsCygwinPtyPipeName asserts which pipe names are the pipes of a Cygwin
// or MSYS terminal: the form is \{msys,cygwin}-<hex>-pty<digits>-{from,to}-master
// with an optional -nat after master, the form of the pipes that the terminal
// gives a program that is not a Cygwin or MSYS program.
func TestIsCygwinPtyPipeName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pipe string
		want bool
	}{
		{"msys, to master", `\msys-1888ae32e00d56aa-pty0-to-master`, true},
		{"msys, from master", `\msys-1888ae32e00d56aa-pty0-from-master`, true},
		{"cygwin, to master", `\cygwin-1888ae32e00d56aa-pty12-to-master`, true},
		{"cygwin, from master", `\cygwin-1888ae32e00d56aa-pty3-from-master`, true},
		{"msys, to master, nat", `\msys-1888ae32e00d56aa-pty0-to-master-nat`, true},
		{"msys, from master, nat", `\msys-1888ae32e00d56aa-pty0-from-master-nat`, true},
		{"cygwin, to master, nat", `\cygwin-1888ae32e00d56aa-pty12-to-master-nat`, true},
		{"cygwin, from master, nat", `\cygwin-1888ae32e00d56aa-pty3-from-master-nat`, true},
		{"a plain named pipe", `\mojo.5688.8052.183894467168040`, false},
		{"an anonymous pipe", `\Device\NamedPipe\Win32Pipes.00000b5c.00000001`, false},
		{"an empty name", "", false},
		{"another suffix", `\msys-1888ae32e00d56aa-pty0-to-master-x`, false},
		{"nat and another suffix", `\msys-1888ae32e00d56aa-pty0-to-master-nat-x`, false},
		{"a suffix that starts with nat", `\msys-1888ae32e00d56aa-pty0-to-master-natx`, false},
		{"a dash and nothing after master", `\msys-1888ae32e00d56aa-pty0-to-master-`, false},
		{"an extra part in front", `\x-msys-1888ae32e00d56aa-pty0-to-master`, false},
		{"another system", `\linux-1888ae32e00d56aa-pty0-to-master`, false},
		{"no leading backslash", `msys-1888ae32e00d56aa-pty0-to-master`, false},
		{"a name that is not hex", `\msys-xyz-pty0-to-master`, false},
		{"no hex part", `\msys--pty0-to-master`, false},
		{"no digits after pty", `\msys-1888ae32e00d56aa-pty-to-master`, false},
		{"another direction", `\msys-1888ae32e00d56aa-pty0-through-master`, false},
		{"another end", `\msys-1888ae32e00d56aa-pty0-to-slave`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, isCygwinPtyPipeName(tc.pipe))
		})
	}
}
