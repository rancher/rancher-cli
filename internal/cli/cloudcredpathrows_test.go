package cli

import (
	"cmp"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
)

// cloudCredentialPathRows are the rows of the secret input table for the paths
// of --from-file on create cloud-credential and patch cloud-credential. The
// path is the canary, because a secret pasted in place of a path is a
// well-formed argument that names a file that does not exist. Each row asserts
// that the refusal names the argument by its position and never the path. The
// rows cover a read that fails, a file that is not UTF-8 text, a file whose
// single-line value has a line break or white space at an end, and a file that
// is not a kubeconfig. The rows for a Harvester file trimmed of white space
// assert that the warning for the trimmed value does not name the path.
func cloudCredentialPathRows() []secretRow {
	c := secretCanary
	validation := string(clierr.CodeValidation)
	line := func(l string, more ...string) []string { return append(strings.Fields(l), more...) }
	const (
		create    = "create cloud-credential amazonec2 x --dry-run --set accessKey=a"
		patch     = "patch cloud-credential cc-abcde --dry-run"
		twoCreate = "create cloud-credential twosecrets x --dry-run --set user=u"
		harvester = "create cloud-credential harvester x --dry-run"
	)
	type command struct {
		name, amazon, two, kube string
		stub, twoStub, kubeStub secretStub
	}
	commands := []command{
		{name: "create", amazon: create, two: twoCreate, kube: harvester,
			stub: ccStubWith(ccOptions{}, ccNorman{}, new([]string), false), twoStub: ccStubWith(ccOptions{}, ccNorman{}, new([]string), false), kubeStub: ccStubWith(ccOptions{}, ccNorman{}, new([]string), false)},
		{name: "patch", amazon: patch, two: patch, kube: patch,
			stub:     ccStubWith(ccOptions{stored: true}, ccNorman{}, new([]string), false),
			twoStub:  ccStubWith(ccOptions{stored: true, storedDriver: "twosecrets"}, ccNorman{}, new([]string), false),
			kubeStub: ccStubWith(ccOptions{stored: true, storedDriver: "harvester"}, ccNorman{}, new([]string), false)},
	}
	utf16 := "\xff\xfea\x00"
	const kubeconfig = "apiVersion: v1\nclusters:\n- name: c\n"
	var rows []secretRow
	for _, cmd := range commands {
		prefix := cmd.name + " cloud-credential: "
		rows = append(rows,
			secretRow{flag: "from-file", name: prefix + "a missing path that is the canary", argv: line(cmd.amazon, "--from-file", "secretKey="+c), stub: cmd.stub,
				code: validation, message: "the 1st --from-file cannot be read: "},
			secretRow{flag: "from-file", name: prefix + "a directory that is the canary", argv: line(cmd.amazon, "--from-file", "secretKey="+c), dirs: []string{c}, stub: cmd.stub,
				code: validation, message: "the 1st --from-file cannot be read: "},
			secretRow{flag: "from-file", name: prefix + "the second path is the canary and the first is a file", argv: line(cmd.two, "--from-file", "keyOne=ok.txt", "--from-file", "keyTwo="+c),
				files: map[string]string{"ok.txt": "v\n"}, stub: cmd.twoStub, code: validation, message: "the 2nd --from-file cannot be read: "},
			secretRow{flag: "from-file", name: prefix + "a file named the canary that is not UTF-8 text", argv: line(cmd.amazon, "--from-file", "secretKey="+c),
				files: map[string]string{c: utf16}, stub: cmd.stub, code: validation, message: "the value of secretKey read from the file of the 1st --from-file is not UTF-8 text"},
			secretRow{flag: "from-file", name: prefix + "a file named the canary that has a line break", argv: line(cmd.amazon, "--from-file", "secretKey="+c),
				files: map[string]string{c: "one\ntwo\n"}, stub: cmd.stub, code: validation, message: "the value of secretKey holds a line break"},
			secretRow{flag: "from-file", name: prefix + "a file named the canary that ends in white space", argv: line(cmd.amazon, "--from-file", "secretKey="+c),
				files: map[string]string{c: "abc \n"}, stub: cmd.stub, code: validation, message: "Rancher removes leading and trailing white space from secretKey"},
			secretRow{flag: "from-file", name: prefix + "a Harvester file named the canary that is trimmed of white space", argv: line(cmd.kube, "--from-file", "kubeconfigContent="+c),
				files: map[string]string{c: kubeconfig + "\n\n"}, stub: cmd.kubeStub, noRefusal: true, instead: "was trimmed of white space", reaches: true},
			secretRow{flag: "from-file", name: prefix + "stdin that is not UTF-8 text and has the canary", argv: line(cmd.amazon, "--from-file", "secretKey=-"),
				stdin: utf16 + c, stub: cmd.stub, code: validation, message: "the value of secretKey read from stdin is not UTF-8 text"},
			secretRow{flag: "from-file", name: prefix + "a Harvester file named the canary that is not a kubeconfig", argv: line(cmd.kube, "--from-file", "kubeconfigContent="+c),
				files: map[string]string{c: "not a kubeconfig\n"}, stub: cmd.kubeStub, code: validation, message: "the file of the 1st --from-file for kubeconfigContent is not a kubeconfig"},
			secretRow{flag: "from-file", name: prefix + "Harvester stdin that is the canary and is not a kubeconfig", argv: line(cmd.kube, "--from-file", "kubeconfigContent=-"),
				stdin: c, stub: cmd.kubeStub, code: validation, message: "the value read from stdin for kubeconfigContent is not a kubeconfig"},
		)
	}
	return rows
}

