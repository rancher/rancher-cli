package cli

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine/access"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/projects"
	"github.com/rancher/rancher-cli/internal/engine/steve"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
)

// universalShellCompleteFunc returns the Complete function that
// dispatches TAB completions in order: (1) arg-tail site parse, (2) enum
// static, (3) config-local (ShellCompleter delegation), (4) live (gated on
// completion.network). Installed on EVERY adapted leaf. lc is the
// command's own live source owner, nil for a command without one.
func universalShellCompleteFunc(d runtime.Descriptor, sc runtime.ShellCompleter, lc completion.Completer) func(context.Context, *Command, *Input) {
	return func(ctx context.Context, c *Command, _ *Input) {
		// Strip command routing tokens from rawArgv using the invoked
		// command's lineage depth - NOT the canonical descriptor name string.
		// This handles leading global flags (--output json get pod) and alias
		// invocations (inspect po → depth 2) correctly.
		tail := stripRoutingPrefixByCmd(rawArgv, c)
		// A flag the command does not accept, or more positional arguments
		// than it declares (with no limit past a repeating last argument),
		// makes the line one it rejects: offer nothing, and make no request
		// for it. A current word holding a flag that may
		// be given once with "=" is one more instance of that flag, so the
		// check reads it with the words before it.
		var site CompletionSite
		if delimiter := doubleDashAt(tail, levelFlags(c)); delimiter >= 0 {
			// After a "--" the typed flags all precede it: the sources read the
			// flags from that part alone, and the words after it only count as
			// arguments.
			site = doubleDashSite(tail, delimiter, levelFlags(c))
			tail = tail[:delimiter]
		} else {
			site = ParseArgTail(tail, rawCurrentWord, d, globalArgSpecs)
		}
		checked := rawArgv
		if _, once := onceFlagNames(c)[site.FlagName]; once && site.Kind == SiteFlagValue && site.EqualsForm {
			checked = append(slices.Clone(rawArgv), rawCurrentWord)
		}
		if lineRejected(c, checked, runtime.MaxArgs(d.Args)) {
			return
		}

		if site.Kind == SiteNameLike {
			// rawCurrentWord holds the real current word (stripped from argv by
			// CaptureArgv).
			w := c.Root().Writer
			for _, cand := range withoutGivenOnceFlags(nameLikeCandidates(c, rawCurrentWord), c, rawArgv) {
				if candidateToken(cand) == "--"+runtime.FlagProject {
					// The global flag: offered by a command that takes it,
					// with what it does there, and by no other.
					desc, takes := commandProject(c)
					if !takes {
						continue
					}
					cand = formatCandidate(candidateToken(cand), desc)
				}
				_, _ = fmt.Fprintln(w, cand)
			}
			return
		}

		// The sources read a sibling flag by its long spelling, so every
		// alias and single-dash form the command defines is spelled long
		// before they see the words.
		tail = longFlagSpellings(tail, slices.Concat(d.Flags, globalArgSpecs))
		candidates := completeSite(ctx, site, d, sc, lc, tail)
		w := c.Root().Writer
		for _, cand := range candidates {
			_, _ = fmt.Fprintln(w, cand)
		}
	}
}

// completeSite returns the candidates for one completion site of d. Every
// position of a repeating last argument completes as that argument: the layers
// and the sources see the argument's declared index. A line that already has
// an empty value for the argument gets nothing (the command refuses an empty
// value among several), and a candidate that a value already on the line gives
// is not offered again, because the command refuses one object given twice
// (lineRejected refuses a line with the same value twice).
func completeSite(ctx context.Context, site CompletionSite, d runtime.Descriptor, sc runtime.ShellCompleter, lc completion.Completer, tail []string) []string {
	last := len(d.Args) - 1
	if site.Kind != SitePositional || !runtime.RepeatsLastArg(d.Args) || site.Index < last {
		return dispatchSite(ctx, site, d, sc, lc, tail)
	}
	given := runtime.RepeatedArgValues(d.Args, typedPositionals(site, tail, d.Flags))
	if slices.Contains(given, "") {
		return nil
	}
	site.Index = last
	ctx, spellings := withSpellingLog(ctx)
	return withoutTypedNames(dispatchSite(ctx, site, d, sc, lc, tail), given, nameFormsOf(d.Name), spellings)
}

// spellingLogKey is the context key of the spellingLog of one completion.
type spellingLogKey struct{}

// spellingLog has, for the completion lines of one site, the other whole
// values that give the same object, which a source returns beside its names
// and the shell never sees.
type spellingLog struct{ byToken map[string][]string }

// withSpellingLog returns ctx with an empty spellingLog that emitResult fills.
func withSpellingLog(ctx context.Context) (context.Context, *spellingLog) {
	log := &spellingLog{byToken: map[string][]string{}}
	return context.WithValue(ctx, spellingLogKey{}, log), log
}

// recordSpellings notes the other values that give the object of the line
// whose token is token, when ctx has a spellingLog.
func recordSpellings(ctx context.Context, token string, spellings []string) {
	if log, ok := ctx.Value(spellingLogKey{}).(*spellingLog); ok && len(spellings) > 0 {
		log.byToken[token] = spellings
	}
}

// nameForms are the spellings, besides its id, by which a get takes one
// object of a kind and that follow a rule instead of a list: a project as
// <cluster id>:<project id>. The other spellings (a cluster's display name, a
// cloud credential's) come from the source, as spellings.
type nameForms struct {
	qualifiedID bool
}

// nameFormsOf is the nameForms of the get command called command; a kind
// that takes no other spelling by rule has none.
func nameFormsOf(command string) nameForms {
	name, _ := strings.CutPrefix(command, "get ")
	k, ok := kinds.Lookup(name)
	if !ok {
		return nameForms{}
	}
	return nameForms{qualifiedID: k.Key == "project"}
}

