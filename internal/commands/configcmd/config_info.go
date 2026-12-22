package configcmd

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/output/style"
	"github.com/rancher/rancher-cli/internal/runtime"
)

type configInfoCmd struct{ dir string }

// NewConfigInfo builds `config status` (local, no network/auth): the resolved
// config file path plus the EFFECTIVE credential-store policy and its source
// (env > config > default auto), with the auto-probe pin when one exists.
// This is the one place that answers "which credential store am I actually
// using": an env-supplied store never persists into config.yaml, so neither
// the file nor the list of profiles can reveal it.
// dir carries the same flag > env > XDG resolution every
// config command receives from resolveDeps.
func NewConfigInfo(dir string) runtime.Command { return &configInfoCmd{dir: dir} }

func (configInfoCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "config status",
		Usage: "Print config diagnostics: file path and effective credential store",
		Desc: "Reports the resolved config file path (and whether it exists), " +
			"the default profile (empty when none is set), " +
			"and the effective credential-store policy with its source: the " +
			"RANCHER_CLI_CREDENTIAL_STORE environment variable, the config " +
			"file's credentialStore key, or the built-in default (auto). " +
			"Under auto, also reports the backend pin a login recorded when present. " +
			"With no pin it reports where the stored credentials of the profiles and kubectl logins are: " +
			"credentialStoreInUse, keychain when a profile or kubectl login has an identity record " +
			"or file when only credentials.yaml has them; credentialStoreError " +
			"when they are in both, which every credential command refuses; or, " +
			"when nothing is stored, credentialStoreDefault, the OS-native " +
			"keychain a login will try first on this platform (named from the " +
			"platform alone, never probed). " +
			"Also reports a nested completion section (network: live API " +
			"completion on/off; timeout: effective per-TAB budget after " +
			"clamping/default; timeoutRaw: only when the stored value was " +
			"clamped or unparseable). " +
			"Also reports tokenReuse; under profiles, every profile, and under pluginLogins, every kubectl login whose current token the CLI created or that names superseded tokens: provenance, owner, expiry and logged-out state, and, for each profile or kubectl login that has tokens the CLI created, the commands that read each token and preview its delete, and the sentence that says when to run the delete. " +
			"Also reports cacheWritesPaused: every profile or kubectl login whose exec-credential cache writes are paused while a change of its credential finishes, with the reason the pause stays - " +
			"pinStep (a credential store change still has to write its pin, which switches where credentials are read from; the next auth login, auth logout or auth delete-profile finishes it), " +
			"changeRecordUnreadable (the store change record cannot be read, as credentialStoreChange reports; restore or move it aside), " +
			"noLock (the change ran with RANCHER_CLI_CONFIG_NO_LOCK; a login or logout of that profile or kubectl login clears it), " +
			"or none (the next exec-credential cache miss or credential change resumes it). " +
			"Also reports credentialStoreChange when the directory has a credential store change record, read the way every " +
			"`rancher auth login`, `rancher auth logout` and `rancher auth delete-profile` reads it before its own work: " +
			"state active (unfinished; those commands retry the work left), abandoned (a change that never started; the next of them removes it) " +
			"or damaged (the record cannot be read or trusted, named by config.yaml or not; error names the file and what to do, and those commands refuse until it is restored or moved aside), " +
			"the record's id, the id config.yaml names, the file, and under remaining each piece of work left: " +
			"kind (delete or pin), entry (the profile or kubectl login a delete is for), store, cannotFinish when no retry can finish it, and lastError. " +
			"A change whose last step finished is not reported. " +
			"Also reports tokensNotInUse: the records of " + config.TokensNotInUseFile + ", where the exec plugin moves a cached kubectl credential it no longer serves; its token may still work. " +
			"It gives count and at most " + strconv.Itoa(tokensNotInUseShown) + " items, soonest expiry first, " +
			"each with key (the form `rancher auth delete-token` takes), tokenRef, server, cluster, owner, expiry, reason and message, " +
			"and, when count is larger, more, which names `rancher auth list-tokens -o json`; that command lists them all. " +
			"reason is one of " + config.NotInUseReasonsText() + ". " +
			"If " + config.TokensNotInUseFile + " cannot be read, tokensNotInUse has unreadable true, no count, no items and a warning. " +
			"`rancher auth list-tokens` also lists the records of token-cache.yaml, in use or not. " +
			"The first place to check when " +
			"tab-completion shows no candidates.",
		CommandType: runtime.Local,
		Examples:    []string{"rancher config status"},
		Shape:       runtime.ShapeText,
	}
}