// canaryIsFromFilePath reports whether the canary is the path of a --from-file
// argument in argv: the whole value, or the part after the equals sign of a
// field=path or key=path value.
func canaryIsFromFilePath(argv []string, canary string) bool {
	for i, word := range argv[:max(len(argv)-1, 0)] {
		if word == "--from-file" && (argv[i+1] == canary || strings.HasSuffix(argv[i+1], "="+canary)) {
			return true
		}
	}
	return false
}

// fromFileUnreadableGaps returns one problem for each command in commands that
// has no row in rows for a path that cannot be read: a row for the flag
// from-file whose command line starts with the name of the command, whose
// canary is the path of a --from-file argument, and whose message says the
// argument cannot be read.
func fromFileUnreadableGaps(commands []string, rows []secretRow) []string {
	var problems []string
	for _, name := range commands {
		covered := slices.ContainsFunc(rows, func(r secretRow) bool {
			return r.flag == "from-file" && strings.HasPrefix(strings.Join(r.argv, " "), name+" ") &&
				canaryIsFromFilePath(r.argv, cmp.Or(r.canary, secretCanary)) && strings.Contains(r.message, "cannot be read")
		})
		if !covered {
			problems = append(problems, name+" declares --from-file and has no row in secretRows for a path that is the canary and cannot be read")
		}
	}
	return problems
}

// TestEveryCommandWithFromFileHasAnUnreadablePathRow asserts that every command
// that declares --from-file has a row in the secret input table whose path is
// the canary and cannot be read. A command that reads a secret from a file
// cannot name the path in that refusal without failing a row. The commands are
// those commandsDeclaringFromFile returns, which it requires to be the keys of
// fromFileCommandRows. This test also asserts that fromFileUnreadableGaps
// reports a command with no such row.
func TestEveryCommandWithFromFileHasAnUnreadablePathRow(t *testing.T) {
	t.Parallel()
	declaring := commandsDeclaringFromFile(t)
	rows := secretRows()
	assert.Empty(t, fromFileUnreadableGaps(declaring, rows))

	without := func(drop func(secretRow) bool) []secretRow { return slices.DeleteFunc(slices.Clone(rows), drop) }
	assert.Equal(t, []string{"patch cloud-credential declares --from-file and has no row in secretRows for a path that is the canary and cannot be read"},
		fromFileUnreadableGaps(declaring, without(func(r secretRow) bool {
			return strings.HasPrefix(strings.Join(r.argv, " "), "patch cloud-credential ") && strings.Contains(r.message, "cannot be read")
		})), "a command whose rows were removed")
	assert.NotEmpty(t, fromFileUnreadableGaps(append(slices.Clone(declaring), "create future"), rows), "a new command with the flag and no row")

	otherPlace := secretRow{flag: "from-file", name: "the canary is a --set value", argv: strings.Fields("patch cloud-credential cc-abcde --dry-run --set accessKey=" + secretCanary),
		code: string(clierr.CodeValidation), message: "the 1st --from-file cannot be read: "}
	assert.Equal(t, []string{"patch cloud-credential declares --from-file and has no row in secretRows for a path that is the canary and cannot be read"},
		fromFileUnreadableGaps(declaring, append(without(func(r secretRow) bool {
			return strings.HasPrefix(strings.Join(r.argv, " "), "patch cloud-credential ") && strings.Contains(r.message, "cannot be read")
		}), otherPlace)), "a row whose canary is not the path of a --from-file argument")
	assert.NotEmpty(t, fromFileUnreadableGaps([]string{"create secret"}, without(func(r secretRow) bool {
		return strings.HasPrefix(strings.Join(r.argv, " "), "create secret ") && strings.Contains(r.message, "cannot be read")
	})), "create secret without its rows")
}