// withoutTypedNames drops the completion lines in cands whose object a value
// in given already names. spellings has the other whole values the source gave
// for each line.
func withoutTypedNames(cands, given []string, forms nameForms, spellings *spellingLog) []string {
	return slices.DeleteFunc(cands, func(cand string) bool {
		others := spellings.byToken[candidateToken(cand)]
		return slices.ContainsFunc(given, func(typed string) bool { return candidateAlreadyTyped(typed, cand, forms, others) })
	})
}

// candidateAlreadyTyped reports whether the typed value is an id or another
// spelling of the object of the completion line cand ("id" or
// "id:description"). The other spellings are the whole values in others, which
// the source gave for the line, and the form forms says the get takes by rule:
// <cluster id>:<project id>. The description the line shows is never compared:
// it can be cut.
func candidateAlreadyTyped(typed, cand string, forms nameForms, others []string) bool {
	token := candidateToken(cand)
	if typed == token || slices.Contains(others, typed) {
		return true
	}
	if forms.qualifiedID {
		_, project, ok := projects.ParseQualifiedID(typed)
		return ok && project == token
	}
	return false
}

// nameLikeCandidates returns completion candidates for SiteNameLike sites,
// using rawCurrentWord and the invoked command's own flags plus the root's
// persistent globals. When currentWord starts with "-", flag-name candidates
// are returned (long-only when currentWord starts with "--"). Otherwise,
// subcommand-name candidates are returned (a leaf with no subcommands emits
// nothing). Format: "token:usage" when usage is non-empty, bare "token"
// otherwise.
func nameLikeCandidates(c *Command, currentWord string) []string {
	if strings.HasPrefix(currentWord, "-") {
		return flagNameCandidates(c, currentWord)
	}
	return subcommandCandidates(c, currentWord)
}

// candidateToken is the token of a "name:usage" or bare "name" completion
// line.
func candidateToken(line string) string {
	token, _, _ := strings.Cut(line, ":")
	return token
}

// flagInstances counts the instances of flag f in tail, in every spelling
// the parser accepts: one or two leading dashes, any name or alias, with
// the value in the next word or after "=".
func flagInstances(tail []string, f runtime.ArgSpec) int {
	n := 0
	for _, tok := range tail {
		if tok == "--" {
			break
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(tok, "-"), "-"), "=")
		if !strings.HasPrefix(tok, "-") || name == "" {
			continue
		}
		if name == f.Name || slices.Contains(f.Aliases, name) {
			n++
		}
	}
	return n
}

// withoutGivenOnceFlags drops the name candidates of every flag with Once that
// c accepts and argv, the command line after the program name, already has
// (before or after the command name). The command refuses a second instance;
// offering the name again would offer a line it rejects. A candidate line is
// "token" or "token:usage".
func withoutGivenOnceFlags(cands []string, c *Command, argv []string) []string {
	once := onceFlagNames(c)
	if len(once) == 0 {
		return cands
	}
	head, typed := scanLine(argv, c)
	given := map[string]bool{}
	for _, w := range slices.Concat(head, typed) {
		if name, ok := once[w.name]; ok && w.kind == flagWord {
			given[name] = true
		}
	}
	if len(given) == 0 {
		return cands
	}
	drop := map[string]bool{}
	for name, flag := range once {
		if given[flag] {
			drop["-"+name], drop["--"+name] = true, true
		}
	}
	var out []string
	for _, cand := range cands {
		if !drop[candidateToken(cand)] {
			out = append(out, cand)
		}
	}
	return out
}

// formatCandidate returns the "name:usage" or bare "name" completion line.
// All three emission paths - printCompletionCandidate, flagNameCandidates,
// and subcommandCandidates - call this so the format lives in one place.
func formatCandidate(name, usage string) string {
	if usage != "" {
		return name + ":" + usage
	}
	return name
}

// flagNameCandidates returns flag-name candidates for a "-" or "--" prefixed
// currentWord, covering ALL names (primary + aliases) of every de-duplicated
// flag on the command and the root's persistent globals.
//
// No flag is hidden: every flag of the command is offered.
func flagNameCandidates(c *Command, currentWord string) []string {
	cur := strings.TrimLeft(currentWord, "-")
	longOnly := strings.HasPrefix(currentWord, "--")

	seen := make(map[string]bool)
	var out []string
	root := c.Root()
	for _, f := range allFlagsDeduped(c) {
		// A global flag is offered only when the command accepts it or, for a
		// command group, when a command under it does. A flag the command
		// defines itself is always offered, whatever its name.
		if slices.Contains(root.Flags, f) && !commandAcceptsGlobalFlag(c, f.Names()[0]) {
			continue
		}
		usage := f.Usage
		for _, name := range f.Names() {
			count := utf8.RuneCountInString(name)
			if longOnly && count == 1 {
				continue // "--" context: omit single-char aliases
			}
			prefix := "--"
			if count == 1 {
				prefix = "-"
			}
			if !strings.HasPrefix(name, cur) || name == cur {
				continue
			}
			token := prefix + name
			// Defensively dedupe emitted tokens: allFlagsDeduped dedupes by
			// primary name, so two flags with different primaries but the same
			// short alias both survive it and would double-emit that alias here.
			if seen[token] {
				continue
			}
			seen[token] = true
			out = append(out, formatCandidate(token, usage))
		}
	}
	return out
}

// subcommandCandidates returns subcommand-name candidates for a non-flag
// currentWord, prefix-filtered by currentWord. A leaf with no subcommands
// returns nil.
func subcommandCandidates(c *Command, currentWord string) []string {
	var out []string
	for _, sub := range c.Commands {
		if !strings.HasPrefix(sub.Name, currentWord) {
			continue
		}
		out = append(out, formatCandidate(sub.Name, sub.Usage))
	}
	return out
}

