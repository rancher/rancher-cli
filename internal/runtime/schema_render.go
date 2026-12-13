package runtime

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/rancher/rancher-cli/internal/runtime/safety"
)

// renderCommandCard builds the operator-facing card for one command:
// usage line with args, the command-declared flags, the contract line, the
// gate line, Desc as body, examples, and a footer of the global
// exit-code strip plus one pointer line to the global flags. Per-command
// error codes are deliberately absent - no per-command source of truth
// exists yet. Rendered via Result.Text under default/table only;
// the structured formats keep serving Result.Data.
func renderCommandCard(m Manifest, c SchemaCommand) string {
	var b strings.Builder
	b.WriteString("rancher " + c.Name + argSummary(c.Args) + "\n")
	if c.Usage != "" {
		b.WriteString("  " + c.Usage + "\n")
	}
	b.WriteString(readOnlyLine(m))
	if c.Prime {
		b.WriteString(PrimeSentence + "\n")
	}
	if len(c.Flags) > 0 {
		b.WriteString("\nflags:\n")
		for _, f := range c.Flags {
			b.WriteString("  " + flagLine(f) + "\n")
		}
	}
	b.WriteString("\n" + contractLine(c) + "\n")
	b.WriteString(gateLine(c.CommandType, c.Destructive, c.Stability) + "\n")
	if c.Desc != "" {
		b.WriteString("\n" + strings.TrimRight(c.Desc, "\n") + "\n")
	}
	if len(c.Examples) > 0 {
		b.WriteString("\nexamples:\n")
		for _, e := range c.Examples {
			b.WriteString("  " + e + "\n")
		}
	}
	b.WriteString("\n" + exitCodeStrip(m.ExitCodes) + "\n")
	b.WriteString("global flags: to see them, run: " + commonViewCmd + "\n")
	return b.String()
}

// argSummary renders the positional args for the usage line: <name> when
// required, [name] otherwise; an enum lists its values in place of the name;
// a repeating argument is [name...] or <name...>.
func argSummary(args []ArgSpec) string {
	var b strings.Builder
	for _, a := range args {
		token := a.Name
		if len(a.Enum) > 0 {
			token = strings.Join(a.Enum, "|")
		}
		if a.Type == "stringSlice" {
			token += "..."
		}
		if a.Required {
			b.WriteString(" <" + token + ">")
		} else {
			b.WriteString(" [" + token + "]")
		}
	}
	return b.String()
}

// flagLine renders one command-declared flag: name with short aliases, the
// type (an enum lists its values), required marker, description, and any
// backing env vars.
func flagLine(f ArgSpec) string {
	var name strings.Builder
	name.WriteString("--" + f.Name)
	for _, a := range f.Aliases {
		name.WriteString("/-" + a)
	}
	typ := f.Type
	if len(f.Enum) > 0 {
		typ = strings.Join(f.Enum, "|")
	}
	line := name.String() + " " + typ
	if f.Required {
		line += " (required)"
	}
	if f.Desc != "" {
		line += "  " + f.Desc
	}
	if len(f.Env) > 0 {
		line += "  [env: " + strings.Join(f.Env, ", ") + "]"
	}
	return line
}

// contractLine renders the command's contract facts in this order -
// commandType · contract · stability · destructive · server · auth - omitting
// segments with no value (contract/stability unresolved, destructive unset,
// server access none, auth false).
func contractLine(c SchemaCommand) string {
	parts := []string{string(c.CommandType)}
	if c.Contract != "" {
		parts = append(parts, c.Contract)
	}
	if c.Stability != "" {
		parts = append(parts, c.Stability)
	}
	if c.Destructive != "" {
		parts = append(parts, "destructive="+c.Destructive)
	}
	if c.ServerAccess == ServerAccessRead || c.ServerAccess == ServerAccessWrite {
		parts = append(parts, "server="+string(c.ServerAccess))
	}
	if c.Auth {
		parts = append(parts, "auth")
	}
	return "contract: " + strings.Join(parts, " · ")
}

