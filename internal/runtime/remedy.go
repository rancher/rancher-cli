package runtime

import (
	"bytes"
	"encoding/json"
	"io"
	"slices"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/output"
)

// UnprintableConfigDirNote is what a text says in place of its commands
// when the config directory's path cannot be printed (clierr.NotQuotable):
// printed as it is, a shell would read another path, so no command can name
// it and none is offered.
const UnprintableConfigDirNote = "the config directory's path cannot be printed so that every supported shell reads it as written; the commands that would name it are left out"

// RemedyPrefix is what follows the word rancher in every remedy command an
// invocation against dir prints: --config and the directory, shell-quoted,
// for any dir, since the shell that runs the command may resolve another
// directory. Which invocations name their directory is the CLI layer's
// choice (IO.RemedyDir). printable is false when clierr.NotQuotable
// reports true for the path; the invocation then offers no command at all
// (withoutCommands).
func RemedyPrefix(dir string) (prefix string, printable bool) {
	fragment, ok := clierr.FlagFragment("--config", dir)
	if !ok {
		return "", false
	}
	return " " + fragment, true
}

// UnprintableProfileNote is what a text says in place of its commands when
// the profile the run was given cannot be printed (clierr.NotQuotable): a
// shell would read another name; no command can name it and none is offered.
const UnprintableProfileNote = "the profile name cannot be printed so that every supported shell reads it as written; the commands that would name it are left out"

// UnprintableFlagProfileNote is what a text says in place of the commands that
// need --profile when the profile the run was given is also a flag of the CLI:
// the CLI refuses a flag as the value of --profile, whatever the quoting.
const UnprintableFlagProfileNote = clierr.FlagProfileNote

// remedyParts is this invocation's RemedyPrefix and the profile part its
// remedies carry: none when its remedies name no directory or no profile.
// printable is false when a command cannot be written (the path or the
// profile name cannot be quoted); note then says why. leaving is true when the
// profile is also a flag of the CLI: every command is printed, those that
// need --profile excepted (clierr.ExpandRemediesLeavingProfile), and note says
// why.
func (streams IO) remedyParts() (dir, profile, note string, printable, leaving bool) {
	if streams.RemedyDir != "" {
		var ok bool
		if dir, ok = RemedyPrefix(streams.RemedyDir); !ok {
			return "", "", UnprintableConfigDirNote, false, false
		}
	}
	if streams.RemedyProfile != "" {
		if clierr.ProfileNameIsFlagSpelling(streams.RemedyProfile) && !clierr.NotQuotable(streams.RemedyProfile) {
			return dir, "", UnprintableFlagProfileNote, true, true
		}
		fragment, ok := clierr.ProfileFragment(streams.RemedyProfile)
		if !ok {
			return "", "", UnprintableProfileNote, false, false
		}
		profile = " " + fragment
	}
	return dir, profile, "", true, false
}

// keptBeforeCommand is the text kept from s when its remedy commands are left
// out: the text up to the clause that holds the first one (a clause opens
// after "; " or " ("), empty when the first clause holds it. When a line
// break comes before that command, the lines before the line that holds it
// are kept and byLine is true. found is false for a text with no command.
func keptBeforeCommand(s string) (kept string, found, byLine bool) {
	pieces, _ := clierr.SplitRemedies(s)
	before, found := pieces[0], len(pieces) > 1
	if !found {
		return s, false, false
	}
	if cut, ok := clierr.LastBreakBefore(before, len(before)); ok {
		return before[:cut], true, true
	}
	cut := max(strings.LastIndex(before, "; "), strings.LastIndex(before, " ("))
	if cut <= 0 {
		return "", true, false
	}
	return before[:cut], true, false
}

// withoutCommands is s with its remedy commands left out, for a directory
// no command can name: the text up to the clause that holds the first one,
// then UnprintableConfigDirNote. A text whose first clause holds a command
// becomes the note alone.
func withoutCommands(s string) string { return withoutCommandsNote(s, UnprintableConfigDirNote) }

// withoutCommandsNote is withoutCommands with the note for the value that
// cannot be printed.
func withoutCommandsNote(s, note string) string {
	kept, found, byLine := keptBeforeCommand(s)
	switch {
	case !found:
		return s
	case byLine:
		return clierr.AddNoteLine(s, kept, note)
	case kept == "":
		return note
	}
	return kept + "; " + note
}

