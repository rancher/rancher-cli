package clierr

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
)

// RemedyMarker opens every remedy command a builder writes, just ahead of
// the word rancher, so the invocation that prints the command decides what
// follows that word: the config directory it runs against unless a command
// pasted without --config would open the same one (kubectl's exec plugin and
// the kubeconfig command always name it, because their directory comes from
// the exec entry or a flag the operator's shell does not carry), or nothing.
//
// The marker is U+2063 (INVISIBLE SEPARATOR) followed by 32 characters
// chosen for each process, so text that came from anywhere else - a server,
// a file, another process - cannot hold it, and only this process's marker
// opens a remedy. U+2063 appears only as the first character. All of its
// characters are Unicode format characters, which output.Printable removes:
// a marker that reaches a terminal without being expanded leaves the plain
// command, and the command's own text is unchanged.
var RemedyMarker = markerFromBytes(markerBytes())

// Rancher begins every remedy command: Rancher + " auth login ...". It is
// a variable, since the marker is chosen when the process starts.
var Rancher = RemedyMarker + "rancher"

// ProfileMarker opens a remedy command that names its own profile or takes a
// profile name as an argument (`auth login <name>`, a command that types
// --profile itself). RemedyMarker opens every other remedy; an invocation that
// was given a profile writes --config and then --profile after the word
// rancher of those. After ProfileMarker it writes --config alone, since a
// second --profile beside a name of the command's own is a usage error. It is
// a second marker, chosen the same way, so that the two kinds of remedy stay
// apart in a text.
var ProfileMarker = markerFromBytes(markerBytes())

// RancherOwnProfile begins a remedy command that names its own profile or
// takes a profile name as an argument; the builders write it.
var RancherOwnProfile = ProfileMarker + "rancher"

// markerRunes are the characters a marker holds after its first one,
// indexed by a two-bit value: U+2060 (WORD JOINER) for 0, U+2061 (FUNCTION
// APPLICATION) for 1, U+2062 (INVISIBLE TIMES) for 2 and U+2064 (INVISIBLE
// PLUS) for 3.
var markerRunes = [4]rune{'\u2060', '\u2061', '\u2062', '\u2064'}

// markerBytes is 8 random bytes from one call of the top-level Uint64 of
// math/rand/v2, which the Go runtime seeds for each process and which
// never fails. crypto/rand is not used: its Read and its default reader
// end the process when the system random source fails, and the exec plugin
// must never end that way.
func markerBytes() [8]byte {
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], rand.Uint64())
	return b
}

// markerFromBytes is U+2063 followed by one character for every two bits of
// b: the bytes in order, the two lowest bits of each byte first, each pair
// read as a number from 0 to 3 that picks a character from markerRunes. All
// 64 bits of b change the result.
func markerFromBytes(b [8]byte) string {
	var sb strings.Builder
	sb.WriteString("\u2063")
	for _, v := range b {
		for shift := 0; shift < 8; shift += 2 {
			sb.WriteRune(markerRunes[(v>>shift)&3])
		}
	}
	return sb.String()
}

// withoutSeparator is s with every U+2063 removed, which any text can hold,
// whatever process wrote it.
func withoutSeparator(s string) string { return strings.ReplaceAll(s, "\u2063", "") }

// ExpandRemedies writes prefix after the word rancher in every remedy
// command s holds: " --config '<dir>'" for an invocation whose remedies
// name its config directory, "" for every other. A marker anywhere else is
// left as it is; only a marker ahead of rancher opens a remedy.
func ExpandRemedies(s, prefix string) string {
	return ExpandRemediesProfile(s, prefix, "")
}

// ExpandRemediesProfile is ExpandRemedies for an invocation that also names
// a profile: the remedies that open with Rancher get dir and then profile
// (" --profile '<name>'") after the word rancher; the remedies that open with
// RancherOwnProfile get dir alone, since they name a profile themselves or
// take a profile name as an argument.
func ExpandRemediesProfile(s, dir, profile string) string {
	if !strings.Contains(s, RemedyMarker) && !strings.Contains(s, ProfileMarker) {
		return s
	}
	s = openEntryNameRemediesAsOwn(s)
	s = strings.ReplaceAll(s, RancherOwnProfile, "rancher"+dir)
	return strings.ReplaceAll(s, Rancher, "rancher"+dir+profile)
}

