package projects

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/secret"
	"k8s.io/apimachinery/pkg/util/validation"
)

// flagFromFile is the flag that reads Secret values from files and stdin.
const flagFromFile = "from-file"

// stdinPath is the --from-file path that reads stdin.
const stdinPath = "-"

// fileWord is one --from-file argument split as kubectl splits it: the key and
// the path of [key=]path, and the argument's place among the occurrences of
// the flag, counted from 1.
type fileWord struct {
	key, path string
	position  int
}

// argument names the argument by its position among the occurrences of its
// flag, never by what the user typed: it may be a pasted secret.
func (w fileWord) argument() string { return clierr.FlagArgument(flagFromFile, w.position) }

// maxSecretValueSize is the most bytes the CLI reads for one value: a Secret
// holds at most 1 MiB in all, and the server refuses a larger object.
const maxSecretValueSize = 1 << 20

// Format hides the key and the path, which come from an argument that may be a
// pasted secret, for every verb fmt hands to a Formatter: every verb except %T,
// which prints only the type name, and %p. Three printers read the
// fields instead: %p, a printer that skips methods, such as the diff testify
// prints for two unequal values, and fmt itself for a word held in an
// unexported struct field, where it cannot call the method. Do not hold a
// word in an unexported struct field, or give assert.Equal a word built from
// user input: both print the key and the path.
func (fileWord) Format(f fmt.State, _ rune) {
	if _, err := io.WriteString(f, "<hidden>"); err != nil {
		return
	}
}

// splitFileWord splits one --from-file argument at its "=" as kubectl create
// secret generic does: with no "=" the key is the last element of the path,
// with one "=" the key is the part before it, and more than one is refused. A
// key must be a valid key of a Secret, as in kubectl. A refusal names the
// argument by its position and never quotes it: it may be a pasted secret.
func splitFileWord(w secret.Value, position int) (fileWord, error) {
	word := secret.Reveal(w)
	key, filePath, hasKey := strings.Cut(word, "=")
	switch {
	case strings.Count(word, "=") > 1:
		return fileWord{}, clierr.New(clierr.CodeValidation, fmt.Sprintf(
			"%s has more than one \"=\"; a key and a path cannot contain \"=\" (repeat --from-file for each value)", clierr.FlagArgument(flagFromFile, position)))
	case !hasKey:
		key, filePath = path.Base(filepath.ToSlash(word)), word
	case key == "":
		return fileWord{}, clierr.New(clierr.CodeValidation, clierr.FlagArgument(flagFromFile, position)+" has an empty key")
	}
	switch {
	case filePath == "":
		return fileWord{}, clierr.New(clierr.CodeValidation, clierr.FlagArgument(flagFromFile, position)+" has an empty path")
	case filePath == stdinPath && !hasKey:
		return fileWord{}, clierr.New(clierr.CodeValidation,
			clierr.FlagArgument(flagFromFile, position)+" reads stdin and needs a key; give <key>=-")
	case len(validation.IsConfigMapKey(key)) > 0:
		return fileWord{}, clierr.New(clierr.CodeValidation,
			clierr.FlagArgument(flagFromFile, position)+" has a key that is not valid for a Secret; a key is up to 253 letters, digits, \"-\", \"_\" or \".\", is not \".\" and does not start with \"..\"; give <key>=<path> to name it")
	}
	return fileWord{key: key, path: filePath, position: position}, nil
}

// fileWords reads the occurrences of --from-file and refuses what the command
// line cannot carry, before any request and before stdin or a file is read: a
// malformed argument, stdin read more than once or from a terminal, and a key
// given twice, also by a --from-literal pair.
func fileWords(in runtime.Input, literal map[string]any) ([]fileWord, error) {
	var words []fileWord
	stdinReads := 0
	for i, w := range in.Secrets(flagFromFile) {
		word, err := splitFileWord(w, i+1)
		if err != nil {
			return nil, err
		}
		for _, first := range words {
			if first.key == word.key {
				return nil, clierr.New(clierr.CodeValidation, fmt.Sprintf(
					"%s and %s give the same key; give each key once", first.argument(), word.argument()))
			}
		}
		if _, seen := literal[word.key]; seen {
			return nil, clierr.New(clierr.CodeValidation, fmt.Sprintf(
				"%s and --from-literal give the same key; give each key once", word.argument()))
		}
		if word.path == stdinPath {
			stdinReads++
		}
		words = append(words, word)
	}
	switch {
	case stdinReads > 1:
		return nil, clierr.New(clierr.CodeValidation, "--from-file is given a path of - more than once; stdin can be read once")
	case stdinReads == 1 && runtime.StdinIsTerminal(in):
		return nil, clierr.New(clierr.CodeValidation, "--from-file reads stdin, which is a terminal; pipe the value on stdin or give a file")
	}
	return words, nil
}