// gateLine is a total function of (commandType, destructive, stability);
// the wordings are contract, asserted verbatim by TestSchemaGateLineMatrix.
// A mutating destructive value other than "true"/"dependsOnInput" (including
// unset) carries no destructive gate; a non-mutating commandType other than
// Local reads as read-only, matching the pipeline (only Mutating is gated).
// Gates is gateLine's structured twin: the flags a command unconditionally
// requires before executing a mutation, as a list the manifest can carry
// per command. A destructive "dependsOnInput" command is not represented
// here beyond --apply - the destructive field signals the conditional
// --yes. Nil for read-only and local commands.
func Gates(ct CommandType, destructive, stability string) []string {
	if ct != Mutating {
		return nil
	}
	return safety.RequiredGates(destructive == "true", safety.Stability(stability))
}

func gateLine(ct CommandType, destructive, stability string) string {
	switch ct {
	case Local:
		return "gates: none (local command)"
	case Mutating:
		// The flag set comes from Gates - the single source shared with the
		// manifest's gates field - and only the dependsOnInput prose (a
		// conditional --yes the structured list deliberately omits) is
		// layered on here, right after --apply.
		gates := Gates(ct, destructive, stability)
		var g strings.Builder
		g.WriteString("gates: " + gates[0])
		if destructive == "dependsOnInput" {
			g.WriteString("; --yes when the input is destructive (see description)")
		}
		for _, f := range gates[1:] {
			g.WriteString(" " + f)
		}
		return g.String()
	default:
		return "gates: none (read-only)"
	}
}

// renderGroupCard builds the operator-facing card for one command group:
// the group name, its desc (when set), bespoke member commands as individual
// name - usage lines, and generated per-kind commands collapsed to one summary
// line (reusing generatedCommandNames/countGenerated via groupView.generatedCount
// so the collapse is consistent with the TOC). Rendered via Result.Text under
// default/table only; the structured formats keep serving Result.Data.
func renderGroupCard(m Manifest, gv groupView) string {
	g := gv.group
	var b strings.Builder
	header := "command group: " + g.Name
	if gv.prime {
		header += " " + PrimeMarker
	}
	b.WriteString(header + "\n")
	b.WriteString(readOnlyLine(m))
	if g.Desc != "" {
		b.WriteString(g.Desc + "\n")
	}
	hasContent := len(gv.bespoke) > 0 || gv.generatedCount > 0
	if hasContent {
		b.WriteString("\ncommands:\n")
		for _, c := range gv.bespoke {
			b.WriteString("  " + tocLine(c) + "\n")
		}
		if gv.generatedCount > 0 {
			fmt.Fprintf(&b, "  %s - one command for each of %d kinds; to see one kind, run: rancher schema <kind>\n",
				gv.generatedPattern, gv.generatedCount)
		}
	}
	return b.String()
}

// renderKindCard builds the operator-facing card for one kind:
// identity (canonical name, key, aliases), the GVR, scope, the namespace
// policy with the routing flags a named op needs, wait default, properties
// (sensitive, completable), and the effective verb table from the manifest's
// kind data. Rendered via Result.Text under default/table only; the
// structured formats keep serving Result.Data.
func renderKindCard(m Manifest, k SchemaKind) string {
	var b strings.Builder
	b.WriteString("kind: " + k.Name + "\n")
	b.WriteString(readOnlyLine(m))
	b.WriteString("key: " + k.Key + "\n")
	if len(k.Aliases) > 0 {
		b.WriteString("aliases: " + strings.Join(k.Aliases, ", ") + "\n")
	}
	if k.Group != "" {
		b.WriteString("group: " + k.Group + "\n")
	}
	if k.Version != "" {
		b.WriteString("version: " + k.Version + "\n")
	}
	b.WriteString("resource: " + k.Resource + "\n")
	b.WriteString("scope: " + k.Scope + "\n")
	b.WriteString(kindNamespaceLine(k) + "\n")
	if k.WaitDefault != "" {
		b.WriteString("wait: --wait or --timeout without --for waits for " + k.WaitDefault + "\n")
	}
	var traits []string
	if k.Sensitive {
		traits = append(traits, "sensitive")
	}
	if k.Completable {
		traits = append(traits, "completable")
	}
	if k.Prime {
		traits = append(traits, "prime")
	}
	if len(traits) > 0 {
		b.WriteString("properties: " + strings.Join(traits, " · ") + "\n")
	}
	b.WriteString("\nverbs:\n")
	for _, verb := range []string{"create", "get", "patch", "delete"} {
		if vs, ok := k.Verbs[verb]; ok {
			b.WriteString("  " + verbLine(verb, vs) + "\n")
		}
	}
	return b.String()
}

