package configcmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/fsacl"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/telemetry"
)

// configEditSkeleton seeds the temp buffer when no config file exists yet. Its
// first line is the version this build reads (config.ConfigVersion, which a
// test compares it with): a setting typed into the buffer then saves as a
// file every command loads, and an edit with no version is refused. The rest
// is commented out, and an unedited save writes a file with nothing
// configured. Carries no example profile: config edit cannot create one
// (an added profile is rejected at commit), and seeding one would only
// teach a workflow this command immediately refuses.
const configEditSkeleton = `version: 2
# No rancher CLI config file exists yet at this path.
# Save this file as-is (or empty) to leave nothing configured.
# config edit cannot add or change profiles or the default profile - use
# rancher auth login, auth set-server-ca, auth delete-profile and
# auth set-default-profile. It can remove a kubectl login under
# pluginLogins, after rancher auth logout of it.
`

type configEditCmd struct {
	dir string
	// launchEditor invokes the resolved editor (bin+args from $VISUAL/
	// $EDITOR) against tempPath, injectable for tests; defaults to
	// execEditor. A non-nil return (a launch failure or a non-zero exit
	// alike - exec.Cmd.Run reports both as an error) means abort: the real
	// config file is untouched, and there is no meaningful edit to
	// preserve, so the temp buffer is removed.
	launchEditor func(bin string, args []string, tempPath string) error
}

// NewConfigEdit builds `config edit` (local): a kubectl-style edit loop on a
// TEMP COPY, never in place - copy, launch $VISUAL/$EDITOR, parse+validate
// on exit, write back atomically only once the buffer validates.
func NewConfigEdit(dir string) runtime.Command {
	return &configEditCmd{dir: dir, launchEditor: execEditor}
}

func (configEditCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:        "config edit",
		Usage:       "Edit the config file in $VISUAL or $EDITOR (needs a TTY)",
		CommandType: runtime.Local,
		Examples:    []string{"rancher config edit"},
		Shape:       runtime.ShapeText,
	}
}

func (c configEditCmd) Execute(ctx context.Context, _ runtime.Input, p runtime.Prompter) (runtime.Result, error) {
	realPath := config.FilePath(c.dir)

	// Hard gate, checked once before any editing starts (not re-checked per
	// loop iteration - env/TTY state cannot change mid-run). CanPrompt()
	// already ORs "no TTY" and "--no-input"/NoInput, so one check covers
	// both.
	if !p.CanPrompt() {
		return runtime.Result{}, clierr.New(clierr.CodeValidation,
			fmt.Sprintf("config edit needs a TTY - edit %s directly", realPath))
	}

	bin, args, ok := resolveEditor()
	if !ok {
		return runtime.Result{}, clierr.New(clierr.CodeValidation,
			fmt.Sprintf("config edit needs $VISUAL or $EDITOR set to launch an editor - edit %s directly", realPath))
	}

	tempPath, baseline, existed, err := newTempCopy(realPath)
	if err != nil {
		return runtime.Result{}, err
	}

	for {
		if lerr := c.launchEditor(bin, args, tempPath); lerr != nil {
			// A plain launch/non-zero-exit abort has no "rejected but
			// meaningful edit" to preserve (the buffer is still whatever it
			// was before this failed attempt) - clean it up rather than
			// leaving stray temp files behind.
			_ = os.Remove(tempPath)
			return runtime.Result{}, clierr.New(clierr.CodeGeneric,
				fmt.Sprintf("editor exited with an error, config left untouched: %v", lerr))
		}

		raw, rerr := os.ReadFile(tempPath)
		if rerr != nil {
			return runtime.Result{}, rerr
		}

		cfg, lerr := config.Load(tempPath)
		verr := lerr
		if offense := editedVersionOffense(raw); offense != nil {
			verr = offense
		}
		if verr == nil {
			verr = config.Validate(cfg)
		}
		if verr == nil {
			verr = checkEditRestrictions(realPath, baseline, existed, cfg)
		}

		if verr != nil {
			p.Notice(fmt.Sprintf("invalid config: %v", verr))
			again, perr := promptReEdit(ctx, p)
			if perr != nil || !again {
				return runtime.Result{}, clierr.New(clierr.CodeValidation,
					fmt.Sprintf("config edit aborted: invalid config; your edits are preserved at %s (%v)", tempPath, verr))
			}
			continue
		}

		// Write back under the config lock with a compare-and-write check: if
		// the real file changed (bytes differ or existence changed) while the
		// editor was open, conflict - the user's edits are preserved at tempPath.
		fnRan := false
		writeErr := config.WithLock(ctx, c.dir, func() error {
			fnRan = true
			current, readErr := os.ReadFile(realPath)
			currentExisted := true
			if os.IsNotExist(readErr) {
				current = nil
				currentExisted = false
				readErr = nil
			}
			if readErr != nil {
				// A failed comparison read is not a write failure - the
				// write was never attempted. Say which step broke.
				return clierr.New(clierr.CodeGeneric,
					fmt.Sprintf("reading the config to check for concurrent changes failed; your edits are preserved at %s: %v", tempPath, readErr))
			}
			if currentExisted != existed || !bytes.Equal(current, baseline) {
				return clierr.New(clierr.CodeConflict,
					fmt.Sprintf("the configuration changed while you were editing; your edits are preserved at %s", tempPath))
			}
			return config.WriteRawConfig(realPath, raw)
		})
		if writeErr != nil {
			// Cancellation while waiting for the write lock passes through
			// unchanged, like every other locked command - dressing it as a
			// write failure would send the user diagnosing the wrong thing.
			// The edits stay preserved at tempPath either way.
			if errors.Is(writeErr, context.Canceled) {
				return runtime.Result{}, writeErr
			}
			// Both the conflict clierr and I/O errors preserve tempPath - in
			// the conflict case the user needs it to recover their edits; for
			// I/O failures the user's work must not be lost.
			if ce, ok := errors.AsType[*clierr.Error](writeErr); ok {
				// A clierr produced inside fn (conflict, read failure)
				// already names the preserved temp path at its source; a
				// failure BEFORE fn ran can only be lock acquisition, which
				// cannot know the path - say the edits are safe for it. The
				// distinction is the fnRan fact, not message sniffing.
				if !fnRan {
					return runtime.Result{}, ce.WithMessage(
						fmt.Sprintf("%s; your edits are preserved at %s", ce.Message, tempPath))
				}
				return runtime.Result{}, writeErr
			}
			return runtime.Result{}, clierr.New(clierr.CodeGeneric,
				fmt.Sprintf("writing config failed; your edits are preserved at %s: %v", tempPath, writeErr))
		}
		_ = os.Remove(tempPath)
		return runtime.Result{
			Kind: "ConfigEdit",
			Data: map[string]any{"path": realPath},
			Text: "config updated (" + realPath + ")\n",
		}, nil
	}
}