func (c configInfoCmd) Execute(_ context.Context, _ runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	path := config.FilePath(c.dir)
	exists, err := configFileExists(path)
	if err != nil {
		return runtime.Result{}, err
	}

	cfg, err := config.Load(path)
	if err != nil {
		return runtime.Result{}, err
	}
	// A declaration the variable disagrees with is reported, not resolved:
	// this command never opens the store, so it is the one place that can
	// show the operator both answers instead of failing.
	policy, source, storeConflict := config.EffectivePolicyWithSource(cfg.CredentialStore)
	// The pin is auto's recorded backend choice - meaningless (and, when
	// stale, actively misleading) under any explicit policy, so it is
	// reported only when the effective policy is auto.
	pin := ""
	if policy == "auto" {
		pin = config.ReadPin(c.dir)
	}
	// With no pin, the answer every reader of the directory gets: where the
	// entries' stored credentials are, or the error that both stores are.
	// With nothing stored, name what a login will try first on this
	// machine - a static GOOS-derived label, never a live probe, so
	// `config status` stays read-only.
	defaultBackend, inUse, storeError := "", "", ""
	if policy == "auto" && pin == "" {
		switch u, uerr := config.UnpinnedStoreOf(c.dir, cfg); {
		case uerr != nil:
			storeError = uerr.Error()
		case u.Err() != nil:
			storeError = u.Err().Error()
		case u.Backend() != "":
			inUse = u.Backend()
		default:
			defaultBackend = config.PlatformKeychainLabel()
		}
	}

	fields := []field{
		{clierr.Plain("path"), path},
		{clierr.Plain("exists"), exists},
		{clierr.Plain("defaultProfile"), cfg.DefaultProfile},
		{clierr.Plain("credentialStore"), policy},
		{clierr.Plain("credentialStoreSource"), source},
	}
	if storeConflict != nil {
		fields = append(fields, field{clierr.Plain("credentialStoreConflict"), storeConflict.Error()})
	}
	// A binding stamp that is unreadable, or that does not agree with
	// the one config.yaml carries, costs the directory every warm
	// exec-credential hit on every command and changes nothing else - so
	// nothing else would ever say it out loud.
	if state := cacheBindingStampState(c.dir, cfg); state != "" {
		fields = append(fields, field{clierr.Plain("cacheBindingStamp"), state})
	}
	if pin != "" {
		fields = append(fields, field{clierr.Plain("pin"), pin})
	}
	if inUse != "" {
		fields = append(fields, field{clierr.Plain("credentialStoreInUse"), inUse})
	}
	if storeError != "" {
		fields = append(fields, field{clierr.Plain("credentialStoreError"), storeError})
	}
	if defaultBackend != "" {
		fields = append(fields, field{clierr.Plain("credentialStoreDefault"), defaultBackend})
	}

	// Completion settings - always present so `config status` can answer
	// "why does TAB show no candidates?" without knowing whether completion
	// was ever configured. CompletionTimeoutWithRaw resolves effective vs.
	// raw in one pass so the two cannot disagree.
	effectiveTimeout, rawTimeout, diverges := config.CompletionTimeoutWithRaw(cfg)
	completionFields := []field{
		{clierr.Plain("network"), cfg.Completion.Network},
		{clierr.Plain("timeout"), effectiveTimeout.String()},
	}
	if diverges {
		completionFields = append(completionFields, field{clierr.Plain("timeoutRaw"), rawTimeout})
	}
	fields = append(fields, field{clierr.Plain("completion"), completionFields})
	fields = append(fields, field{clierr.Plain("tokenReuse"), cfg.TokenReuse})

	// Every profile, and every kubectl login with tokens the CLI created (current
	// or records), each kind under its own key, as in config.yaml: the
	// remedies that name a profile point here for the list of them.
	profileNames, pluginLoginNames := slices.Sorted(maps.Keys(cfg.Profiles)), tokenHolders(cfg.PluginLogins)
	var text clierr.Builder
	renderFields(fields, "", &text)

	// The credential store change record, read the way every credential
	// command's prelude reads it, so the refusal or warning a command gave
	// can be looked at here. A report only: it never fails the command and
	// opens no credential store.
	change := config.ChangeRecordStatusOf(c.dir, cfg)
	if change != nil {
		text.WriteString("credentialStoreChange:\n")
		for _, line := range change.TextLines() {
			text.Printf("  %s\n", line)
		}
	}

	// Entries whose cache writes a change left paused. No other report
	// shows them, and every kubectl call for them makes a fresh token
	// until the pause is cleared.
	paused := config.PausedEntries(c.dir, cfg)
	if len(paused) > 0 {
		text.WriteString("cacheWritesPaused:\n")
		for _, p := range paused {
			text.Printf("  %s: %s\n", p.Entry, pauseReasonText(c.dir, p.Entry, p.Reason))
		}
	}

	// The entries render from their own projections: entryReport owns the
	// JSON shape (list-shaped records, shared with set-token-reuse),
	// entrySection the text.
	for _, kind := range []struct {
		key   string
		names []string
	}{{"profiles", profileNames}, {"pluginLogins", pluginLoginNames}} {
		if len(kind.names) == 0 {
			continue
		}
		sections := make([]field, 0, len(kind.names))
		for _, n := range kind.names {
			sections = append(sections, field{clierr.Plain(n), entrySection(n, cfg.Entry(n))})
		}
		text.WriteString(kind.key + ":\n")
		renderFields(sections, "  ", &text)
	}

	notInUse, notInUseErr := config.TokensNotInUse(c.dir)
	notInUse = shownNotInUse(cfg, notInUse)
	text.WriteString(tokensNotInUseLine(notInUse, notInUseErr) + "\n")
	var warnings []string
	if notInUseErr != nil {
		warnings = append(warnings, "the cached kubectl credentials not in use could not be counted: "+notInUseErr.Error())
	}

	rendered := text.Filtered()
	return runtime.Result{
		Kind:       "ConfigInfo",
		Data:       configData(cfg, fields, change, paused, profileNames, pluginLoginNames, tokensNotInUseReport(notInUse, notInUseErr)),
		Text:       rendered.Marked(),
		StyledText: func(s style.Style) string { return styleConfigInfoText(rendered.WithoutMark(), s) },
		Warnings:   warnings,
	}, nil
}