// allFlagsDeduped returns the merged flags from c and c.Root(), de-duplicating
// by primary name (Names()[0]). Flags from c take precedence over root flags
// with the same primary name. When c is the root itself, only c.Flags is used.
//
// Latent gap: only c and c.Root() are merged - intermediate ancestor commands
// in the lineage are skipped. A flag defined on an intermediate group node
// (not a leaf, not root) resolves at runtime but never appears in completion
// suggestions. No group node in the current tree sets its own Flags, so this
// is latent.
func allFlagsDeduped(c *Command) []*Flag {
	seen := make(map[string]bool)
	var out []*Flag
	addFlag := func(f *Flag) {
		names := f.Names()
		if len(names) == 0 {
			return
		}
		primary := names[0]
		if seen[primary] {
			return
		}
		seen[primary] = true
		out = append(out, f)
	}
	for _, f := range c.Flags {
		addFlag(f)
	}
	if root := c.Root(); root != c {
		for _, f := range root.Flags {
			addFlag(f)
		}
	}
	return out
}

// dispatchSite resolves candidates for the given site through all layers.
// tail is the pre-stripped leaf arg tail computed by the caller; lc is the
// command's live source owner, nil for none.
func dispatchSite(
	ctx context.Context,
	site CompletionSite,
	d runtime.Descriptor,
	sc runtime.ShellCompleter,
	lc completion.Completer,
	tail []string,
) []string {
	if emptyFlagNameSite(site) {
		return nil
	}
	// Layer 1: enum static, for flag values AND positionals. A flag the
	// command's live completer lists in LiveEnumFlags is not answered here: its
	// values depend on what the line names, and only the live layer answers it.
	if site.Kind == SiteFlagValue {
		if !liveEnumFlag(lc, site.FlagName) {
			if cands := enumCandidates(site, d); len(cands) > 0 {
				return cands
			}
		}
		// The --timeout of the access commands, of every delete and of the
		// cluster commands: a static ladder of durations, owned here like
		// an enum (no network, no delegation). Owned even when empty: a
		// delete or a cluster command offers nothing where it refuses
		// --timeout.
		if timeoutLadderSite(site, d) {
			if timeoutRefused(d, tail) {
				return nil
			}
			return resolveStaticEnum(timeoutLadder(d), site)
		}
		// node drain's own options: the time Rancher's drain may run and the
		// seconds each pod gets to stop. Owned like the --timeout candidates above.
		if drainFlagSite(site, d, "drain-timeout") {
			return resolveStaticEnum(drainTimeoutSuggestions, site)
		}
		if drainFlagSite(site, d, "grace-period") {
			return resolveStaticEnum(gracePeriodSuggestions, site)
		}
		// cluster set-upgrade-strategy: how many nodes of a group upgrade at a
		// time. 1, 2 and 3 are accepted for a provisioned and for an imported cluster.
		if strategyConcurrencySite(site, d) {
			return resolveStaticEnum(strategyConcurrencySuggestions, site)
		}
		// create k3k-cluster --storage-request-size: any positive Kubernetes
		// quantity is accepted; the suggestions are fixed.
		if storageRequestSizeSite(site, d) {
			return resolveStaticEnum(storageRequestSizeSuggestions, site)
		}
		// `auth login --credential-store`: the three stores that can be
		// named without knowing anything about the machine. The flag
		// carries no enum, because a typed exec:<name> has to be accepted.
		if credentialStoreSite(site, d) {
			return resolveStaticEnum(credentialStoreSuggestions, site)
		}
		// kubeconfig --exec-command: PATH names for a bare word, nothing
		// for a path, so the shell completes files. Owned even when empty.
		if execCommandSite(site, d) {
			return execCommandCandidates(site)
		}
		// auth get-token --user-id: the owners the entries record, from
		// config.yaml. Owned even when empty.
		if userIDSite(site, d) {
			return userIDCandidates(site, tail)
		}
		// Machine-config `<kind>/` prefixes for create cluster: compiled-in
		// kind-table literals (kinds.MachineConfigGroup rows), not server
		// data - served statically like an enum, before (and regardless of)
		// the network gate. The live layer owns the `<kind>/partial` form.
		if cands := machineConfigPrefixCandidates(site, d); len(cands) > 0 {
			return cands
		}
		// create machine-config's --set keys: compiled-in kind-table field
		// metadata, kind-scoped from the typed tail. OWNERSHIP, not
		// first-match: the site is fully static, so even an empty result
		// terminates the dispatch here - no delegation, no live layer.
		if cands, owned := machineConfigSetKeyCandidates(site, d, tail); owned {
			return cands
		}
		// create project's --container-default-resource-limit keys:
		// compiled-in, and owned like --set.
		if cands, owned := containerLimitKeyCandidates(site, d, tail); owned {
			return cands
		}
	}
	if site.Kind == SitePositional {
		// The command refuses a positional argument past the ones it
		// declares, so no layer offers one.
		if site.Index >= len(d.Args) {
			return nil
		}
		// Ownership, not first-match: an enum-carrying positional is fully
		// static, so even an empty (unmatched-partial) result terminates
		// the dispatch here.
		if cands, owned := positionalEnumCandidates(site, d); owned {
			return cands
		}
		if cands, owned := accessVerbCandidates(site, d, tail); owned {
			return cands
		}
		if cands, owned := schemaRefusedSelectorCandidates(site, d, tail); owned {
			return cands
		}
		if cands, owned := schemaKindCandidates(site, d, tail); owned {
			return cands
		}
	}

	// Layer 2: config-local (ShellCompleter delegation) for positionals.
	if site.Kind == SitePositional && sc != nil {
		view, _ := loadedConfigView()
		cands := sc.CompleteArgs(ctx, view, site.Args)
		if len(cands) > 0 {
			return sanitizeCandidates(cands)
		}
	}

	// Layer 3: live (gated).
	if !completionNetworkEnabled() {
		completionDebugf("live completion off; enable with: %s config set-completion --network=true", clierr.Rancher)
		return nil
	}
	cands := liveCandidates(ctx, site, d, lc, tail)
	completionDebugf("done: %d candidates", len(cands))
	return cands
}

