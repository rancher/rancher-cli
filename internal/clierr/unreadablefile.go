package clierr

import (
	"errors"
	"io/fs"
	"strconv"
)

// UnreadableFileText is the text of the refusal of a file, or of stdin, that
// cannot be read. argument names the input: its flag, or its flag and position,
// such as "--filename" or "the 2nd --from-file", or the name of its variable,
// such as RANCHER_CLI_CACERT. The text never quotes what the user typed,
// because a path that names no file may be a pasted secret. For a file the text
// adds the reason the operating system gives, never the path; the reason
// differs between operating systems. fromStdin is true when the input read
// stdin.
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

// Ordinal returns n with its English suffix: 1st, 2nd, 3rd, 4th, 11th, 12th,
// 13th, 21st. It takes the numbers of the arguments of a flag, from 1.
func Ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return strconv.Itoa(n) + suffix
}

// FlagArgument names the nth argument of a repeated flag, counted from 1, as
// "the 2nd --from-file". Every refusal or warning that names an argument of a
// repeated flag by its position on the command line writes it this way, never
// by what the user typed: it may be a pasted secret. flag is the name of the
// flag without its dashes.
func FlagArgument(flag string, n int) string {
	return "the " + Ordinal(n) + " --" + flag
}