// kindNamespaceLine renders the kind's namespace policy plus the routing
// flags a named op needs - the card counterpart of the kinds package's
// NamespacePolicy semantics, computed from manifest strings only.
func kindNamespaceLine(k SchemaKind) string {
	switch k.NamespacePolicy {
	case "none":
		if k.Scope == "downstream" {
			return "namespace: none (cluster-scoped); commands that take an object name need --cluster"
		}
		return "namespace: none (cluster-scoped)"
	case "cluster":
		return "namespace: cluster (the namespace is a cluster id); commands that take an object name need --cluster"
	case "workspace":
		return "namespace: Fleet workspace; commands that take an object name accept --namespace (default " + k.DefaultNamespace + ")"
	case "plain":
		if k.Scope == "downstream" {
			return "namespace: the object's namespace; commands that take an object name need --namespace and --cluster"
		}
		return "namespace: the object's namespace; commands that take an object name need --namespace"
	default:
		return "namespace: " + k.NamespacePolicy
	}
}

// verbLine renders one verb of the kind card's verb table in one of these
// forms: `available (contract · stability)`, followed by ` - <note>` when the
// entry has a note (the create entry says how to create an object of the
// kind) | `refused - <note>` | `not available - <reason>` | `not available`.
// The degenerate shapes (available without a binding, refused without a note)
// drop the empty segment rather than rendering stray punctuation.
func verbLine(verb string, vs VerbState) string {
	switch vs.State {
	case VerbAvailable:
		var meta []string
		if vs.Contract != "" {
			meta = append(meta, vs.Contract)
		}
		if vs.Stability != "" {
			meta = append(meta, vs.Stability)
		}
		line := verb + ": available"
		if len(meta) > 0 {
			line += " (" + strings.Join(meta, " · ") + ")"
		}
		if vs.Note != "" {
			line += " - " + vs.Note
		}
		return line
	case VerbRefused:
		if vs.Note != "" {
			return verb + ": refused - " + vs.Note
		}
		return verb + ": refused"
	default:
		if vs.Note != "" {
			return verb + ": not available - " + vs.Note
		}
		return verb + ": not available"
	}
}

// readOnlyLine renders the session's read-only banner for the TOC text
// views - both of them, so tocView's unconditional readOnly fields mirror
// text on the bare and filtered paths alike.
func readOnlyLine(m Manifest) string {
	if !m.ReadOnly {
		return ""
	}
	return "read-only (" + strings.Join(m.ReadOnlySources, ", ") + ")\n"
}

// commandCountText renders a group's command count for the bare TOC text,
// with the pronoun the pointer sentence after it uses.
func commandCountText(n int) (count, pronoun string) {
	if n == 1 {
		return "1 command", "it"
	}
	return fmt.Sprintf("%d commands", n), "them"
}