// ExpandText is s with every remedy command it holds written for this
// invocation; when the directory cannot be printed, s without them and
// with the sentence that says why.
func (streams IO) ExpandText(s string) string {
	if !clierr.HasRemedy(s) {
		return s
	}
	dir, profile, note, printable, leaving := streams.remedyParts()
	if leaving {
		return clierr.ExpandRemediesLeavingProfile(s, dir, note)
	}
	if !printable {
		return withoutCommandsNote(s, note)
	}
	return clierr.ExpandRemediesProfile(s, dir, profile)
}

// ExpandError is ce with every remedy command in its message, hint,
// warnings and details written for this invocation. When the directory
// cannot be printed no command is offered (withoutErrorCommands).
func (streams IO) ExpandError(ce *clierr.Error) *clierr.Error {
	dir, profile, note, printable, leaving := streams.remedyParts()
	if leaving {
		return flattenMessage(leavingError(ce, dir, note))
	}
	if printable {
		return ce.MapText(func(s string) string { return clierr.FlattenBreak(clierr.ExpandRemediesProfile(s, dir, profile)) })
	}
	return flattenMessage(withoutErrorCommands(ce, note))
}

// flattenMessage is ce with the line breaks of its message written as "; ",
// for the one-line message of the json and yaml envelopes. It is applied after
// a cut, which reads the lines.
func flattenMessage(ce *clierr.Error) *clierr.Error {
	if flat := clierr.FlattenBreak(ce.Message); flat != ce.Message {
		return ce.WithMessage(flat)
	}
	return ce
}

// leavingError is ce with every remedy command written for a profile that is
// also a flag of the CLI (clierr.ExpandRemediesLeavingProfile): the commands
// that need --profile are left out, a hint that is one is dropped, and the
// note is in the message once.
func leavingError(ce *clierr.Error, dir, note string) *clierr.Error {
	removed := false
	out := withoutErrorCommandsBy(ce, note, func(s string) string {
		s = clierr.ExpandRemediesLeavingProfile(s, dir, note)
		removed = removed || strings.Contains(s, note)
		return s
	})
	if !removed {
		return ce.MapText(func(s string) string { return clierr.ExpandRemediesLeavingProfile(s, dir, note) })
	}
	return out
}

// withoutErrorCommands is ce for a directory no command can name: the hint,
// which is a command, is dropped whenever it has one; a details payload's
// command fields are emptied; every other text keeps its words up to the
// piece that has its first command and says why; and the message says it when
// no message or warning already does.
func withoutErrorCommands(ce *clierr.Error, note string) *clierr.Error {
	return withoutErrorCommandsBy(ce, note, func(s string) string { return withoutCommandsNote(s, note) })
}

// withoutErrorCommandsBy is withoutErrorCommands with the function that maps
// each text; a hint the function leaves with the note in it is dropped.
func withoutErrorCommandsBy(ce *clierr.Error, note string, cut func(string) string) *clierr.Error {
	out := ce.MapText(cut)
	if out == ce {
		return out
	}
	if clierr.HasRemedy(ce.Hint) && strings.Contains(out.Hint, note) {
		out.Hint = ""
	}
	if rc, ok := out.Details.(clierr.RemedyCommands); ok {
		out.Details = rc.MapCommands(func(s string) string {
			if s == note {
				return ""
			}
			return s
		})
	}
	said := strings.Contains(out.Message, note)
	for _, w := range out.Warnings() {
		said = said || strings.Contains(w, note)
	}
	if !said && holdsCommand(ce) {
		out.Message = clierr.AddNote(out.Message, note)
	}
	return out
}

// holdsCommand reports whether a text of ce that is mapped can hold a remedy
// command: its message, hint or a warning has one, or its details payload can
// hold one. When none can, there is nothing to leave out.
func holdsCommand(ce *clierr.Error) bool {
	if clierr.HasRemedy(ce.Message) || clierr.HasRemedy(ce.Hint) || slices.ContainsFunc(ce.Warnings(), clierr.HasRemedy) {
		return true
	}
	switch ce.Details.(type) {
	case clierr.RemedyText, clierr.RemedyCommands:
		return true
	}
	return false
}

