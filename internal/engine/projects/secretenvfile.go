package projects

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/secret"
	"k8s.io/apimachinery/pkg/util/validation"
)

// flagFromEnvFile is the flag that reads Secret values from files of
// KEY=value lines.
const flagFromEnvFile = "from-env-file"

// utf8ByteOrderMark is the three bytes of a UTF-8 byte order mark.
var utf8ByteOrderMark = []byte{0xef, 0xbb, 0xbf}

// envFileWord is one --from-env-file argument: the path of a file, or - for
// stdin, and its position among the arguments of the flag, counted from 1.
type envFileWord struct {
	path     string
	position int
}

// argument says which argument it is by its position among the arguments of
// its flag, never by what the user typed: it may be a pasted secret.
func (w envFileWord) argument() string { return clierr.FlagArgument(flagFromEnvFile, w.position) }

// Format hides the path, which comes from an argument that may be a pasted
// secret, as fileWord does.
func (envFileWord) Format(f fmt.State, _ rune) {
	if _, err := io.WriteString(f, "<hidden>"); err != nil {
		return
	}
}

// envFileWords returns the --from-env-file arguments. Before any request and
// before any file or stdin is read, it refuses the flag combined with
// --from-file or --from-literal, as kubectl does, and stdin that is given more
// than once or is a terminal. literal is the value of --from-literal.
func envFileWords(in runtime.Input, literal string) ([]envFileWord, error) {
	secrets := in.Secrets(flagFromEnvFile)
	if len(secrets) == 0 {
		return nil, nil
	}
	if literal != "" || len(in.Secrets(flagFromFile)) > 0 {
		return nil, clierr.New(clierr.CodeValidation, "--from-env-file cannot be combined with --from-file or --from-literal")
	}
	words := make([]envFileWord, 0, len(secrets))
	stdinReads := 0
	for i, s := range secrets {
		word := envFileWord{path: secret.Reveal(s), position: i + 1}
		if word.path == stdinPath {
			stdinReads++
		}
		words = append(words, word)
	}
	switch {
	case stdinReads > 1:
		return nil, clierr.New(clierr.CodeValidation, "--from-env-file is given a path of - more than once; stdin can be read once")
	case stdinReads == 1 && runtime.StdinIsTerminal(in):
		return nil, clierr.New(clierr.CodeValidation, "--from-env-file reads stdin, which is a terminal; pipe the file on stdin or give a file")
	}
	return words, nil
}

// readEnvFiles reads the file or stdin of every argument and returns the
// data field of the Secret: each key with the base64 text of its value, and
// the warnings of the preview. Files are read in the order given; a key
// repeated in a file or across files is refused. A path that is the stdin of
// the invocation is read as stdin is, once; a file that is a terminal, and a
// file over the size of a Secret, are refused.
func (c createSecretCmd) readEnvFiles(words []envFileWord) (map[string]any, []string, error) {
	files, wasStdin := c.valueFiles()
	d := envFileData{data: map[string]any{}, places: map[string]envKeyPlace{}}
	stdinRead := false
	for _, w := range words {
		value, err := secret.Read(files.Read, w.path)
		fromStdin := wasStdin(w.path)
		if err != nil {
			return nil, nil, envReadRefusal(w, fromStdin, err)
		}
		if fromStdin && stdinRead {
			return nil, nil, clierr.New(clierr.CodeValidation, fmt.Sprintf(
				"%s reads stdin, which an earlier --from-env-file already read; stdin can be read once", w.argument()))
		}
		stdinRead = stdinRead || fromStdin
		if err := d.add(value, w, fromStdin); err != nil {
			return nil, nil, err
		}
	}
	return d.data, d.warnings, nil
}

// envReadRefusal is the refusal of a file or stdin that cannot be read. It
// gives the position of the argument and the operating system's reason, never
// the path, as readRefusal does for --from-file.
func envReadRefusal(w envFileWord, fromStdin bool, err error) error {
	switch {
	case errors.Is(err, engine.ErrFileIsTerminal):
		return clierr.New(clierr.CodeValidation, "the file of "+w.argument()+" is a terminal; give a file, or give a path of - and pipe the file on stdin")
	case errors.Is(err, engine.ErrFileTooLarge):
		return clierr.New(clierr.CodeValidation, envOrigin(w, fromStdin)+" is larger than 1 MiB, the size limit of a Secret")
	}
	return clierr.New(clierr.CodeValidation, clierr.UnreadableFileText(w.argument(), fromStdin, err))
}

// envOrigin describes the file of an argument for a refusal: the file, or the
// file read from stdin, by the position of the argument.
func envOrigin(w envFileWord, fromStdin bool) string {
	if fromStdin {
		return "the file read from stdin for " + w.argument()
	}
	return "the file of " + w.argument()
}