// renderTOCText builds the bare-schema TOC text. withManifestLine controls
// whether the "full manifest: rancher schema --all -o json" footer line is
// appended; the bare path includes it, the --all path omits it (the footer
// would be self-referential when --all is already active).
func renderTOCText(m Manifest, withManifestLine bool) string {
	generated := generatedCommandNames(m.Kinds)
	byName := commandIndex(m.Commands)
	genCount := countGenerated(m.Commands, generated)
	var b strings.Builder
	fmt.Fprintf(&b, "rancher %s - %d commands · %d kinds\n", m.CLIVersion, len(m.Commands), len(m.Kinds))
	b.WriteString(readOnlyLine(m))
	blockDone := false
	for _, g := range m.Groups {
		bespoke, pGenCount := partitionGroup(g, byName, generated)
		// Render the global generated vocabulary block at the first group that
		// contains generated commands (one collapsed line for all of them).
		if pGenCount > 0 && !blockDone {
			blockDone = true
			fmt.Fprintf(&b, "\nget/patch/delete <kind> - %d commands for %d kinds\n",
				genCount, len(m.Kinds))
			b.WriteString("  to see one kind, run: rancher schema <kind>\n")
		}
		hasContent := len(bespoke) > 0 || pGenCount > 0
		if !hasContent {
			continue
		}
		b.WriteString("\n")
		if g.Name != "" {
			label := g.Name + ":"
			if groupAllPrime(g, byName) {
				label += " " + PrimeMarker
			}
			b.WriteString(label + "\n")
		}
		if g.Name != "" {
			if g.Desc != "" {
				b.WriteString("  " + g.Desc + "\n")
			}
			count, pronoun := commandCountText(len(g.Commands))
			fmt.Fprintf(&b, "  %s; to see %s, run: rancher schema %s\n", count, pronoun, g.Name)
			continue
		}
		for _, c := range bespoke {
			b.WriteString(tocLine(c) + "\n")
		}
	}
	b.WriteString("\n" + exitCodeStrip(m.ExitCodes) + "\n")
	if withManifestLine {
		b.WriteString("to see error codes, global flags and environment variables, run: " + commonViewCmd + "\n")
		b.WriteString("full manifest: rancher schema --all -o json\n")
	}
	return b.String()
}