// tokensNotInUseShown bounds the items of tokensNotInUse; auth list-tokens
// lists them all.
const tokensNotInUseShown = 100

// shownNotInUse is items with each server, and the server each key holds, as
// auth list-tokens shows them (config.MaskedCacheServer, config.MaskedCacheKey).
// auth delete-token takes the shown key as it takes the stored one.
func shownNotInUse(cfg *config.Config, items []config.TokenNotInUse) []config.TokenNotInUse {
	out := slices.Clone(items)
	for i, it := range out {
		if shown, masked := config.MaskedCacheServer(cfg, it.Server); masked {
			out[i].Server, out[i].Key = shown, config.MaskedCacheKey(cfg, it.Server, it.Key)
		}
	}
	return out
}

// tokensNotInUseLine is the text line of tokensNotInUse: the count and the
// command that lists the records, or why the count is unknown.
func tokensNotInUseLine(items []config.TokenNotInUse, err error) string {
	switch {
	case err != nil:
		return "tokensNotInUse: unknown (" + config.TokensNotInUseFile + " could not be read)"
	case len(items) == 0:
		return "tokensNotInUse: 0"
	}
	return clierr.Text(fmt.Sprintf("tokensNotInUse: %d", len(items)), clierr.Lead("; list them with: "), clierr.NewCommand("auth list-tokens"))
}