// liveEnumFlags is implemented by a command whose live completer answers the
// values of some enum flags itself, because the values offered depend on the
// objects the line names. dispatchSite skips the static enum of exactly the
// flags it lists and goes to the live layer, which offers nothing when the
// network is off or a read fails, never the static values.
type liveEnumFlags interface {
	LiveEnumFlags() []string
}

// liveEnumFlag reports whether the command's live completer lists the flag in
// LiveEnumFlags.
func liveEnumFlag(lc completion.Completer, flag string) bool {
	c, ok := lc.(liveEnumFlags)
	return ok && slices.Contains(c.LiveEnumFlags(), flag)
}

// completionNetworkEnabled reports whether live completion is configured;
// dispatchSite's live layer runs only when it is.
func completionNetworkEnabled() bool {
	cfg := storedConfigSnapshot()
	return cfg != nil && cfg.Completion.Network
}

// enumCandidates returns static enum candidates for a flag-value site.
// The output flag's enum is global (every command shares one ArgSpec), so
// it is filtered against the resolved leaf's OutputPolicy here - the one
// point every -o/--output completion passes through - rather than offering
// a value the command would reject.
func enumCandidates(site CompletionSite, d runtime.Descriptor) []string {
	if site.FlagName == "profile" {
		if d.Shape == runtime.ShapeExecJSON {
			return nil
		}
		return profileValueCandidates(site)
	}
	all := append(append([]runtime.ArgSpec{}, d.Flags...), globalArgSpecs...)
	for _, f := range all {
		if f.Name == site.FlagName && len(f.Enum) > 0 {
			enum := f.Enum
			if f.Name == "output" {
				enum = allowedOutputEnum(enum, d.OutputPolicy)
			}
			return resolveStaticEnum(enum, site)
		}
	}
	return nil
}

// profileValueCandidates is what --profile <TAB> offers: the names of the
// profiles of the config the run loaded, without the exec plugin's own
// logins, sorted. It makes no request and reads no credential.
func profileValueCandidates(site CompletionSite) []string {
	cfg := storedConfigSnapshot()
	if cfg == nil {
		return nil
	}
	return resolveStaticEnum(sanitizeCandidates(cfg.ProfileNames()), site)
}

// allowedOutputEnum filters enum down to the values d's OutputPolicy
// accepts, preserving today's behavior (the full enum) for the zero policy.
func allowedOutputEnum(enum []string, policy runtime.OutputPolicy) []string {
	if len(policy.AllowedFormats) == 0 {
		return enum
	}
	out := make([]string, 0, len(enum))
	for _, v := range enum {
		if policy.Allows(v) {
			out = append(out, v)
		}
	}
	return out
}

