package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pathFlag says how the refusal of a flag that reads a file is asserted when
// the path cannot be read. A secret typed in place of a path names no file;
// the refusal never has the path: it names the flag, or the flag and the
// position of the argument, and gives the reason the operating system gives.
type pathFlag struct {
	// sweep is set when
	// TestEveryCommandWithAFileFlagRefusesAnUnreadablePathWithoutIt runs every
	// command that declares the flag with the canary as its path, and asserts
	// the refusal starts with message.
	sweep   bool
	message string
	// rows says where the rows of the secret input table are for a flag with
	// no sweep: each command that declares the flag has a row whose message says
	// the file cannot be read or does not exist.
	rows string
	// unread is the reason a flag that names a file does not read it.
	unread string
}

// pathFlags has one entry, under the flag's name, for each flag that reads a
// file or names one.
var pathFlags = map[string]pathFlag{
	"filename":      {sweep: true, message: "--filename cannot be read: "},
	"patch-file":    {sweep: true, message: "--patch-file cannot be read: "},
	"values":        {sweep: true, message: "the 1st --values cannot be read: "},
	"from-env-file": {rows: "the rows of create secret for a --from-env-file that is the canary"},
	"from-file":     {rows: "the rows of create secret, create cloud-credential and patch cloud-credential"},
	"cacert":        {rows: "the rows of auth login, auth get-token and auth set-server-ca for a --cacert that is the canary"},
	"cacerts":       {rows: "the row of token for a --cacerts that is the canary"},
	"output-file":   {unread: "the file is created for the output and never read"},
}

// pathPlaceholder matches the placeholder a flag's description puts in
// backquotes when the flag takes a path: file, path, field=path, [key=]path.
var pathPlaceholder = regexp.MustCompile("`[^`]*(file|path)`")

// readsAFile reports whether the flag takes the path of a file: its
// description names the value `file` or `path`, or its name ends in file or
// starts with cacert.
func readsAFile(f runtime.ArgSpec) bool {
	return pathPlaceholder.MatchString(f.Desc) || strings.HasSuffix(f.Name, "file") || strings.HasPrefix(f.Name, "cacert")
}

// flagValueIsCanary reports whether the word after --flag in argv is the
// canary, or a key=canary pair.
func flagValueIsCanary(argv []string, flag, canary string) bool {
	for i, word := range argv[:max(len(argv)-1, 0)] {
		if word == "--"+flag && (argv[i+1] == canary || strings.HasSuffix(argv[i+1], "="+canary)) {
			return true
		}
	}
	return false
}

// refusesAnUnreadablePath reports whether row, a row of the secret input table
// for the command, gives the flag the canary as its value and asserts that the
// refusal says the file cannot be read or does not exist.
func refusesAnUnreadablePath(row secretRow, command, flag string) bool {
	if !strings.HasPrefix(strings.Join(row.argv, " "), command+" ") || !flagValueIsCanary(row.argv, flag, cmp.Or(row.canary, secretCanary)) {
		return false
	}
	return strings.Contains(row.message, "cannot be read") || strings.Contains(row.message, "does not exist")
}

// typedPathGaps returns one problem for each flag of a command in cmds that
// reads a file and has no entry in flags, for each flag with rows and a command
// that has no row in rows, for each entry that no command declares, and for
// each entry that does not have exactly one of sweep, rows and unread.
func typedPathGaps(cmds []runtime.Descriptor, flags map[string]pathFlag, rows []secretRow) []string {
	var problems []string
	declared := map[string]bool{}
	for _, d := range cmds {
		for _, f := range d.Flags {
			if !readsAFile(f) {
				continue
			}
			declared[f.Name] = true
			entry, listed := flags[f.Name]
			switch {
			case !listed:
				problems = append(problems, "flag --"+f.Name+" of "+d.Name+" reads a file and has no entry in pathFlags: add an entry with a sweep, with rows for a path that cannot be read, or with the reason the flag does not read the file")
			case entry.rows != "" && !slices.ContainsFunc(rows, func(r secretRow) bool { return refusesAnUnreadablePath(r, d.Name, f.Name) }):
				problems = append(problems, d.Name+" declares --"+f.Name+" and has no row in secretRows for a path that is the canary and cannot be read")
			}
		}
	}
	for name, entry := range flags {
		set := 0
		for _, on := range []bool{entry.sweep, entry.rows != "", entry.unread != ""} {
			if on {
				set++
			}
		}
		switch {
		case !declared[name]:
			problems = append(problems, "pathFlags has an entry for --"+name+", which no command declares as a flag that reads a file")
		case set != 1:
			problems = append(problems, "the entry for --"+name+" in pathFlags must have exactly one of sweep, rows and unread")
		case entry.sweep && entry.message == "":
			problems = append(problems, "the entry for --"+name+" in pathFlags has a sweep and no message")
		}
	}
	slices.Sort(problems)
	return problems
}