// tokensNotInUseReport is the JSON of tokensNotInUse: count and at most
// tokensNotInUseShown items, soonest expiry first, with more naming the
// command that lists them all when count is larger; unreadable, no count
// and no items when the file cannot be read.
func tokensNotInUseReport(items []config.TokenNotInUse, err error) map[string]any {
	if err != nil {
		return map[string]any{"unreadable": true, "items": []config.TokenNotInUse{}}
	}
	shown := slices.Clone(items[:min(len(items), tokensNotInUseShown)])
	report := map[string]any{"count": len(items), "items": shown}
	if len(items) > len(shown) {
		report["more"] = clierr.NewCommand("auth list-tokens").FlagText(" -o json").Field()
	}
	return report
}

// tokenHolders is the names, sorted, of the entries in m that have
// tokens the CLI created.
func tokenHolders(m map[string]config.Server) []string {
	var names []string
	for n, s := range m {
		if s.HoldsCLITokens() {
			names = append(names, n)
		}
	}
	slices.Sort(names)
	return names
}

// configData is the json projection of config status: the fields, the
// change record, the paused entries, the profiles, the plugin logins and
// tokensNotInUse. It
// writes no text. profiles and pluginLogins are always there, lists of
// objects in name order, each naming its entry under name, and empty when
// there is no profile or no plugin login has tokens the CLI created, for a
// shape a reader can rely on.
func configData(cfg *config.Config, fields []field, change *config.ChangeRecordStatus, paused []config.PausedEntry, profileNames, pluginLoginNames []string, notInUse map[string]any) map[string]any {
	data := projectFields(fields)
	data["tokensNotInUse"] = notInUse
	if change != nil {
		data["credentialStoreChange"] = change
	}
	if len(paused) > 0 {
		data["cacheWritesPaused"] = paused
	}
	for key, names := range map[string][]string{"profiles": profileNames, "pluginLogins": pluginLoginNames} {
		entries := make([]map[string]any, 0, len(names))
		for _, n := range names {
			entries = append(entries, entryReport(n, cfg.Entry(n)))
		}
		data[key] = entries
	}
	return data
}

// field is one key with a scalar, a filtered text (clierr.Filtered), a
// nested section ([]field), or a list of strings ([]string). Sections nest
// to any depth; each level indents two spaces; list items sit one level
// under their key.
type field struct {
	key clierr.Filtered
	val any
}

// renderFields writes fields as text at indent. projectFields gives the
// JSON projection of the same fields.
func renderFields(fields []field, indent string, text *clierr.Builder) {
	for _, f := range fields {
		switch v := f.val.(type) {
		case []field:
			text.Printf("%s%s:\n", indent, f.key)
			renderFields(v, indent+"  ", text)
		case []string:
			text.Printf("%s%s:\n", indent, f.key)
			for _, item := range v {
				text.Printf("%s  %s\n", indent, item)
			}
		case clierr.Filtered:
			text.Printf("%s%s: %s\n", indent, f.key, v)
		default:
			text.Printf("%s%s: %v\n", indent, f.key, v)
		}
	}
}

// projectFields is the JSON projection of fields: each value as it is and a
// nested section as a map. The keys of the fields config status gives it are
// fixed names written in the code. It writes no text. -o json and -o yaml carry
// exact values, and a clierr.Filtered is a value a character filter has
// changed. A field that has one is a programming error and panics.
func projectFields(fields []field) map[string]any {
	data := make(map[string]any, len(fields))
	for _, f := range fields {
		key := f.key.WithoutMark()
		switch v := f.val.(type) {
		case []field:
			data[key] = projectFields(v)
		case clierr.Filtered:
			panic("configcmd: the field " + key + " has a filtered value, which -o json and -o yaml must not carry")
		default:
			data[key] = v
		}
	}
	return data
}