// completionCharset is the allowlist for candidate values. The first
// character is a letter, digit, dot or underscore: a value that starts with
// a hyphen would parse as a flag. After it, hyphens and plus signs are
// allowed too, as in the chart version 108.0.0+up0.9.0.
var completionCharset = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._+-]*$`)

// sanitizeCandidates drops values that do not conform to the shell-safe
// charset and returns the survivors sorted.
func sanitizeCandidates(candidates []string) []string {
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if completionCharset.MatchString(c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

// resolveStaticEnum returns enum candidates for a flag-value site, sorted,
// as bare values in the space form and as full --flag=value tokens in the
// equals form. Static enums are compiled-in literals, not server data, so
// the shell-safe charset does not gate them: "template={{.}}" must
// survive. Server-derived values pass sanitizeCandidates instead: the
// config-local layer's in dispatchSite, a source's in emitResult.
func resolveStaticEnum(enum []string, site CompletionSite) []string {
	sorted := slices.Clone(enum)
	slices.Sort(sorted)
	if site.EqualsForm {
		out := make([]string, 0, len(sorted))
		for _, v := range sorted {
			out = append(out, site.FlagSpelling+"="+v)
		}
		return out
	}
	return sorted
}

// positionalEnumCandidates returns static enum candidates for a positional
// site - Descriptor.Args[site.Index].Enum filtered by the typed partial -
// plus an OWNERSHIP flag: owned is true whenever the indexed arg
// carries an Enum, in which case the caller must terminate the dispatch
// with these candidates even when the filter matched nothing (an unmatched
// partial must not fall through to the delegation/live layers and
// resurface an unfiltered list). Index-aware by construction, so an
// enum-less positional (a <name> site) or an index past the
// declared args is not owned. Compiled-in literals, same charset doctrine
// as resolveStaticEnum: the shell-safe sanitize gate does not apply.
func positionalEnumCandidates(site CompletionSite, d runtime.Descriptor) ([]string, bool) {
	if site.Index < 0 || site.Index >= len(d.Args) {
		return nil, false
	}
	enum := d.Args[site.Index].Enum
	if len(enum) == 0 {
		return nil, false
	}
	var out []string
	for _, v := range enum {
		if strings.HasPrefix(v, site.Partial) {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out, true
}

// schemaSelectionModeBoolFlags and schemaSelectionModeStringFlags are the
// schema flags that print one view of the whole surface: the command refuses
// a selector typed with any of them (--all and --common each print a view of
// their own; the filters are --mutating, --destructive and a --verb,
// --contract or --search with a value).
var (
	schemaSelectionModeBoolFlags   = []string{"all", "common", "mutating", "destructive"}
	schemaSelectionModeStringFlags = []string{"verb", "contract", "search"}
)

// schemaRefusedSelectorCandidates owns schema's positional sites when a flag
// of schemaSelectionModeBoolFlags is on the line, or one of
// schemaSelectionModeStringFlags is written with a value or as --name= with
// an empty one: the command refuses a selector then and refuses the empty
// value too. No word is offered. Ownership, not first-match: it ends the
// dispatch with no candidates, also before the --kind owner below.
func schemaRefusedSelectorCandidates(site CompletionSite, d runtime.Descriptor, tail []string) ([]string, bool) {
	if d.Name != "schema" {
		return nil, false
	}
	for _, name := range schemaSelectionModeBoolFlags {
		if boolFlagOn(tail, d, name) {
			return nil, true
		}
	}
	for _, name := range schemaSelectionModeStringFlags {
		if completion.TailFlag(tail, name) != "" || emptyValueFlagWritten(tail, name) {
			return nil, true
		}
	}
	return nil, false
}

// emptyValueFlagWritten reports whether the typed words, before a "--", hold
// the word --name= with nothing after the equals sign. completion.TailFlag
// returns "" for it, as for a flag that is absent.
func emptyValueFlagWritten(tail []string, name string) bool {
	if i := slices.Index(tail, "--"); i >= 0 {
		tail = tail[:i]
	}
	return slices.Contains(tail, "--"+name+"=")
}

// schemaKindCandidates owns schema's positional sites when --kind is on
// the line: the selector must then name a kind, so the first word offers
// the names, keys and aliases of the manifest's kinds (the rows the
// schema command resolves a kind from) and a second word nothing, a kind
// being one word. Compiled-in rows, served before the network gate.
func schemaKindCandidates(site CompletionSite, d runtime.Descriptor, tail []string) ([]string, bool) {
	if d.Name != "schema" || !boolFlagOn(tail, d, "kind") {
		return nil, false
	}
	if site.Index > 0 {
		return nil, true
	}
	seen := map[string]bool{}
	var out []string
	for _, k := range schemaKinds(kinds.All(), kindOverrides()) {
		for _, w := range append([]string{k.Name, k.Key}, k.Aliases...) {
			if !seen[w] && strings.HasPrefix(w, site.Partial) {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	sort.Strings(out)
	return out, true
}

// boolFlagOn reports whether the bool flag name, one of d's or a global
// one, is on in the typed words: given alone or joined with a value
// strconv.ParseBool reads as true, the last spelling winning, and only
// before a "--".
func boolFlagOn(tail []string, d runtime.Descriptor, name string) bool {
	flags := map[string]bool{}
	for _, f := range append(slices.Clone(d.Flags), globalArgSpecs...) {
		takesValue := f.Type != "bool"
		flags[f.Name] = takesValue
		for _, a := range f.Aliases {
			flags[a] = takesValue
		}
	}
	on := false
	for _, w := range scanTail(tail, flags) {
		if w.kind != flagWord {
			continue
		}
		flag, value, joined := strings.Cut(strings.TrimLeft(w.text, "-"), "=")
		if flag != name {
			continue
		}
		on = true
		if joined {
			on, _ = strconv.ParseBool(value)
		}
	}
	return on
}

// accessQuestionCommand reports whether a command asks an authorization
// question with the shared verb/resource grammar, so its verb, resource,
// --group, and --subresource sites complete alike.
func accessQuestionCommand(name string) bool {
	return name == "access can" || name == "access who-can" || name == "access explain"
}

// accessVerbCandidates owns the verb positional of the access question
// commands: the HTTP verbs when --non-resource-url is on the line, the
// Kubernetes resource verbs otherwise. Compiled-in vocabularies, served
// like an enum, before the network gate. Ownership, not first-match: an
// unmatched partial ends the dispatch with no candidates.
func accessVerbCandidates(site CompletionSite, d runtime.Descriptor, tail []string) ([]string, bool) {
	if !accessQuestionCommand(d.Name) || site.Index != 0 {
		return nil, false
	}
	vocab := access.ResourceVerbs
	if completion.TailFlag(tail, "non-resource-url") != "" {
		vocab = access.HTTPVerbs
	}
	var out []string
	for _, v := range vocab {
		if strings.HasPrefix(v, site.Partial) {
			out = append(out, v)
		}
	}
	sort.Strings(out)
	return out, true
}

// credentialStoreSuggestions are the static --credential-store
// candidates: the stores a value can name on its own. A credential
// helper is typed as exec:<name> and is never suggested, because a
// suggestion has to be valid verbatim and no helper name can be offered
// without probing for it.
var credentialStoreSuggestions = []string{"auto", "file", "keychain"}

// credentialStoreSite reports a --credential-store flag-value site on a
// command whose descriptor carries the flag. Ownership follows the
// descriptor, so a command without the flag gets no list.
func credentialStoreSite(site CompletionSite, d runtime.Descriptor) bool {
	return site.Kind == SiteFlagValue && site.FlagName == "credential-store" &&
		slices.ContainsFunc(d.Flags, func(f runtime.ArgSpec) bool { return f.Name == "credential-store" })
}

// storageRequestSizeSuggestions are the static --storage-request-size
// candidates of create k3k-cluster: k3k's default, the Rancher UI form's
// value and one larger.
var storageRequestSizeSuggestions = []string{"2G", "5Gi", "10Gi"}

// storageRequestSizeSite reports the --storage-request-size flag-value site of
// create k3k-cluster and create virtual-cluster.
func storageRequestSizeSite(site CompletionSite, d runtime.Descriptor) bool {
	return site.Kind == SiteFlagValue && (d.Name == "create k3k-cluster" || d.Name == "create virtual-cluster") && site.FlagName == "storage-request-size" &&
		slices.ContainsFunc(d.Flags, func(f runtime.ArgSpec) bool { return f.Name == site.FlagName })
}

// timeoutSuggestions are the static --timeout candidates for the access
// commands and the deletes. Any positive duration is valid; the suggestions
// are a ladder to pick from, each one a value the command accepts verbatim.
var timeoutSuggestions = []string{"30s", "1m", "2m", "5m", "10m"}

// drainTimeoutSuggestions are the static --drain-timeout candidates of node
// drain, each within the 1s to 3h the flag accepts.
var drainTimeoutSuggestions = []string{"30s", "1m", "2m", "5m", "10m", "30m", "1h"}

// gracePeriodSuggestions are the static --grace-period candidates of node
// drain, in whole seconds.
var gracePeriodSuggestions = []string{"10", "30", "60", "120", "300"}

// strategyConcurrencySuggestions are the static --control-plane-concurrency and
// --worker-concurrency candidates of cluster set-upgrade-strategy: whole numbers
// that both kinds of cluster accept.
var strategyConcurrencySuggestions = []string{"1", "2", "3"}

// strategyConcurrencySite reports a flag-value site of the concurrency flags of
// cluster set-upgrade-strategy.
func strategyConcurrencySite(site CompletionSite, d runtime.Descriptor) bool {
	return site.Kind == SiteFlagValue && d.Name == "cluster set-upgrade-strategy" &&
		(site.FlagName == "control-plane-concurrency" || site.FlagName == "worker-concurrency") &&
		slices.ContainsFunc(d.Flags, func(f runtime.ArgSpec) bool { return f.Name == site.FlagName })
}

// k3kCreateCommand reports whether name is create k3k-cluster or create
// virtual-cluster, which wait with --wait and --timeout.
func k3kCreateCommand(name string) bool {
	return name == "create k3k-cluster" || name == "create virtual-cluster"
}

// nodeDrainCommand reports whether name is node drain or node stop-drain.
func nodeDrainCommand(name string) bool {
	return name == "node drain" || name == "node stop-drain"
}

// drainFlagSite reports a flag-value site of flag on node drain whose
// descriptor carries the flag.
func drainFlagSite(site CompletionSite, d runtime.Descriptor, flag string) bool {
	return site.Kind == SiteFlagValue && site.FlagName == flag && d.Name == "node drain" &&
		slices.ContainsFunc(d.Flags, func(f runtime.ArgSpec) bool { return f.Name == flag })
}

// clusterTimeoutSuggestions are the static --timeout candidates for the
// cluster commands that wait for Rancher to finish an operation, which takes
// minutes to hours.
var clusterTimeoutSuggestions = []string{"10m", "30m", "1h", "2h"}

// k3kClusterTimeoutSuggestions are the static --timeout candidates of create
// k3k-cluster, around its 10m default: the first start of a virtual cluster
// pulls the K3s server image on the host.
var k3kClusterTimeoutSuggestions = []string{"5m", "10m", "15m", "30m"}

// virtualClusterTimeoutSuggestions are the static --timeout candidates of
// create virtual-cluster, around its 15m default: the start of the k3k
// Cluster, the import and the connection of the Rancher cluster agent.
var virtualClusterTimeoutSuggestions = []string{"10m", "15m", "30m", "1h"}

// timeoutLadder returns the candidates for the --timeout of a command.
func timeoutLadder(d runtime.Descriptor) []string {
	switch {
	case strings.HasPrefix(d.Name, "cluster "):
		return clusterTimeoutSuggestions
	case d.Name == "create k3k-cluster":
		return k3kClusterTimeoutSuggestions
	case d.Name == "create virtual-cluster":
		return virtualClusterTimeoutSuggestions
	}
	return timeoutSuggestions
}

// timeoutLadderSite reports a --timeout flag-value site on an access command,
// a delete, a cluster command, node drain, node stop-drain, create
// k3k-cluster or create virtual-cluster whose descriptor carries the flag: a
// value-taking flag with no
// enum and no server-side source. Ownership follows the descriptor: a
// command without the flag gets no ladder.
func timeoutLadderSite(site CompletionSite, d runtime.Descriptor) bool {
	return site.Kind == SiteFlagValue && site.FlagName == "timeout" &&
		(strings.HasPrefix(d.Name, "access ") || strings.HasPrefix(d.Name, "delete ") || strings.HasPrefix(d.Name, "cluster ") || nodeDrainCommand(d.Name) || k3kCreateCommand(d.Name)) &&
		slices.ContainsFunc(d.Flags, func(f runtime.ArgSpec) bool { return f.Name == "timeout" })
}

// timeoutRefused reports whether the words typed so far make a delete, a
// cluster command, node drain, node stop-drain, create k3k-cluster or create
// virtual-cluster refuse
// --timeout: --wait with a value that the parser reads as false (strconv.ParseBool,
// as for every bool flag). A bool flag takes a value only joined with "=".
// Words after "--" are arguments, not flags.
func timeoutRefused(d runtime.Descriptor, tail []string) bool {
	if !strings.HasPrefix(d.Name, "delete ") && !strings.HasPrefix(d.Name, "cluster ") && !nodeDrainCommand(d.Name) && !k3kCreateCommand(d.Name) {
		return false
	}
	for _, word := range tail {
		if word == "--" {
			return false
		}
		name, value, joined := strings.Cut(strings.TrimPrefix(word, "--"), "=")
		if !strings.HasPrefix(word, "--") {
			continue
		}
		switch name {
		case "wait":
			if b, err := strconv.ParseBool(value); joined && err == nil && !b {
				return true
			}
		}
	}
	return false
}

// liveCandidates answers a live site through the completion source that
// claims it - the command's own, a shared flag's, or a kind's - under the
// source's declared needs and allowance. A site no source claims answers
// nothing: every live site has its owner, and the surface builds no
// endpoint path of its own. tail is the pre-computed leaf arg tail from
// the caller; lc is the command's live source owner, nil for none.
func liveCandidates(ctx context.Context, site CompletionSite, d runtime.Descriptor, lc completion.Completer, tail []string) []string {
	cands, owned := liveSourceCandidates(ctx, site, d, lc, tail, flagSources, kindSources, positionalKinds)
	if !owned {
		completionDebugf("stop: no completion source claims the site")
	}
	return cands
}

// isClusterIDShaped reports whether s looks like a Rancher management cluster ID
// (starts with "c-" or is "local"). Display names rarely start with "c-".
func isClusterIDShaped(s string) bool {
	return s == "local" || strings.HasPrefix(s, "c-")
}

// resolveDisplayNameToClusterID maps a typed --cluster to a cluster id by
// one walk of the steve clusters collection under an allowance of
// steve.MaxPages requests. A value no listed cluster carries, as an id or a
// display name, resolves to nothing and is not sent to the server: a command
// then asks for the cluster by id, completion does not. Returns "" when the
// value names no listed cluster or more than one, or a request fails. hc is
// the single per-dispatch client.
func resolveDisplayNameToClusterID(ctx context.Context, hc *http.Client, cap TokenCapability, displayName string) string {
	conn := tracedConnection(hc, cap, steve.MaxPages)
	get := completionGetter(conn)
	list, err := steve.ClustersOnce(ctx, get)
	if err != nil || conn.Exceeded() {
		return "" // the read failed
	}
	id, _, err := steve.MatchCluster(list, displayName, steve.ClusterText(displayName))
	if err != nil {
		return "" // not listed, or ambiguous
	}
	return id
}

// machineConfigPrefixCandidates serves the `<kind>/` prefixes for create
// cluster's --machine-config flag while the typed value has no "/" yet.
// The kinds are compiled-in literals - every kinds.MachineConfigGroup row,
// the same single source createcluster.go's VALIDATION hint and schema desc
// derive from - not server data, so like resolveStaticEnum the
// shell-safe charset does not gate them: the "/" (and trailing "/") must
// survive. Returns nil for every other site; create cluster's own
// completion source owns the `<kind>/partial` form. This projection and
// the --set key projection below are the surface's only compiled-in
// knowledge of the machine-config kinds; no live path here names them.
func machineConfigPrefixCandidates(site CompletionSite, d runtime.Descriptor) []string {
	if d.Name != "create cluster" || site.FlagName != "machine-config" ||
		strings.Contains(site.Partial, "/") {
		return nil
	}
	var out []string
	for _, k := range kinds.All() {
		if k.GVR.Group != kinds.MachineConfigGroup {
			continue
		}
		tok := k.Name + "/"
		if site.EqualsForm {
			tok = site.FlagSpelling + "=" + tok
		}
		out = append(out, tok)
	}
	sort.Strings(out)
	return out
}

// machineConfigSetKeyCandidates serves kind-scoped `key=` continuation
// tokens for create machine-config's --set flag: the kind is read
// from the typed tail's first positional, and the candidates are that
// kind's Known driver fields MINUS the credential fields MINUS the
// curated-flag fields - create machine-config rejects a curated key via --set
// unconditionally and rejects credential keys, so neither may ever
// be suggested (suggestions valid verbatim). Uncurated kinds (empty
// Known) get no candidates.
//
// OWNERSHIP: the returned bool is true for EVERY --set value site of
// create machine-config - the site is fully static (no live source
// exists), so the dispatcher must terminate with the result even when it
// is empty: an unmatched partial, a missing/unknown kind, an uncurated
// kind, or a value-in-progress (Partial carrying "=") all end the
// dispatch with zero candidates and zero lower-layer activity.
//
// Compiled-in literals, not server data: like resolveStaticEnum the
// shell-safe charset does not gate them (the trailing "=" must survive),
// and no network gate applies. Curated-value completion is not offered.
func machineConfigSetKeyCandidates(site CompletionSite, d runtime.Descriptor, tail []string) ([]string, bool) {
	if d.Name != "create machine-config" || site.FlagName != "set" {
		return nil, false
	}
	if strings.Contains(site.Partial, "=") {
		return nil, true
	}
	kindTok := firstPositionalToken(tail, d.Flags)
	if kindTok == "" {
		return nil, true
	}
	k, found := kinds.Lookup(kindTok)
	if !found || k.GVR.Group != kinds.MachineConfigGroup {
		return nil, true
	}
	meta, ok := kinds.MachineConfigFieldsFor(k.Name)
	if !ok {
		return nil, true
	}
	excluded := map[string]bool{}
	for _, c := range meta.Credential {
		excluded[c] = true
	}
	for _, c := range meta.Curated {
		excluded[c] = true
	}
	var out []string
	for _, key := range meta.Known {
		if excluded[key] || !strings.HasPrefix(key, site.Partial) {
			continue
		}
		tok := key + "="
		if site.EqualsForm {
			tok = site.FlagSpelling + "=" + tok
		}
		out = append(out, tok)
	}
	sort.Strings(out)
	return out, true
}

// containerLimitKeyCandidates serves `key=` tokens for create project's
// --container-default-resource-limit, whose value is a comma-separated
// key=value list: the pairs already typed are kept as the token's prefix,
// and only keys not yet used are offered for the pair being typed.
//
// OWNERSHIP: the returned bool is true for every value site of the flag;
// the site is fully static, so a value in progress (the last pair carries
// "="), an unmatched partial or a list that already names every key ends
// the dispatch with zero candidates, as does a typed pair the command
// would reject (an unknown or repeated key, a missing value) and a second
// instance of the flag, which the command refuses (runtime.ArgSpec.Once).
// The keys are compiled-in literals, so the shell-safe charset does not
// gate them (the "=" and "," must survive) and no network gate applies.
func containerLimitKeyCandidates(site CompletionSite, d runtime.Descriptor, tail []string) ([]string, bool) {
	if d.Name != "create project" || site.FlagName != "container-default-resource-limit" {
		return nil, false
	}
	instances := flagInstances(tail, runtime.ArgSpec{Name: site.FlagName})
	if !site.EqualsForm {
		instances-- // the space form's own flag word ends the tail
	}
	if instances > 0 {
		return nil, true
	}
	done, current := "", site.Partial
	if i := strings.LastIndex(site.Partial, ","); i >= 0 {
		done, current = site.Partial[:i+1], site.Partial[i+1:]
	}
	if strings.Contains(current, "=") {
		return nil, true
	}
	keys := projects.ContainerDefaultResourceLimitKeys()
	used := map[string]bool{}
	if done != "" {
		for pair := range strings.SplitSeq(strings.TrimSuffix(done, ","), ",") {
			key, value, ok := strings.Cut(pair, "=")
			if !ok || value == "" || !slices.Contains(keys, key) || used[key] {
				return nil, true // the command rejects the list already typed
			}
			used[key] = true
		}
	}
	var out []string
	for _, key := range keys {
		if used[key] || !strings.HasPrefix(key, current) {
			continue
		}
		tok := done + key + "="
		if site.EqualsForm {
			tok = site.FlagSpelling + "=" + tok
		}
		out = append(out, tok)
	}
	return out, true
}

// positionals returns the non-flag tokens of the leaf tail in order,
// consuming value-taking flags by arity (leaf flags plus globals) and
// skipping --flag=value tokens. The surface alone knows the arity, so it
// fills completion.Request.Positionals from here for the sources whose
// site depends on an earlier positional.
func positionals(tail []string, leafFlags []runtime.ArgSpec) []string {
	all := append(append([]runtime.ArgSpec{}, leafFlags...), globalArgSpecs...)
	var out []string
	for i := 0; i < len(tail); i++ {
		arg := tail[i]
		if strings.HasPrefix(arg, "-") {
			if strings.Contains(arg, "=") {
				continue
			}
			canonical := resolveFlagCanonical(arg, all)
			if flagTakesValue(canonical, all) {
				i++
			}
			continue
		}
		out = append(out, arg)
	}
	return out
}

// firstPositionalToken returns the first positional of the leaf tail, or
// "" when it has none.
func firstPositionalToken(tail []string, leafFlags []runtime.ArgSpec) string {
	if p := positionals(tail, leafFlags); len(p) > 0 {
		return p[0]
	}
	return ""
}

// isGeneratedVerb reports whether the descriptor name starts with a generated
// verb (get, patch, delete), whose first positional completes as the kind
// its last word names. A bespoke command completes only through the
// positionalKinds table.
func isGeneratedVerb(descriptorName string) bool {
	parts := strings.Fields(descriptorName)
	if len(parts) == 0 {
		return false
	}
	switch parts[0] {
	case "get", "patch", "delete":
		return true
	}
	return false
}

// kindForDescriptor resolves the kinds.Kind corresponding to a leaf
// Descriptor (by matching the leaf name against the kinds table).
func kindForDescriptor(d runtime.Descriptor) (kinds.Kind, bool) {
	// Leaf name is "get pod", "patch deployment", "delete namespace", etc.
	// The kind name is the last token.
	parts := strings.Fields(d.Name)
	if len(parts) < 2 {
		return kinds.Kind{}, false
	}
	return kinds.Lookup(parts[len(parts)-1])
}

// stripRoutingPrefixByCmd removes command routing tokens from argv using the
// invoked command's Lineage depth. This correctly handles:
//   - alias invocations: `inspect po arg` (c.Lineage depth=2, skip "inspect","po")
//   - leading global flags: `--output json get pod --cluster x` (skip 2 non-flag tokens)
func stripRoutingPrefixByCmd(argv []string, c *Command) []string {
	// Lineage returns [leaf, ..., root]. depth = non-root levels.
	depth := len(c.Lineage()) - 1
	return stripRoutingPrefixByDepth(argv, depth)
}

// stripRoutingPrefixByDepth skips `depth` non-flag routing tokens from argv,
// transparently consuming flag tokens (using globalArgSpecs for arity).
// Used by stripRoutingPrefixByCmd and directly testable without a *Command.
func stripRoutingPrefixByDepth(argv []string, depth int) []string {
	if depth <= 0 {
		return argv
	}
	count := 0
	i := 0
	for i < len(argv) && count < depth {
		// Each argument is read with the whitespace around it trimmed.
		arg := strings.TrimSpace(argv[i])
		if strings.HasPrefix(arg, "-") {
			// Flag token: skip it plus its value if it takes one.
			if eq := strings.Index(arg, "="); eq > 0 {
				i++ // --flag=value: single token
			} else {
				canonical := resolveFlagCanonical(arg, globalArgSpecs)
				if flagTakesValue(canonical, globalArgSpecs) && i+1 < len(argv) {
					i += 2 // --flag value
				} else {
					i++ // bool flag
				}
			}
		} else {
			// Non-flag token: this is one routing token.
			count++
			i++
		}
	}
	if count < depth {
		return nil
	}
	return argv[i:]
}