// ExpandRemediesLeavingProfile is ExpandRemediesProfile for an invocation whose
// profile cannot be written after --profile: the remedies that open with
// RancherOwnProfile get dir alone, and the text from the clause of the first
// remedy that opens with Rancher on is left out, with note in its place (note
// alone when that is the first clause, and not repeated when the text before it
// holds it). The clause starts at the last "; " or " (" outside quotes after
// the last remedy kept, so a value in that remedy that holds one is never cut;
// with none, it starts right after that remedy's last flag, value or placeholder.
func ExpandRemediesLeavingProfile(s, dir, note string) string {
	pieces, openers := SplitRemedies(openEntryNameRemediesAsOwn(s))
	first := slices.Index(openers, Rancher)
	if first < 0 {
		return ExpandRemediesProfile(s, dir, "")
	}
	var b strings.Builder
	for k := range first {
		b.WriteString(pieces[k])
		b.WriteString(openers[k])
	}
	kept, last := b.String(), pieces[first]
	if first == 0 {
		cut := lastSeparator(last, quotedMask(last), 0)
		if cut <= 0 {
			return note
		}
		return withNote(last[:cut], note)
	}
	// The text after the opener of the last kept remedy starts with that
	// remedy; the clause of the next one starts after it.
	mask := quotedMask(last)
	from := commandEnd(last, mask, clauseEnd(last, mask))
	cut := max(from, lastSeparator(last, mask, from))
	return withNote(ExpandRemediesProfile(kept+last[:cut], dir, ""), note)
}

// quotedMask marks the bytes of s that are inside a quoted value or are a
// quote character. A single or double quote opens a value at the start of s or
// after white space, "=", "(" or "[", and the next quote of the same kind closes
// it, whatever follows, so an apostrophe inside a word (the server's) opens
// nothing. A quoted value is never cut.
func quotedMask(s string) []bool {
	mask := make([]bool, len(s))
	var open byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case open != 0:
			mask[i] = true
			if c == open {
				open = 0
			}
		case (c == '\'' || c == '"') && (i == 0 || strings.IndexByte(" \t\r\n=([", s[i-1]) >= 0):
			open, mask[i] = c, true
		}
	}
	return mask
}

// isWordEnd reports whether s[i] is white space outside the quotes of mask.
func isWordEnd(s string, mask []bool, i int) bool {
	return !mask[i] && strings.IndexByte(" \t\r\n", s[i]) >= 0
}

// isSeparatorAt reports whether "; " or " (" starts at i of s outside quotes.
func isSeparatorAt(s string, mask []bool, i int) bool {
	return !mask[i] && (strings.HasPrefix(s[i:], "; ") || strings.HasPrefix(s[i:], " ("))
}

// clauseEnd is the index of the first "; " or " (" in s outside quotes, or
// len(s) when there is none.
func clauseEnd(s string, mask []bool) int {
	for i := range s {
		if isSeparatorAt(s, mask, i) {
			return i
		}
	}
	return len(s)
}

// lastSeparator is the index of the last "; " or " (" at or after from in s
// outside quotes, or -1 when there is none.
func lastSeparator(s string, mask []bool, from int) int {
	for i := len(s) - 1; i >= from; i-- {
		if isSeparatorAt(s, mask, i) {
			return i
		}
	}
	return -1
}

// flagValue is the check the CLI layer sets: whether a flag name takes a value.
var flagValue atomic.Pointer[func(string) bool]

// SetFlagValueCheck sets the check the cut of a left-out remedy uses to keep
// the value word of a flag that takes one, and returns the one it replaced
// (nil when none was set). The CLI layer sets it from its command tree; until
// it is set no flag takes a value.
func SetFlagValueCheck(f func(string) bool) (previous func(string) bool) {
	if old := flagValue.Swap(&f); old != nil {
		return *old
	}
	return nil
}

// takesAValueWord reports whether word is a flag, written with no "=", that
// takes its value as the next word.
func takesAValueWord(word string) bool {
	check := flagValue.Load()
	if check == nil || !strings.HasPrefix(word, "-") || strings.Contains(word, "=") {
		return false
	}
	name := strings.TrimLeft(word, "-")
	return name != "" && *check != nil && (*check)(name)
}

// commandEnd is the end of the last word of s[:limit] that belongs to a
// command's arguments (a flag, the value word of a flag that takes one, a
// quoted value or a placeholder, and "--" with the quoted value or placeholder
// after it; a lone "-" is prose), or limit when it holds none. Words are cut at
// white space outside the quotes of mask.
func commandEnd(s string, mask []bool, limit int) int {
	end := limit
	found, wantsValue, afterDashes := false, false, false
	for i := 0; i < limit; {
		if isWordEnd(s, mask, i) {
			i++
			continue
		}
		start := i
		for i < limit && !isWordEnd(s, mask, i) {
			i++
		}
		stop := i
		for stop > start && strings.IndexByte(",.:?!", s[stop-1]) >= 0 {
			stop--
		}
		if stop == start {
			continue
		}
		word := s[start:stop]
		switch {
		case afterDashes:
			afterDashes = false
			if strings.IndexByte("'\"<", word[0]) >= 0 {
				end, found = stop, true
			}
		case word == "--":
			afterDashes = true
		case wantsValue:
			end, found, wantsValue = stop, true, false
		case word == "-":
			// the dash of an aside, not a flag
		case strings.ContainsRune("'\"-<", rune(word[0])) || strings.ContainsRune("'\">", rune(word[len(word)-1])):
			end, found, wantsValue = stop, true, takesAValueWord(word)
		}
	}
	if !found {
		return limit
	}
	return end
}