// entrySection is the text form of entryReport: provenance, owner, auth config, expiry,
// logged-out state, the current token, and one section per superseded
// record keyed by the token, each with state, last attempt, and recovery.
func entrySection(name string, s config.Server) []field {
	var out []field
	if s.Provenance != "" {
		out = append(out, field{clierr.Plain("provenance"), string(s.Provenance)})
	}
	if s.User.ID != "" {
		out = append(out, field{clierr.Plain("tokenUserId"), clierr.IDText(s.User.ID)})
	}
	if s.AuthConfig != "" {
		out = append(out, field{clierr.Plain("tokenAuthConfig"), output.FilterValue(s.AuthConfig)})
	}
	if s.CredentialExpiresAt != "" {
		out = append(out, field{clierr.Plain("credentialExpiresAt"), output.FilterValue(s.CredentialExpiresAt)})
	}
	if s.LoggedOutAt != "" {
		out = append(out, field{clierr.Plain("loggedOutAt"), s.LoggedOutAt}, field{clierr.Plain("credential"), "no stored credential"})
	}
	switch {
	case s.CLIOwned():
		out = append(out, field{clierr.Plain("currentToken"), tokenSection(name, s.URL, *s.TokenRef, s.User.ID, s.CredentialExpiresAt)})
	case s.CLICreated() && s.LoggedOutAt == "":
		// The CLI created the token but never recorded its name: nothing
		// can be revoked by name, and the surface says so rather than
		// hiding the entry.
		out = append(out, field{clierr.Plain("currentToken"), []field{{clierr.Plain("note"), "cannot revoke by name: no tokenRef recorded"}}})
	}
	if len(s.SupersededTokens) > 0 {
		var recs []field
		for _, r := range s.SupersededTokens {
			// The record's section is keyed by the token, so its fields
			// do not repeat the ref.
			var sec []field
			if r.UserID != "" {
				sec = append(sec, field{clierr.Plain("userId"), clierr.IDText(r.UserID)})
			}
			if r.Server != "" {
				sec = append(sec, field{clierr.Plain("server"), config.DisplayStoredRecordServer(s.URL, r.Server)})
			}
			if r.ExpiresAt != "" {
				sec = append(sec, field{clierr.Plain("expiresAt"), output.FilterValue(r.ExpiresAt)})
			}
			sec = append(sec, field{clierr.Plain("supersededAt"), r.SupersededAt}, field{clierr.Plain("state"), recordState(s, r)})
			if r.LastAttempt != nil {
				sec = append(sec, field{clierr.Plain("lastAttempt"), clierr.Plain(string(r.LastAttempt.Result) + " (").Append(output.FilterValue(r.LastAttempt.Error)).AppendString(")")})
			}
			sec = append(sec, recoveryField(name, s.URL, cmp.Or(r.Server, s.URL), r.UserID, r.Ref, r.ExpiresAt))
			recs = append(recs, field{output.FilterValue(r.Ref.String()), sec})
		}
		out = append(out, field{clierr.Plain("supersededTokens"), recs})
	}
	return out
}

// tokenSection renders an entry's current token: ref, owner, expiry, then
// the commands that read it and preview its delete.
func tokenSection(entry, serverURL string, ref clierr.TokenRef, userID, expiresAt string) []field {
	sec := []field{{clierr.Plain("ref"), output.FilterValue(ref.String())}}
	if userID != "" {
		sec = append(sec, field{clierr.Plain("userId"), clierr.IDText(userID)})
	}
	if expiresAt != "" {
		sec = append(sec, field{clierr.Plain("expiresAt"), output.FilterValue(expiresAt)})
	}
	return append(sec, recoveryField(entry, serverURL, serverURL, userID, ref, expiresAt))
}