// TestEveryFlagThatReadsAFileIsListedWithItsUnreadablePathRows asserts that
// every flag of the command tree that reads a file has an entry in pathFlags,
// that each command with a flag that has no sweep has a row in the secret input
// table for a path that is the canary and cannot be read, and that no entry is
// stale. A new flag that reads a file, or a new command with --from-file or
// --cacert, fails the test until it has its rows.
func TestEveryFlagThatReadsAFileIsListedWithItsUnreadablePathRows(t *testing.T) {
	t.Parallel()
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	var cmds []runtime.Descriptor
	for _, c := range wr.reg.Commands() {
		cmds = append(cmds, c.Describe())
	}
	rows := secretRows()
	assert.Empty(t, typedPathGaps(cmds, pathFlags, rows))

	with := func(d runtime.Descriptor, flag runtime.ArgSpec) []runtime.Descriptor {
		d.Flags = append(slices.Clone(d.Flags), flag)
		return append(slices.Clone(cmds), d)
	}
	assert.Equal(t, []string{"flag --certs-file of create x reads a file and has no entry in pathFlags: add an entry with a sweep, with rows for a path that cannot be read, or with the reason the flag does not read the file"},
		typedPathGaps(with(runtime.Descriptor{Name: "create x"}, runtime.ArgSpec{Name: "certs-file", Type: "string"}), pathFlags, rows), "a new flag whose name ends in file")
	assert.Equal(t, []string{"flag --bundle of create x reads a file and has no entry in pathFlags: add an entry with a sweep, with rows for a path that cannot be read, or with the reason the flag does not read the file"},
		typedPathGaps(with(runtime.Descriptor{Name: "create x"}, runtime.ArgSpec{Name: "bundle", Type: "string", Desc: "the CA `path`"}), pathFlags, rows), "a new flag whose description names a path")
	assert.Equal(t, []string{"create x declares --from-file and has no row in secretRows for a path that is the canary and cannot be read"},
		typedPathGaps(with(runtime.Descriptor{Name: "create x"}, runtime.ArgSpec{Name: "from-file", Type: "stringSlice"}), pathFlags, rows), "a new command with --from-file and no row")
	assert.Equal(t, []string{
		"create secret declares --from-env-file and has no row in secretRows for a path that is the canary and cannot be read",
		"create secret declares --from-file and has no row in secretRows for a path that is the canary and cannot be read",
	},
		typedPathGaps(cmds, pathFlags, slices.DeleteFunc(slices.Clone(rows), func(r secretRow) bool {
			return strings.HasPrefix(strings.Join(r.argv, " "), "create secret ") && strings.Contains(r.message, "cannot be read")
		})), "create secret without its rows")
	assert.Equal(t, []string{"auth set-server-ca declares --cacert and has no row in secretRows for a path that is the canary and cannot be read"},
		typedPathGaps(cmds, pathFlags, slices.DeleteFunc(slices.Clone(rows), func(r secretRow) bool {
			return strings.HasPrefix(strings.Join(r.argv, " "), "auth set-server-ca ") && strings.Contains(r.message, "cannot be read")
		})), "auth set-server-ca without its row")
	otherValue := slices.Clone(rows)
	for i, r := range otherValue {
		if strings.HasPrefix(strings.Join(r.argv, " "), "auth set-server-ca ") && flagValueIsCanary(r.argv, "cacert", cmp.Or(r.canary, secretCanary)) {
			r.argv = slices.Replace(slices.Clone(r.argv), slices.Index(r.argv, "--cacert")+1, slices.Index(r.argv, "--cacert")+2, "good.pem")
			otherValue[i] = r
		}
	}
	assert.Equal(t, []string{"auth set-server-ca declares --cacert and has no row in secretRows for a path that is the canary and cannot be read"},
		typedPathGaps(cmds, pathFlags, otherValue), "a row whose --cacert value is not the canary")
	stale := maps.Clone(pathFlags)
	stale["gone-file"] = pathFlag{unread: "the reason"}
	assert.Equal(t, []string{"pathFlags has an entry for --gone-file, which no command declares as a flag that reads a file"}, typedPathGaps(cmds, stale, rows), "a stale entry")
	noMessage := maps.Clone(pathFlags)
	noMessage["filename"] = pathFlag{sweep: true}
	assert.Equal(t, []string{"the entry for --filename in pathFlags has a sweep and no message"}, typedPathGaps(cmds, noMessage, rows), "a sweep with no message")
}