// readFiles reads the file or stdin of every word and returns the data field of
// the Secret: each key with the base64 text of the bytes read. The value of a
// file is its bytes as they are, as kubectl stores it; a warning names each
// file that starts with a byte order mark, and stdin that starts with a UTF-16
// mark; the mark is stored with the value. A path that names the stdin of the
// invocation is read as stdin is, once; a file that is a terminal, and a value
// over the size of a Secret, are refused.
func (c createSecretCmd) readFiles(words []fileWord) (map[string]any, []string, error) {
	files, wasStdin := c.valueFiles()
	data := make(map[string]any, len(words))
	var warnings []string
	stdinRead := false
	for _, w := range words {
		value, err := secret.Read(files.Read, w.path)
		fromStdin := wasStdin(w.path)
		if err != nil {
			return nil, nil, readRefusal(w, fromStdin, err)
		}
		if fromStdin && stdinRead {
			return nil, nil, clierr.New(clierr.CodeValidation, fmt.Sprintf(
				"%s reads stdin, which an earlier --from-file already read; stdin can be read once", w.argument()))
		}
		stdinRead = stdinRead || fromStdin
		encoded, size, mark := encodeValue(value, fromStdin)
		switch {
		case size > maxSecretValueSize:
			return nil, nil, readRefusal(w, fromStdin, engine.ErrFileTooLarge)
		case size == 0 && fromStdin:
			return nil, nil, clierr.New(clierr.CodeValidation, fmt.Sprintf(
				"the value read from stdin for %s is empty; pipe a non-empty value on stdin", w.argument()))
		case mark == utf8Mark && !fromStdin:
			warnings = append(warnings, fmt.Sprintf(
				"the file of %s starts with a UTF-8 byte order mark, which is stored as part of the value", w.argument()))
		case mark == utf16Mark:
			warnings = append(warnings, fmt.Sprintf(
				"%s starts with a UTF-16 byte order mark; the value is stored as UTF-16 bytes, mark included", origin(w, fromStdin)))
		}
		data[w.key] = encoded
	}
	return data, warnings, nil
}

// valueFiles returns the reader of the files and stdin that become Secret
// values, bound to the size of a Secret when the source can bind it, and the
// test of a path that is the stdin of the invocation.
func (c createSecretCmd) valueFiles() (engine.FileSource, func(path string) bool) {
	files := c.src
	wasStdin := func(path string) bool { return path == stdinPath }
	if vs, ok := c.src.(engine.ValueFileSource); ok {
		vf := vs.ForValues(maxSecretValueSize)
		files, wasStdin = vf, vf.WasStdin
	}
	return files, wasStdin
}

// readValues reads the files of the --from-env-file arguments, or those of the
// --from-file arguments: the command refuses both together before this point.
func (c createSecretCmd) readValues(words []fileWord, envWords []envFileWord) (map[string]any, []string, error) {
	if len(envWords) > 0 {
		return c.readEnvFiles(envWords)
	}
	return c.readFiles(words)
}

// origin names the value of an argument for a warning: its file or its stdin,
// by the position of the argument.
func origin(w fileWord, fromStdin bool) string {
	if fromStdin {
		return "the value read from stdin for " + w.argument()
	}
	return "the file of " + w.argument()
}

// readRefusal is the refusal of a file or stdin that cannot be read. It names
// the argument by its position and gives the operating system's reason, never
// the path: the argument may be a pasted secret, and the path of a file that
// does not exist is as likely to be one as its key. The reason differs by
// operating system. What the file holds is never part of a refusal. fromStdin
// is true when the argument read stdin, by "-" or by a path that names it.
func readRefusal(w fileWord, fromStdin bool, err error) error {
	switch {
	case errors.Is(err, engine.ErrFileIsTerminal):
		return clierr.New(clierr.CodeValidation, "the file of "+w.argument()+" is a terminal; give a file, or pipe the value on stdin with <key>=-")
	case errors.Is(err, engine.ErrFileTooLarge):
		return clierr.New(clierr.CodeValidation, origin(w, fromStdin)+" is larger than 1 MiB, the size limit of a Secret")
	}
	return clierr.New(clierr.CodeValidation, clierr.UnreadableFileText(w.argument(), fromStdin, err))
}

// byteOrderMark is the kind of byte order mark the bytes of a value start with.
type byteOrderMark int

const (
	noMark byteOrderMark = iota
	utf8Mark
	utf16Mark
)

// encodeValue returns the base64 text of the bytes of v, the form of the data
// field of a Secret, their number and the byte order mark they start with: the
// UTF-8 mark, or a UTF-16 mark (FF FE or FE FF, which Windows PowerShell 5.1
// writes at the start of a file saved with > or Out-File). A value read from
// stdin first loses the UTF-8 marks at its start, which Windows PowerShell 5.1
// sends before piped text; a file is kept byte for byte, and a UTF-16 mark is
// kept in a file and in stdin.
func encodeValue(v secret.Value, fromStdin bool) (string, int, byteOrderMark) {
	b := []byte(secret.Reveal(v))
	dropped := engine.DropLeadingByteOrderMarks(b)
	mark := noMark
	switch {
	case len(dropped) != len(b):
		mark = utf8Mark
	case bytes.HasPrefix(b, []byte{0xff, 0xfe}) || bytes.HasPrefix(b, []byte{0xfe, 0xff}):
		mark = utf16Mark
	}
	if fromStdin {
		b = dropped
	}
	return base64.StdEncoding.EncodeToString(b), len(b), mark
}