// recoveryField is a recovery sequence with the assumption its commands
// depend on as a trailing line, the same sentence delete-profile and
// set-token-reuse print, and a leading line that says who logs in (the
// token's owner when known, else its owner or an administrator); for a v3
// token it is the administrator's delete alone. Text only: the JSON side is
// entryReport, whose recovery value stays the commands alone.
func recoveryField(entry, entryURL, serverURL, userID string, ref clierr.TokenRef, expiresAt string) field {
	if ref.Kind == clierr.TokenKindV3 {
		return field{clierr.Plain("recovery"), []string{administratorLine(entryURL, serverURL, ref)}}
	}
	advice := config.AdviseRecord(config.RecordSite{Entry: entry, EntryURL: entryURL, ExpiresAt: expiresAt}, serverURL, userID, ref)
	if advice.Text != "" {
		return field{clierr.Plain("recovery"), []string{advice.Text}}
	}
	if !advice.Sequence.OK() {
		return field{clierr.Plain("recovery"), []string{clierr.NoteOnce(advice.Sequence.String() + "; " + advice.After())}}
	}
	lines := append(advice.Sequence.Lines(), advice.After(), "("+clierr.RecoverySequenceAssumption+")")
	login := "log in as the token's owner or an administrator, then read it and preview its delete with:"
	if advice.LoginAs != "" {
		login = "log in as user " + clierr.ShellQuote(clierr.IDText(advice.LoginAs)) + " (the token's owner), then read it and preview its delete with:"
	}
	lines = append([]string{login}, lines...)
	return field{clierr.Plain("recovery"), lines}
}

// pauseReasonText is the reason entry's pause stays, as config status
// says it, with what clears it.
func pauseReasonText(dir, entry, reason string) string {
	switch reason {
	case config.PauseReasonPinStep:
		return "pinStep - a credential store change still has to write its pin, which switches where credentials are read from; the next auth login, auth logout or auth delete-profile finishes it"
	case config.PauseReasonChangeRecordUnreadable:
		return "changeRecordUnreadable - the credential store change record " + config.TransitionPath(dir) + " cannot be read; inspect it, then restore a valid copy or move it aside; credentialStoreChange says why it cannot be read"
	case config.PauseReasonNoLock:
		text := "noLock - the change ran with " + config.EnvConfigNoLock + "; a login or logout of that profile or kubectl login clears it"
		if login, ok := config.LoginHintFor(entry); ok {
			return clierr.Text(text, clierr.Lead(": "), login)
		}
		return text
	}
	return "none - the next exec-credential cache miss or credential change resumes it"
}

// configInfoSectionHeaders is the exact line config status always emits for
// its nested sections: the completion block is unconditional (see
// Execute's field list above), so "completion:" needs no presence check;
// "profiles:" and "pluginLogins:" appear only when an entry of that kind
// has tokens the CLI created,
// "cacheWritesPaused:" only when an entry's cache writes are paused, and
// "credentialStoreChange:" only when the directory has a change record to
// report.
var configInfoSectionHeaders = map[string]bool{"completion:": true, "profiles:": true, "pluginLogins:": true, "cacheWritesPaused:": true, "credentialStoreChange:": true}

// styleConfigInfoText applies config status's bold span to text, the plain
// rendering built above: the "completion:", "profiles:", "pluginLogins:",
// "cacheWritesPaused:" and "credentialStoreChange:" section labels, bold,
// whole line. Every flat "key: value" line stays plain.
func styleConfigInfoText(text string, s style.Style) string {
	return runtime.BoldExactLines(text, configInfoSectionHeaders, s)
}

// cacheBindingStampState names what is wrong with the directory's binding
// stamp, or the empty string when nothing is. The two failures look the
// same from outside - no cached credential is ever served - and have the
// same remedy, so both are reported here and nowhere else.
//
// The disagreement is what a crash between the two halves of a config
// write leaves behind: the stamp file moved and config.yaml did not, and
// no reader's two halves line up again until a write that stamps puts
// them back in step.
func cacheBindingStampState(dir string, cfg *config.Config) string {
	const remedy = "cached credentials are not served until the next login or config change"
	stamp, ok := config.ReadBindingStamp(dir)
	switch {
	case !ok:
		return "unreadable; " + remedy
	case cfg != nil && stamp != cfg.BindingStamp:
		return "disagrees with config.yaml; " + remedy
	}
	return ""
}