// patchRefusals are the patch commands of the kinds the CLI does not change,
// with the start of the refusal each gives before it reads the patch file; the
// path is never used.
var patchRefusals = map[string]string{
	"patch role":                     "role: patch is not supported",
	"patch rolebinding":              "rolebinding: patch is not supported",
	"patch clusterrole":              "clusterrole: patch is not supported",
	"patch clusterrolebinding":       "clusterrolebinding: patch is not supported",
	"patch authconfig":               "authconfig: patch is not supported",
	"patch etcd-snapshot":            "etcd-snapshot: patch is not supported",
	"patch clusterrepo":              "clusterrepo: patch is not supported",
	"patch app":                      "app: patch is not supported",
	"patch operation":                "operation: patch is not supported",
	"patch uiplugin":                 "uiplugin: patch is not supported",
	"patch management-token":         "management-token: patch is not supported",
	"patch management-node":          "management-node: patch is not supported",
	"patch clusterregistrationtoken": "clusterregistrationtoken is read-only",
}

// TestNoFlagThatReadsAFileIsPublicData asserts no flag of pathFlags is marked
// public data in secretValueFlags: the path a flag names may be a pasted
// secret; the flag follows the rules of a flag that may carry one.
func TestNoFlagThatReadsAFileIsPublicData(t *testing.T) {
	t.Parallel()
	for name := range pathFlags {
		assert.NotEqual(t, secretKindPublic, secretValueFlags[name].kind, "--%s reads a file and its path may be a pasted secret", name)
	}
}

// pathSweepLine is the command line that gives the flag of d the canary as a
// path: the name of the command, its required arguments and flags, the target
// cluster and namespace when it takes them, --dry-run for a mutating command,
// and the flag.
func pathSweepLine(d runtime.Descriptor, flag string) []string {
	args, flags := requiredWords(d, flag, -1)
	line := slices.Concat(strings.Fields(d.Name), args, flags)
	has := func(name string) bool {
		return slices.ContainsFunc(d.Flags, func(f runtime.ArgSpec) bool { return f.Name == name })
	}
	for _, f := range []struct{ name, value string }{{"cluster", "c-x"}, {"namespace", "default"}} {
		if has(f.name) && !slices.Contains(line, "--"+f.name) {
			line = append(line, "--"+f.name, f.value)
		}
	}
	if d.CommandType == runtime.Mutating {
		line = append(line, "--dry-run")
	}
	return append(line, "--"+flag, secretCanary)
}

// TestEveryCommandWithAFileFlagRefusesAnUnreadablePathWithoutIt asserts, for
// every command that declares a flag of pathFlags that has a sweep, that the
// canary typed as the path of a file that does not exist is refused with
// VALIDATION and the message of the flag. The message names the flag (and the
// position of the argument for a repeated flag) and gives the reason the
// operating system gives. The canary is in none of stdout, stderr and the
// error. Not parallel: it sets the process environment and the captured
// command line.
func TestEveryCommandWithAFileFlagRefusesAnUnreadablePathWithoutIt(t *testing.T) {
	restoreRawArgv(t)
	secretServer(t, nil, secretBearer)
	wr, err := buildWiredRegistry("v-test")
	require.NoError(t, err)
	ran := map[string]int{}
	patched := map[string]bool{}
	for _, c := range wr.reg.Commands() {
		d := c.Describe()
		for _, f := range d.Flags {
			entry := pathFlags[f.Name]
			if !entry.sweep {
				continue
			}
			ran[f.Name]++
			patched[d.Name] = patched[d.Name] || f.Name == "patch-file"
			t.Run(f.Name+"/"+d.Name, func(t *testing.T) {
				argv := append([]string{"-o", "json"}, pathSweepLine(d, f.Name)...)
				stdout, stderr, code := runWithStdin(t, argv, "")
				assertNoCanary(t, secretCanary, map[string]string{"stdout": stdout, "stderr": stderr})
				require.NotZero(t, code, "stdout: %s stderr: %s", stdout, stderr)
				ce := renderedError(t, "json", stderr)
				assert.Equal(t, string(clierr.CodeValidation), ce.Code, "stderr: %s", stderr)
				want := entry.message
				if refusal, refused := patchRefusals[d.Name]; refused && f.Name == "patch-file" {
					want = refusal
				}
				assert.True(t, strings.HasPrefix(ce.Message, want), "message %q does not start with %q", ce.Message, want)
				assertNoCanary(t, secretCanary, map[string]string{"message": ce.Message, "hint": ce.Hint})
			})
		}
	}
	for name, entry := range pathFlags {
		if entry.sweep {
			assert.NotZero(t, ran[name], "a command that declares --%s ran", name)
		}
	}
	assert.GreaterOrEqual(t, ran["patch-file"], 70, "the patch commands ran")
	for command := range patchRefusals {
		assert.True(t, patched[command], "patchRefusals has an entry for %s, which declares no --patch-file", command)
	}
}