// forErrorText is ce and notices ready for the text of an error, before the
// text is escaped. For a directory no command can name, every command is left
// out, as ExpandError leaves it out. For a profile that is also a flag of the
// CLI, ce is what ExpandError gives, so the text form and the json form carry
// the note the same way (no hint that holds only the note); the notices are
// expanded later. For any other directory, ce and notices are unchanged and
// their commands stay unexpanded.
func (streams IO) forErrorText(ce *clierr.Error, notices []string) (*clierr.Error, []string) {
	dir, _, note, printable, leaving := streams.remedyParts()
	if leaving {
		return leavingError(ce, dir, note), notices
	}
	if printable {
		return ce, notices
	}
	kept := make([]string, len(notices))
	for i, n := range notices {
		kept[i] = withoutCommandsNote(n, note)
	}
	return withoutErrorCommands(ce, note), kept
}

// resetCode is the escape sequence style.Style writes after the text of
// every wrap.
const resetCode = "\x1b[0m"

// ExpandLines is s with every remedy command it holds written for this
// invocation, for the text of a command's output, which has many lines. For a
// directory a command can name it writes what ExpandText writes. When the
// directory cannot be printed it changes only the lines that hold a command:
// such a line keeps its words up to the clause with the first command (a
// clause opens after "; " or " (") and then says why no command is offered, or
// is that sentence alone when the first clause holds the command. When the
// part of the line left out held the reset code of a styled span, the line
// ends with the reset code, so a style never runs into the next line. Every
// line keeps its line ending ("\n" or "\r\n"). A line with no command, and a
// text with none, is written as it is.
func (streams IO) ExpandLines(s string) string {
	if !clierr.HasRemedy(s) {
		return s
	}
	dir, profile, note, printable, leaving := streams.remedyParts()
	if leaving {
		return strings.Join(mapLines(s, func(body string) string {
			out := clierr.ExpandRemediesLeavingProfile(body, dir, note)
			if strings.Contains(out, note) && strings.Count(out, resetCode) < strings.Count(body, resetCode) {
				out += resetCode
			}
			return out
		}), "")
	}
	if printable {
		return clierr.ExpandRemediesProfile(s, dir, profile)
	}
	lines := strings.SplitAfter(s, "\n")
	for i, line := range lines {
		if !clierr.HasRemedy(line) {
			continue
		}
		body, newline := strings.CutSuffix(line, "\n")
		body, carriageReturn := strings.CutSuffix(body, "\r")
		kept, _, _ := keptBeforeCommand(body)
		out := withoutCommandsNote(body, note)
		if strings.Contains(body[len(kept):], resetCode) {
			out += resetCode
		}
		if carriageReturn {
			out += "\r"
		}
		if newline {
			out += "\n"
		}
		lines[i] = out
	}
	return strings.Join(lines, "")
}

// mapLines is the lines of s, each with f applied to its body (without the
// line ending) when it has a remedy command and kept as it is otherwise.
func mapLines(s string, f func(string) string) []string {
	lines := strings.SplitAfter(s, "\n")
	for i, line := range lines {
		if !clierr.HasRemedy(line) {
			continue
		}
		body, newline := strings.CutSuffix(line, "\n")
		body, carriageReturn := strings.CutSuffix(body, "\r")
		out := f(body)
		if carriageReturn {
			out += "\r"
		}
		if newline {
			out += "\n"
		}
		lines[i] = out
	}
	return lines
}