// renderCommonText builds the --common text: the six manifest parts that no
// command, kind or group card carries, each under its own heading, with its
// entries below it.
func renderCommonText(m Manifest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "rancher %s - error codes, global flags, environment variables, telemetry, experiments and the shells that completion supports\n", m.CLIVersion)
	b.WriteString(readOnlyLine(m))
	b.WriteString("\nerror codes:\n")
	for _, c := range m.ErrorCodes {
		fmt.Fprintf(&b, "  %s (exit %d): %s\n", c.Code, c.Exit, c.Desc)
	}
	b.WriteString("\nglobal flags:\n")
	for _, f := range m.GlobalFlags {
		typ := f.Type
		if len(f.Enum) > 0 {
			typ = strings.Join(f.Enum, "|")
		}
		line := "  " + f.Name + " " + typ + "  [applies to: " + f.AppliesTo + "]"
		if f.Desc != "" {
			line += "  " + f.Desc
		}
		if len(f.Env) > 0 {
			line += "  [env: " + strings.Join(f.Env, ", ") + "]"
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\nenvironment variables:\n")
	for _, e := range m.EnvVars {
		line := "  " + e.Name
		if e.Flag != "" {
			line += " (flag: " + e.Flag + ")"
		}
		if e.Desc != "" {
			line += ": " + e.Desc
		}
		b.WriteString(line + "\n")
	}
	fmt.Fprintf(&b, "\ntelemetry (usage contract %s): what decides whether usage recording is on, checked in this order:\n", m.Telemetry.ContractVersion)
	for _, c := range m.Telemetry.Controls {
		fmt.Fprintf(&b, "  %s: %s\n", c.Name, c.Desc)
	}
	b.WriteString("\nexperiments:\n")
	for _, e := range m.Experiments {
		b.WriteString("  " + e.Name + ": " + e.Desc + "\n")
		b.WriteString("    value: " + e.ValueForm + "\n")
		if e.DevOnly {
			b.WriteString("    development builds only\n")
		}
	}
	b.WriteString("\nshells that completion supports: " + strings.Join(m.ShellCompletion, ", ") + "\n")
	return b.String()
}

// renderTOC builds the bare-`schema` table of contents: a header of
// CLI version plus derived counts, the manifest's ordered sections (a named
// group as its label, desc and command count; a group with no name as one
// line per command), the generated get/patch/delete commands
// collapsed into ONE kind-vocabulary block at the position of the first
// generated command's group, and a footer of the exit-code strip plus the
// `-o json` pointer. Rendered via Result.Text under default/table only.
func renderTOC(m Manifest) string { return renderTOCText(m, true) }

// renderFilteredTOC builds the filter/search result view:
// a match-count header naming the active filters, every retained command as
// its own line in pruned-section order (no vocabulary collapse - the matches
// ARE the content), a search's matching fragment where the match is not
// already visible in the line, and the `-o json` pointer. Zero hits render
// the no-matches message alone; the caller returns success either way.
// primeGroups names the groups whose every member is Prime in the FULL
// manifest (allPrimeGroups); m here is already filtered, and a filtered
// subset must never decide a label's marker - a mixed group whose only
// surviving member is Prime stays a plain label.
func renderFilteredTOC(m Manifest, f schemaFilters, primeGroups map[string]bool) string {
	filters := strings.Join(f.describe(), " ")
	if len(m.Commands) == 0 {
		return "no commands match " + filters + "\n" + readOnlyLine(m)
	}
	byName := commandIndex(m.Commands)
	var b strings.Builder
	if len(m.Commands) == 1 {
		fmt.Fprintf(&b, "1 command matches %s\n", filters)
	} else {
		fmt.Fprintf(&b, "%d commands match %s\n", len(m.Commands), filters)
	}
	b.WriteString(readOnlyLine(m))
	for _, g := range m.Groups {
		b.WriteString("\n")
		indent := ""
		if g.Name != "" {
			label := g.Name + ":"
			if primeGroups[g.Name] {
				label += " " + PrimeMarker
			}
			b.WriteString(label + "\n")
			indent = "  "
		}
		for _, name := range g.Commands {
			line := tocLine(byName[name])
			if f.search != "" {
				if frag := searchFragment(byName[name], f.search); frag != "" {
					line += "  [" + frag + "]"
				}
			}
			b.WriteString(indent + line + "\n")
		}
	}
	b.WriteString("\nto see error codes, global flags and environment variables, run: " + commonViewCmd + "\n")
	b.WriteString("full manifest: rancher schema --all -o json\n")
	return b.String()
}

// tocLine renders one TOC entry: `name - usage`, or the bare name when the
// command carries no usage line. A Prime requirement inserts a "[Prime]"
// marker right after the usage separator, as the first word of the usage
// column - `name - [Prime]` when the command carries no usage line either.
// The bare and filtered TOCs, and the group card, all render through this
// one function, so the marker cannot appear in one and not the others.
func tocLine(c SchemaCommand) string {
	switch {
	case c.Usage == "" && c.Prime:
		return c.Name + " - " + PrimeMarker
	case c.Usage == "":
		return c.Name
	case c.Prime:
		return c.Name + " - " + PrimeMarker + " " + c.Usage
	default:
		return c.Name + " - " + c.Usage
	}
}

// allPrimeGroups returns the names of every group in m whose every member is
// Prime, judged on m's full command index. Callers rendering a filtered view
// compute it from the unfiltered manifest and pass it down.
func allPrimeGroups(m Manifest) map[string]bool {
	byName := commandIndex(m.Commands)
	out := map[string]bool{}
	for _, g := range m.Groups {
		if g.Name != "" && groupAllPrime(g, byName) {
			out[g.Name] = true
		}
	}
	return out
}

// groupAllPrime reports whether every command named in g.Commands is Prime,
// checked against the full manifest command index (bespoke and generated
// members alike) - a group can never be marked Prime by omitting a member,
// and an empty or wholly-unknown group is never Prime.
func groupAllPrime(g SchemaGroup, byName map[string]SchemaCommand) bool {
	if len(g.Commands) == 0 {
		return false
	}
	for _, name := range g.Commands {
		if !byName[name].Prime {
			return false
		}
	}
	return true
}

// countGenerated counts how many commands in cmds appear in the generated
// set. Used by both renderTOCText's collapsed-line N and tocView.toc()'s
// GeneratedCommandCount - shared computation, same number.
func countGenerated(cmds []SchemaCommand, generated map[string]bool) int {
	n := 0
	for _, c := range cmds {
		if generated[c.Name] {
			n++
		}
	}
	return n
}

// generatedCommandNames derives the generated command set from the kind
// vocabulary (available and refused verbs are registered
// commands, absent verbs are not) - never from name-shape guessing. A create
// verb of a kind is skipped in either state: it describes `create resource`
// (a refusal of a manifest of the kind, or the warning its preview carries),
// not a registered command, and a dedicated command such as create token can
// share its name.
func generatedCommandNames(ks []SchemaKind) map[string]bool {
	out := map[string]bool{}
	for _, k := range ks {
		for verb, vs := range k.Verbs {
			if verb == "create" {
				continue
			}
			if vs.State == VerbAvailable || vs.State == VerbRefused {
				out[verb+" "+k.Name] = true
			}
		}
	}
	return out
}

// commandIndex maps command names to their manifest entries for the TOC's
// section walk (Groups carry names; lines need usage text).
func commandIndex(cmds []SchemaCommand) map[string]SchemaCommand {
	out := make(map[string]SchemaCommand, len(cmds))
	for _, c := range cmds {
		out[c.Name] = c
	}
	return out
}

// searchFragment shows WHERE a search term matched when the TOC line itself
// does not: "" for a name or usage match (already visible), the full
// alias form for an alias match, or an ellipsed fragment of the desc around
// the match. The term is matched case-insensitively, mirroring searchMatches.
func searchFragment(c SchemaCommand, term string) string {
	q := strings.ToLower(term)
	if strings.Contains(strings.ToLower(c.Name), q) ||
		strings.Contains(strings.ToLower(c.Usage), q) {
		return ""
	}
	verb, _, verbed := strings.Cut(c.Name, " ")
	for _, a := range c.Aliases {
		full := a
		if verbed {
			full = verb + " " + a
		}
		if strings.Contains(strings.ToLower(full), q) {
			return "alias: " + full
		}
	}
	if i := strings.Index(strings.ToLower(c.Desc), q); i >= 0 && i+len(term) <= len(c.Desc) {
		return "description: " + fragmentAround(c.Desc, i, len(term))
	}
	return ""
}

// fragmentContext is how many bytes of surrounding desc a search fragment
// keeps on each side of the match before clipping with ellipses.
const fragmentContext = 20

// fragmentAround clips s to a window around the match at byte offset idx of
// length n, expanding the cut points to rune boundaries and marking clipped
// ends with ellipses.
func fragmentAround(s string, idx, n int) string {
	start := max(idx-fragmentContext, 0)
	end := min(idx+n+fragmentContext, len(s))
	for start > 0 && !utf8.RuneStart(s[start]) {
		start--
	}
	for end < len(s) && !utf8.RuneStart(s[end]) {
		end++
	}
	frag := s[start:end]
	if start > 0 {
		frag = "…" + frag
	}
	if end < len(s) {
		frag += "…"
	}
	return frag
}

// exitCodeStrip renders the global code→exit map as one footer line, ordered
// by exit status then code name so the strip is deterministic.
func exitCodeStrip(exits map[string]int) string {
	codes := make([]string, 0, len(exits))
	for code := range exits {
		codes = append(codes, code)
	}
	sort.Slice(codes, func(i, j int) bool {
		if exits[codes[i]] != exits[codes[j]] {
			return exits[codes[i]] < exits[codes[j]]
		}
		return codes[i] < codes[j]
	})
	parts := make([]string, len(codes))
	for i, code := range codes {
		parts[i] = fmt.Sprintf("%s=%d", code, exits[code])
	}
	return "exit codes: " + strings.Join(parts, " · ")
}