// missingFileReason is the reason the operating system gives for the canary
// as a path that is no file.
var missingFileReason = sync.OnceValue(func() string {
	_, err := os.ReadFile(secretCanary)
	pe, ok := errors.AsType[*fs.PathError](err)
	if !ok {
		panic("reading the canary as a path gave " + fmt.Sprint(err))
	}
	return pe.Err.Error()
})

// connectingPathRows are the rows of the secret input table for the CA a
// command that connects trusts, when the file of the path cannot be read: the
// path is in RANCHER_CLI_CACERT or in the CA a profile saves. The path is the
// canary, because a secret pasted in place of a path names no file. Each row
// asserts the refusal is VALIDATION with the whole text: where the CA came
// from, the reason the operating system gives and what to change, and never the
// path. The name of a row starts with the reader of the CA it reaches, a row of
// caReaders in test/conformance/careads_test.go.
func connectingPathRows() []secretRow {
	c := secretCanary
	reason := missingFileReason()
	variableText := "RANCHER_CLI_CACERT cannot be read: " + reason + "; unset it, or set it to the path of a file with the server's CA certificate"
	profileText := "the CA of profile 'x' cannot be read: " + reason + "; restore the file, or replace the CA saved for the profiles at its server; " +
		config.CAFileMeaning + "; run: rancher auth set-server-ca 'x' --cacert <file>"
	var rows []secretRow
	for _, line := range []struct{ reader, name, argv string }{
		{"internal/cli/engine.go:Root", "get configmap, the root client of the command factory", "get configmap app --cluster c-x --namespace default"},
		{"internal/client/kube/restconfig.go:RESTConfig", "access clusters, the REST config of a cluster", "access clusters"},
		{"internal/client/kube/restconfig.go:RESTConfig", "auth status, the preflight", "auth status"},
	} {
		rows = append(rows,
			secretRow{env: config.EnvCACert, name: line.reader + ": " + line.name + ": the variable is a path that is the canary", argv: strings.Fields(line.argv),
				setEnv: map[string]string{config.EnvCACert: c}, code: string(clierr.CodeValidation), message: variableText},
			secretRow{env: config.EnvCACert, name: line.reader + ": " + line.name + ": the CA a profile saves is a path that is the canary", argv: strings.Fields(line.argv),
				setEnv: map[string]string{config.EnvCACert: ""}, stored: &secretStored{url: "{url}", ca: c}, code: string(clierr.CodeValidation), message: profileText},
		)
	}
	return rows
}

// TestAConnectingCommandRefusesAnUnreadableCAWithTheTextOfItsSource asserts,
// for the commands that reach each reader of the CA in this package, that a CA
// file that cannot be read from the variable or from the CA a profile saves is
// refused with VALIDATION and one text: where the CA came from, the reason the
// operating system gives and what to change, with the path in no output. Not
// parallel: it sets the process environment and the captured command line.
func TestAConnectingCommandRefusesAnUnreadableCAWithTheTextOfItsSource(t *testing.T) {
	restoreRawArgv(t)
	for _, row := range connectingPathRows() {
		t.Run(row.name, func(t *testing.T) {
			stdout, stderr, code := runSecretRow(t, row)
			assertNoCanary(t, secretCanary, map[string]string{"stdout": stdout, "stderr": stderr})
			require.NotZero(t, code, "stdout: %s stderr: %s", stdout, stderr)
			ce := renderedError(t, "json", stderr)
			assert.Equal(t, row.code, ce.Code)
			assert.Equal(t, row.message, withoutRunDirectory(ce.Message))
			assert.Empty(t, ce.Hint, "no hint: the fix is not one command with every value known")
		})
	}
}
