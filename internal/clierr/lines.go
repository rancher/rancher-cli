package clierr

import "strings"

// LineBreak separates the lines of a message that prints as a first line and
// one line for each step after it (HeadAndSteps). It is this process's remedy
// marker followed by a newline. Text from a server, a file or another
// process cannot hold it, and only a message this CLI built has lines. A text
// that is one line writes the break as "; " (FlattenBreak). Only this package
// names it; every other package builds and cuts a message through the
// functions below.
var LineBreak = RemedyMarker + "\n"

// HeadAndSteps is head followed by each step, a line break before each one.
// With no step it is head. A step is a remedy, a line that explains a
// placeholder of one, a note, or the refusal that another error gave the config
// file. Except for that refusal, a step holds at most one command, at its end,
// and no line break of its own. The refusal line can hold a command before more
// text, as TestThePluginRefusalPrintsItsHeadFirstAndOneRemedyToALine allows.
func HeadAndSteps(head string, steps ...string) string {
	var b strings.Builder
	b.WriteString(head)
	for _, step := range steps {
		b.WriteString(LineBreak)
		b.WriteString(step)
	}
	return b.String()
}

// SplitSteps cuts text at each line break: the first line, then the lines
// after it. A text with no line break is the head alone.
func SplitSteps(text string) (head string, steps []string) {
	head, rest, found := strings.Cut(text, LineBreak)
	if !found {
		return text, nil
	}
	return head, strings.Split(rest, LineBreak)
}

// FlattenBreak is text with each line break written as "; ", the one-line form
// of a message that Error, the json and yaml envelopes and the fallback line
// carry.
func FlattenBreak(text string) string {
	if !strings.Contains(text, LineBreak) {
		return text
	}
	return strings.ReplaceAll(text, LineBreak, "; ")
}

// LastBreakBefore is the index of the last line break in text that starts
// before index i, and false when there is none.
func LastBreakBefore(text string, i int) (cut int, ok bool) {
	end := min(len(text), i+len(LineBreak)-1)
	cut = strings.LastIndex(text[:end], LineBreak)
	return cut, cut >= 0 && cut < i
}

// AddNote is text with note added, unless text already holds the note: on a
// line of its own when text has lines, otherwise after "; ". An empty text
// becomes the note.
func AddNote(text, note string) string {
	switch {
	case strings.Contains(text, note):
		return text
	case text == "":
		return note
	case strings.Contains(text, LineBreak):
		return text + LineBreak + note
	}
	return text + "; " + note
}

// AddNoteLine is kept, the lines of original that are left after a cut at a
// line break, with note added as a line of its own, unless kept already holds
// the note. When original has no line break, the cut was inside one line: the
// note follows after "; " as AddNote writes it, and a text with no lines never
// gets one.
func AddNoteLine(original, kept, note string) string {
	switch {
	case strings.Contains(kept, note):
		return kept
	case kept == "":
		return note
	case !strings.Contains(original, LineBreak):
		return kept + "; " + note
	}
	return kept + LineBreak + note
}