// expandData is the JSON document b with every remedy command in it written
// for this invocation, for the json and yaml output of a result or a preview.
// Each string of the document, an object key included, that holds this
// process's marker is decoded, mapped with ExpandText and written again: for a
// directory that can be printed every command names it with --config, for one
// that cannot be printed the string is the words before the clause with the
// first command followed by UnprintableConfigDirNote, or the note alone, and
// for an invocation with no directory it is the plain command. Only this
// process's marker is matched, so a string from a server, a file or another
// process, a U+2063 followed by the word rancher included, is written as it
// is. A changed string is written by a json.Encoder with HTML escaping off, so
// an escape in it can change spelling (the escape \u003c that a type's own
// MarshalJSON, built on json.Marshal, writes for "<" becomes "<") while its
// decoded value stays; every byte outside a changed string, key order and the
// digits of a number included, is copied as it is. For a directory that
// cannot be printed a key that starts with a command becomes the note, and a
// key with words before the command becomes those words and the note, so
// keys of one object can become the same key: json holds both, yaml keeps
// the last value (no production map is keyed by a command). A string that does not
// decode or encode leaves b as it is (the bytes come from encoding/json, so a
// string always decodes), and plainRemedyWriter then drops the marker.
func (streams IO) expandData(b []byte) []byte {
	if !bytes.Contains(b, markedRancher) && !bytes.Contains(b, markedOwnProfile) {
		return b
	}
	var out bytes.Buffer
	copied := 0
	for i := 0; i < len(b); i++ {
		if b[i] != '"' {
			continue
		}
		start := i
		for i++; i < len(b) && b[i] != '"'; i++ {
			if b[i] == '\\' {
				i++
			}
		}
		if i >= len(b) {
			break
		}
		literal := b[start : i+1]
		if !bytes.Contains(literal, markedRancher) && !bytes.Contains(literal, markedOwnProfile) {
			continue
		}
		var s string
		if err := json.Unmarshal(literal, &s); err != nil {
			return b
		}
		var encoded bytes.Buffer
		enc := json.NewEncoder(&encoded)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(streams.ExpandText(s)); err != nil {
			return b
		}
		out.Write(b[copied:start])
		out.Write(bytes.TrimSuffix(encoded.Bytes(), []byte("\n")))
		copied = i + 1
	}
	if copied == 0 {
		return b
	}
	out.Write(b[copied:])
	return out.Bytes()
}

// expandAll maps ExpandText over warnings.
func (streams IO) expandAll(warnings []string) []string {
	if len(warnings) == 0 {
		return warnings
	}
	out := make([]string, len(warnings))
	for i, w := range warnings {
		out[i] = streams.ExpandText(w)
	}
	return out
}

// plainRemedies is s with every remedy command written without a
// directory: the form for the text of a command whose descriptor sets
// PlainText (the output of another program).
func plainRemedies(s string) string { return clierr.ExpandRemedies(s, "") }

// plainRemedyWriter removes this process's marker from every remedy command
// written through it. The table, wide, name and template output of result
// data is not a remedy channel, so a command that reaches it prints as the
// plain command. For json and yaml, expandData has written each command
// before the bytes reach this writer, so it finds no marker there unless
// expandData left the document as it was. Each Write is taken whole: an
// encoder writes one value in one call, so a command is never split across
// two. The changes it makes: this process's marker directly before the word
// rancher is dropped, and every copy of clierr.RemovalMark is removed. A
// relayed text can carry the mark into result data. The json and yaml
// encoders write its characters as they are, never as escapes; this writer
// finds them there. Every other byte is written as it is, a U+2063 or a
// marker from any other source included.
type plainRemedyWriter struct{ w io.Writer }

var (
	markedRancher    = []byte(clierr.Rancher)
	markedOwnProfile = []byte(clierr.RancherOwnProfile)
	removalMark      = []byte(clierr.RemovalMark)
)

func (p plainRemedyWriter) Write(b []byte) (int, error) {
	if !bytes.Contains(b, markedRancher) && !bytes.Contains(b, markedOwnProfile) && !bytes.Contains(b, removalMark) {
		return p.w.Write(b)
	}
	out := bytes.ReplaceAll(bytes.ReplaceAll(bytes.ReplaceAll(b, removalMark, nil), markedRancher, []byte("rancher")), markedOwnProfile, []byte("rancher"))
	if _, err := p.w.Write(out); err != nil {
		return 0, err
	}
	return len(b), nil
}

// PrintableRemedies is output.Printable for a line that holds remedy
// commands: output.PrintableLines, the one place of the marker rule, with
// every newline removed, so the result is one line. Every character a
// terminal line cannot show is removed except the markers, which the
// invocation expands when it prints the line.
func PrintableRemedies(s string) string {
	return strings.ReplaceAll(output.PrintableLines(s), "\n", "")
}

// FilterRemedies is PrintableRemedies(x) as a clierr.Filtered, for a server
// value that may have a remedy command and goes into a result text or a
// notice (see clierr.Filtered). The text is followed by clierr.RemovalMark
// when PrintableRemedies changed x: a character removed, an invalid UTF-8 byte
// written as U+FFFD or a newline removed. FilterRemedies keeps this process's
// remedy markers, and they add no mark.
func FilterRemedies(x string) clierr.Filtered {
	p := PrintableRemedies(x)
	return clierr.NewFiltered(p, p != x)
}