// serverEntryCommands are the config commands that take the name of a server
// entry as their argument. A remedy of one with a name never gets the run's
// --profile: it names its entry itself and the command never reads a profile.
// Its builders open it with Rancher; the expansion finds it by its words.
var serverEntryCommands = map[CommandWord]bool{
	"config add-server": true, "config update-server": true, "config delete-server": true,
}

// openEntryNameRemediesAsOwn is s with every remedy that opens with Rancher
// and is one of serverEntryCommands with a name opened with
// RancherOwnProfile. The name is the first word after the command when it
// does not start with a dash, or the word after "--" in the clause when the
// flags come first.
func openEntryNameRemediesAsOwn(s string) string {
	pieces, openers := SplitRemedies(s)
	if !slices.Contains(openers, Rancher) {
		return s
	}
	var b strings.Builder
	for k, piece := range pieces {
		b.WriteString(piece)
		if k == len(openers) {
			break
		}
		opener := openers[k]
		if opener == Rancher && namesAServerEntry(pieces[k+1]) {
			opener = RancherOwnProfile
		}
		b.WriteString(opener)
	}
	return b.String()
}

// namesAServerEntry reports whether the text that follows the word rancher of
// a remedy starts a command of serverEntryCommands that has a name.
func namesAServerEntry(after string) bool {
	rest, ok := strings.CutPrefix(after, " ")
	if !ok {
		return false
	}
	for command := range serverEntryCommands {
		args, found := strings.CutPrefix(rest, string(command)+" ")
		if !found {
			continue
		}
		mask := quotedMask(args)
		clause := args[:commandEnd(args, mask, clauseEnd(args, mask))]
		word, _, _ := strings.Cut(clause, " ")
		return word != "" && !strings.HasPrefix(word, "-") || slices.Contains(unquotedWords(clause, mask), "--")
	}
	return false
}

// unquotedWords is the words of s, cut at the white space outside the quotes
// of mask.
func unquotedWords(s string, mask []bool) []string {
	var words []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || isWordEnd(s, mask, i) {
			if i > start {
				words = append(words, s[start:i])
			}
			start = i + 1
		}
	}
	return words
}

// DirectoryFreeCommands are the top-level commands that read no config
// directory, so a remedy naming one carries no --config: the manifest, the
// completion scripts and the skill installer. (rancher --version is a flag
// and a command path followed by --help reads no directory either; the
// closed set DirectoryFree accepts is these, those two forms and --help
// alone.)
var DirectoryFreeCommands = map[string]bool{"schema": true, "completion": true, "skill": true}

// directoryFreeHelpRE matches a command path followed by --help.
var directoryFreeHelpRE = regexp.MustCompile(`^[a-z][a-z0-9-]*( [a-z][a-z0-9-]*)* --help$`)

// DirectoryFree is the command "rancher " + rest for a command that reads
// no config directory, so it is written without the remedy marker and
// prints the same under every invocation. rest is --help alone, a command
// path followed by " --help", --version alone, or one of
// DirectoryFreeCommands followed by nothing or a space and its arguments.
// It panics for anything else: the check is on syntax only, and a command
// path comes from the command tree, so a panic is a defect in the caller.
func DirectoryFree(rest string) string {
	if rest == "--help" || rest == "--version" || directoryFreeHelpRE.MatchString(rest) {
		return "rancher " + rest
	}
	word, _, _ := strings.Cut(rest, " ")
	if DirectoryFreeCommands[word] {
		return "rancher " + rest
	}
	panic(fmt.Sprintf("clierr.DirectoryFree: %q is not a command that reads no config directory", rest))
}

// HasRemedy reports whether s holds a remedy command.
func HasRemedy(s string) bool {
	return strings.Contains(s, Rancher) || strings.Contains(s, RancherOwnProfile)
}

// MarkRemedy is cmd, a command built as "rancher <rest>" by code whose
// output also reaches result data, written as a remedy command. Anything
// else is returned as it is.
func MarkRemedy(cmd string) string {
	rest, ok := strings.CutPrefix(cmd, "rancher ")
	if !ok {
		return cmd
	}
	for name := range profileNameCommands {
		if after, found := strings.CutPrefix(rest, string(name)+" "); found {
			word, _, _ := strings.Cut(after, " ")
			if word != "" && (!strings.HasPrefix(word, "-") || word == "--" || word == "--all" || word == "--clear") {
				return ProfileMarker + cmd
			}
		}
	}
	return RemedyMarker + cmd
}