// envKeyPlace is where a key first appeared: the argument and the line.
type envKeyPlace struct {
	word envFileWord
	line int
}

// envFileData is the data field of a Secret built from env files, and where
// each key came from.
type envFileData struct {
	data     map[string]any
	places   map[string]envKeyPlace
	warnings []string
}

// add parses the text of one env file the way kubectl create secret generic
// --from-env-file does, and stores each value as base64 text of its bytes:
//
//   - a line ends at a newline; one carriage return before it is dropped, as
//     bufio.ScanLines does, and the last line needs no newline; there is no
//     limit on the length of a line;
//   - every line must be UTF-8 text, a comment line too, and the first line
//     loses a UTF-8 byte order mark; a UTF-16 mark at the start is refused;
//   - leading white space is dropped; a line that is then empty, or starts
//     with #, is skipped;
//   - a line is split at its first "=", the key before it and the value after
//     it; a value keeps its quotes, its trailing white space and a # in it;
//   - a line with no "=" is refused, where kubectl reads the environment
//     variable of that name: this command reads no environment;
//   - a key must be valid for a Secret and a variable name, and given once in
//     all the files.
//
// A value read from stdin first loses every UTF-8 byte order mark at its
// start, which Windows PowerShell 5.1 sends before piped text. A refusal or
// a warning gives the position of the argument and the number of the line,
// counted from 1 over every line, and never repeats a path, a key, a value or
// a line.
func (d *envFileData) add(v secret.Value, w envFileWord, fromStdin bool) error {
	rest := []byte(secret.Reveal(v))
	if fromStdin {
		rest = engine.DropLeadingByteOrderMarks(rest)
		if len(rest) == 0 {
			return clierr.New(clierr.CodeValidation, fmt.Sprintf(
				"the file read from stdin for %s is empty; pipe a non-empty file on stdin", w.argument()))
		}
	}
	if bytes.HasPrefix(rest, []byte{0xff, 0xfe}) || bytes.HasPrefix(rest, []byte{0xfe, 0xff}) {
		return clierr.New(clierr.CodeValidation, envOrigin(w, fromStdin)+" starts with a UTF-16 byte order mark; save the file as UTF-8")
	}
	keys := 0
	for number := 1; len(rest) > 0; number++ {
		line := rest
		if i := bytes.IndexByte(rest, '\n'); i >= 0 {
			line, rest = rest[:i], rest[i+1:]
		} else {
			rest = nil
		}
		line = bytes.TrimSuffix(line, []byte{'\r'})
		if !utf8.Valid(line) {
			return clierr.New(clierr.CodeValidation, fmt.Sprintf("line %d of %s is not UTF-8 text", number, w.argument()))
		}
		if number == 1 {
			line = bytes.TrimPrefix(line, utf8ByteOrderMark)
		}
		line = bytes.TrimLeftFunc(line, unicode.IsSpace)
		if len(line) == 0 || line[0] == '#' {
			continue
		}
		key, value, hasValue := strings.Cut(string(line), "=")
		switch {
		case !hasValue:
			return clierr.New(clierr.CodeValidation, fmt.Sprintf(
				"line %d of %s has no \"=\"; write the line as KEY=value", number, w.argument()))
		case len(validation.IsEnvVarName(key)) > 0 || len(validation.IsConfigMapKey(key)) > 0:
			refusal := fmt.Sprintf(
				"line %d of %s has a key that is not valid for a Secret or as an environment variable name; a key is up to 253 letters, digits, \"-\", \"_\" or \".\", does not start with a digit, is not \".\" and does not start with \"..\"", number, w.argument())
			if strings.Contains(key, "\x00") {
				refusal += "; the file may be UTF-16 text: save it as UTF-8"
			}
			return clierr.New(clierr.CodeValidation, refusal)
		}
		if first, repeated := d.places[key]; repeated {
			return clierr.New(clierr.CodeValidation, fmt.Sprintf(
				"line %d of %s repeats the key of line %d of %s; give each key once", number, w.argument(), first.line, first.word.argument()))
		}
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			d.warnings = append(d.warnings, fmt.Sprintf(
				"line %d of %s has a value in quotes; the quotes are stored as part of the value", number, w.argument()))
		}
		d.places[key] = envKeyPlace{word: w, line: number}
		d.data[key] = base64.StdEncoding.EncodeToString([]byte(value))
		keys++
	}
	if keys == 0 {
		d.warnings = append(d.warnings, envOrigin(w, fromStdin)+" has no KEY=value line; it adds no key to the Secret")
	}
	return nil
}