// promptReEdit asks whether to re-edit after an invalid buffer, defaulting
// to yes. Anything not recognized as an explicit "no" (including a Prompter
// error) is treated as "no" - abort-safe, never loops on garbage input.
func promptReEdit(ctx context.Context, p runtime.Prompter) (bool, error) {
	ans, err := p.Prompt(ctx, "re-edit? [Y/n]: ")
	if err != nil {
		return false, err
	}
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "", "y", "yes":
		return true, nil
	default:
		return false, nil
	}
}

// resolveEditor reads $VISUAL, falling back to $EDITOR, then to the
// per-OS defaultEditor (notepad on Windows, none elsewhere), and splits
// the result into a binary + leading args on whitespace (e.g. "code --wait").
func resolveEditor() (bin string, args []string, ok bool) {
	v := os.Getenv("VISUAL")
	if v == "" {
		v = os.Getenv("EDITOR")
	}
	if strings.TrimSpace(v) == "" {
		v = defaultEditor()
	}
	fields := strings.Fields(v)
	if len(fields) == 0 {
		return "", nil, false
	}
	return fields[0], fields[1:], true
}

// execEditor is launchEditor's real implementation: it execs bin with args
// plus tempPath appended, wiring stdin/stdout/stderr straight through to the
// parent process so the editor gets a real terminal.
func execEditor(bin string, args []string, tempPath string) error {
	cmd := exec.Command(bin, append(append([]string{}, args...), tempPath)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// newTempCopy writes the editing copy and returns the temp path plus the
// exact baseline it was created from: the real file's bytes and whether
// the file existed (an absent file is baseline (nil, false), distinct
// from an empty file). The write-back compares against this baseline
// under the config lock.
func newTempCopy(realPath string) (tmpPath string, baseline []byte, existed bool, err error) {
	dir := filepath.Dir(realPath)
	if err := config.EnsureDir(dir); err != nil {
		return "", nil, false, err
	}

	content, readErr := config.ReadRawConfig(realPath)
	switch {
	case readErr == nil:
		baseline = content
		existed = true
	case os.IsNotExist(readErr):
		content = []byte(configEditSkeleton)
		// baseline = nil, existed = false
	default:
		return "", nil, false, readErr
	}

	// The scratch file sits open in the editor for the duration of an edit.
	// It is created inside an os.Root of the directory, so that on Windows
	// the owner-only security descriptor is part of the create: no other
	// local user can open the file before it is set.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, false, err
	}
	tmp, err := fsacl.CreateTemp(root, ".rancher-config-edit-*.yaml", 0600)
	_ = root.Close()
	if err != nil {
		return "", nil, false, err
	}
	tmpPath = tmp.Name()
	cleanup := func() { _ = tmp.Close(); _ = os.Remove(tmpPath) }

	if err := tmp.Chmod(0600); err != nil {
		cleanup()
		return "", nil, false, err
	}
	if _, err := tmp.Write(content); err != nil {
		cleanup()
		return "", nil, false, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", nil, false, err
	}
	return tmpPath, baseline, existed, nil
}

// credentialStoreOffense is the restriction for the declaration, with the
// remedy each kind of change has: a set or a change is a login that names
// the store, once the other entries are logged out of the one being left;
// nothing removes a declaration, and a different --config starts fresh.
func credentialStoreOffense(before, after string) string {
	switch {
	case before == after:
		return ""
	case after == "":
		return "credentialStore removed (no command removes a declaration; a different --config starts a fresh directory)"
	case before == "":
		return clierr.Text("credentialStore set; <new-name> stands for a name of your choice; log out the other profiles and kubectl logins first when there are any",
			clierr.Lead("; use: "), loginWithStore(after))
	default:
		return clierr.Text("credentialStore changed; <new-name> stands for a name of your choice; log out the other profiles and kubectl logins first when there are any",
			clierr.Lead("; use: "), loginWithStore(after))
	}
}

// loginWithStore is the login that names the credential store after.
func loginWithStore(after string) clierr.Command {
	return clierr.NewCommand("auth login").Placeholder("<new-name>").FlagValue("--credential-store", after)
}

// editedVersionOffense is the refusal of an edited buffer whose YAML
// document is a mapping with no version key or with any version other than
// the integer config.ConfigVersion: every command after the edit would
// refuse the file. A buffer that is not YAML, or decodes to null, gets no
// refusal here; the load reports the first, and the second is the empty
// config.
func editedVersionOffense(raw []byte) error {
	dv, err := config.ReadDocumentVersion(raw)
	if err != nil || dv.Null || dv.NotMapping || (dv.Present && !dv.NotInteger && dv.Version == config.ConfigVersion) {
		return nil
	}
	return clierr.New(clierr.CodeValidation,
		fmt.Sprintf("version must be the integer %d (every command refuses a config.yaml of another version)", config.ConfigVersion))
}

// checkEditRestrictions diffs the edited buffer against the pre-edit
// baseline and rejects any change to profiles, plugin logins or the default
// profile, except the removal of a plugin login - the login, logout,
// set-server-ca, delete-profile and set-default verbs are the
// single-write-path invariant's only drivers of profile and default state.
// No command removes a plugin login, and its removal by hand, after its
// logout, is the way out the plugin's remedies name: the logout deletes the
// login's stored credential and cache records, and a removal before it is
// refused.
// config edit's
// own compare-and-write check (a raw byte comparison against a
// possibly-changed concurrent file) is a DIFFERENT, unrelated guard and runs
// separately, after this one passes. baselineExisted false means there was
// no prior file at all (an empty Config, not one parsed from zero bytes);
// realPath is the file the baseline was read from, which an error about it
// names.
func checkEditRestrictions(realPath string, baseline []byte, baselineExisted bool, edited *config.Config) error {
	before := &config.Config{Profiles: map[string]config.Server{}, PluginLogins: map[string]config.Server{}}
	if baselineExisted {
		parsed, err := config.ParseConfig(baseline)
		if ve, ok := errors.AsType[*config.VersionError](err); ok {
			return ve.In(realPath)
		}
		if be, ok := errors.AsType[*config.BodyError](err); ok {
			return be.In(realPath)
		}
		if err != nil {
			return fmt.Errorf("parsing %s: %w", realPath, err)
		}
		before = parsed
	}

	var offenses []string
	caFileSaid := false
	for _, kind := range []struct {
		key           string
		before, after map[string]config.Server
	}{
		{"profiles", before.Profiles, edited.Profiles},
		{"pluginLogins", before.PluginLogins, edited.PluginLogins},
	} {
		names := make(map[string]bool, len(kind.before)+len(kind.after))
		for n := range kind.before {
			names[n] = true
		}
		for n := range kind.after {
			names[n] = true
		}
		sorted := make([]string, 0, len(names))
		for n := range names {
			sorted = append(sorted, n)
		}
		sort.Strings(sorted)
		for _, n := range sorted {
			b, bOK := kind.before[n]
			e, eOK := kind.after[n]
			plugin := kind.key == "pluginLogins"
			switch {
			case !bOK && eOK && plugin:
				offenses = append(offenses, fmt.Sprintf("%s.%s added; only the exec plugin writes a kubectl login", kind.key, n))
			case !bOK && eOK:
				offenses = append(offenses, clierr.Text(fmt.Sprintf("%s.%s added; <url> is the server's address", kind.key, n),
					clierr.Lead("; create it with: "), clierr.NewCommand(config.LoginWords).Arg(n).FlagText(" --url <url>")))
			case bOK && !eOK && plugin && b.LoggedOutAt == "":
				// The logout deletes the login's stored credential and cache
				// records; removed before it, they would be left with no
				// entry to list them.
				offenses = append(offenses, clierr.Text(fmt.Sprintf("%s.%s removed before its logout", kind.key, n),
					clierr.Lead("; log out of it first with: "), config.LogoutHintFor(n)))
			case bOK && !eOK && plugin:
				// Allowed after its logout: the way out the plugin's remedies
				// name.
			case bOK && !eOK:
				offenses = append(offenses, clierr.Text(fmt.Sprintf("%s.%s removed", kind.key, n), clierr.Lead("; use: "), clierr.NewCommand(config.DeleteProfileWords).Arg(n)))
			case bOK && eOK && !reflect.DeepEqual(b, e) && plugin:
				offenses = append(offenses, fmt.Sprintf("%s.%s changed; only the exec plugin writes a kubectl login, and config edit can only remove it", kind.key, n))
			case bOK && eOK && !reflect.DeepEqual(b, e):
				meaning := ""
				if !caFileSaid {
					// The message names <file> once; the first profile that
					// changed says what it stands for.
					meaning = "; " + config.CAFileMeaning
					caFileSaid = true
				}
				move := clierr.NewSequence().
					Then("", clierr.NewCommand(config.DeleteProfileWords).Arg(n)).
					Then("then ", clierr.NewCommand(config.LoginWords).Arg(n).FlagText(" --url <url>"))
				offenses = append(offenses, clierr.Text(fmt.Sprintf("%s.%s changed", kind.key, n),
					clierr.Lead("; change the CA of its server with: "), clierr.NewCommand(config.SetServerCAWords).Arg(n).FlagText(config.CAFileFlag),
					meaning+"; <url> is the server's address", clierr.Lead("; move it to another URL with: "), move))
			}
		}
	}
	if before.DefaultProfile != edited.DefaultProfile {
		offenses = append(offenses, clierr.Text("defaultProfile changed; <name> is the profile to make the default",
			clierr.Lead("; use: "), clierr.NewCommand("auth set-default-profile").Placeholder("<name>")))
	}
	// The setting decides whether the exec plugin reads its own login
	// entries, so a cached kubectl credential is judged against it, and
	// only a config write that moves the binding stamp can change it
	// without a reader serving a record against the old value. This
	// command writes the file as edited and moves no stamp.
	if before.TokenReuse != edited.TokenReuse {
		var state clierr.CommandWord = "off"
		if edited.TokenReuse {
			state = "on"
		}
		offenses = append(offenses, clierr.Text("tokenReuse changed", clierr.Lead("; use: "), clierr.NewCommand("config set-token-reuse").Word(state)))
	}
	// Whether recording is on is judged by the effective value: only the
	// exact text "false" turns it off, and an absent or invalid key leaves it
	// on. An edit that changes it would skip the deletion that
	// `telemetry off` performs, so it is refused.
	if wasOff, nowOff := telemetryOff(before), telemetryOff(edited); wasOff != nowOff {
		var state clierr.CommandWord = "on"
		if nowOff {
			state = "off"
		}
		offenses = append(offenses, clierr.Text("telemetry changed", clierr.Lead("; use: "), clierr.NewCommand("telemetry").Word(state)))
	}
	// The binding stamp is how a cache reader tells a load that was
	// overtaken from one that was not. Editing it by hand makes records
	// from before a login look current again, which is the stale-credential
	// case the stamp exists to close. It advances on its own.
	if before.BindingStamp != edited.BindingStamp {
		offenses = append(offenses, "bindingStamp changed (it advances on its own with any login or logout)")
	}
	// The transition id is what makes a recorded store change active.
	// Clearing it by hand abandons an old copy the change still has to
	// delete; setting it names a change that was never prepared.
	if before.CredentialTransitionID != edited.CredentialTransitionID {
		offenses = append(offenses, "credentialTransitionId changed (a credential store change clears it when it finishes)")
	}
	// The declaration is the store every reader of this directory opens.
	// Setting, changing or removing it by hand moves them to a store the
	// edit put nothing in: a stale token there is served, and a removed
	// declaration falls back to `auto` and a pin that may name the file
	// store. Only a login changes it, after its own credential is stored.
	if offense := credentialStoreOffense(before.CredentialStore, edited.CredentialStore); offense != "" {
		offenses = append(offenses, offense)
	}
	if len(offenses) == 0 {
		return nil
	}
	return clierr.New(clierr.CodeValidation, clierr.NoteOnce("config edit cannot change: "+strings.Join(offenses, "; ")))
}

// telemetryOff reports whether the config turns recording off.
func telemetryOff(c *config.Config) bool {
	return telemetry.ConfigSettingOf(c.Telemetry) == telemetry.ConfigOff
}