// RemedyText is a details payload whose text can hold remedy commands; the
// renderer maps each of its strings through the invocation's expansion.
type RemedyText interface {
	MapText(f func(string) string) TextDetails
}

// RemedyCommands is a details payload with fields that hold a command and
// nothing else, which a renderer that can offer no command empties.
type RemedyCommands interface {
	MapCommands(f func(string) string) TextDetails
}

// MapText returns e with f applied to its message, hint, warnings and, for
// a details payload that implements RemedyText, its details. e itself is
// returned when none of them holds a marker, so the common error pays one
// scan. The copy keeps e's code, cause, retryability and candidates.
func (e *Error) MapText(f func(string) string) *Error {
	if !e.holdsMarker() {
		return e
	}
	c := *e
	c.Message = f(e.Message)
	c.Hint = f(e.Hint)
	c.warnings = make([]string, len(e.warnings))
	for i, w := range e.warnings {
		c.warnings[i] = f(w)
	}
	if rt, ok := e.Details.(RemedyText); ok {
		c.Details = rt.MapText(f)
	}
	return &c
}

// holdsMarker reports whether any text MapText maps holds a marker.
func (e *Error) holdsMarker() bool {
	if holdsAMarker(e.Message) || holdsAMarker(e.Hint) {
		return true
	}
	if slices.ContainsFunc(e.warnings, holdsAMarker) {
		return true
	}
	if rt, ok := e.Details.(RemedyText); ok {
		held := false
		rt.MapText(func(s string) string {
			held = held || holdsAMarker(s)
			return s
		})
		return held
	}
	return false
}

// SplitRemedies cuts s at every remedy opener (Rancher and RancherOwnProfile)
// and returns the pieces between them and the openers found, in order:
// len(openers) is len(pieces)-1, and joining the pieces with the openers
// between them gives s back.
func SplitRemedies(s string) (pieces, openers []string) {
	for {
		i, j := strings.Index(s, Rancher), strings.Index(s, RancherOwnProfile)
		at, opener := i, Rancher
		if i < 0 || (j >= 0 && j < i) {
			at, opener = j, RancherOwnProfile
		}
		if at < 0 {
			return append(pieces, s), openers
		}
		pieces = append(pieces, s[:at])
		openers = append(openers, opener)
		s = s[at+len(opener):]
	}
}

// RemedyOpenersToWord is s with every remedy opener replaced by the word
// rancher.
func RemedyOpenersToWord(s string) string {
	s = strings.ReplaceAll(s, Rancher, "rancher")
	return strings.ReplaceAll(s, RancherOwnProfile, "rancher")
}

// holdsAMarker reports whether s has either remedy marker.
func holdsAMarker(s string) bool {
	return strings.Contains(s, RemedyMarker) || strings.Contains(s, ProfileMarker)
}

// MapCommands maps the payload's two command fields, the recovery
// commands, and the command fields of the primary's own details when they
// implement RemedyCommands.
func (d LoginFailureDetails) MapCommands(f func(string) string) TextDetails {
	if rc, ok := d.Primary.Details.(RemedyCommands); ok {
		d.Primary.Details = rc.MapCommands(f)
	}
	if d.CredentialRecovery != nil {
		cr := *d.CredentialRecovery
		cr.Command = f(cr.Command)
		d.CredentialRecovery = &cr
	}
	if d.ConfigRecovery != nil {
		cr := *d.ConfigRecovery
		cr.Command = f(cr.Command)
		d.ConfigRecovery = &cr
	}
	return d
}

// MapText maps every string of the payload that can carry a command: the
// primary failure's message and hint, the primary's own details when they
// implement RemedyText, the two recovery commands and the recovery text.
func (d LoginFailureDetails) MapText(f func(string) string) TextDetails {
	d.Primary.Message = f(d.Primary.Message)
	d.Primary.Hint = f(d.Primary.Hint)
	if rt, ok := d.Primary.Details.(RemedyText); ok {
		d.Primary.Details = rt.MapText(f)
	}
	if d.CredentialRecovery != nil {
		cr := *d.CredentialRecovery
		cr.Command = f(cr.Command)
		d.CredentialRecovery = &cr
	}
	if d.ConfigRecovery != nil {
		cr := *d.ConfigRecovery
		cr.Command = f(cr.Command)
		d.ConfigRecovery = &cr
	}
	d.Recovery = f(d.Recovery)
	return d
}
