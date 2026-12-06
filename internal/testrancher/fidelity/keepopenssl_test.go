package fidelity

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/testfs"
)

// keepOpensslStub stands in for openssl in a keep run that reaches the SAN
// check of prime_ip_san. The check pipes openssl s_client
// into openssl x509 and that into grep -q under set -o pipefail: a stub that
// SIGPIPE kills fails the try. The stub reads its standard input to the end
// before it writes: the s_client call then never writes into a pipe whose
// reader has exited. It writes the address of every slot on one line. grep -q
// matches a line only when the whole line has arrived, and the newline is the
// last byte the stub writes; grep -q then cannot exit while the stub still has
// output to write.
const keepOpensslStub = "#!/bin/sh\ncat >/dev/null\nprintf '%s\\n' 'IP Address:172.30.1.2, IP Address:172.30.2.2, IP Address:172.30.3.2, IP Address:172.30.4.2, IP Address:172.30.5.2, IP Address:172.30.6.2, IP Address:172.30.7.2, IP Address:172.30.8.2, IP Address:172.30.9.2'\n"

// lateSClientWrapper stands in for openssl in front of the stub at
// STUB_DIR/openssl-stub. The x509 call runs the stub, closes its own standard
// input and then creates STUB_DIR/x509.done. The s_client call waits for that
// file, at most 20 waits of 0.05 s, before it runs the stub. A stub that exits
// without reading its standard input has then always exited when the s_client
// call writes, as on a busy machine where the s_client call starts late. A
// stub that reads its standard input to the end keeps x509.done from
// appearing until the s_client call has written: the passing case waits all
// 20 times, about 1 s. On a host so loaded that the x509 call has not exited
// within the 20 waits, the s_client call writes while a stub that does not read
// its input is still running: the case then misses that stub and never fails.
const lateSClientWrapper = `#!/bin/sh
if [ "$1" = s_client ]; then
  n=0
  while [ ! -e "$STUB_DIR/x509.done" ] && [ "$n" -lt 20 ]; do
    sleep 0.05
    n=$((n + 1))
  done
  exec "$STUB_DIR/openssl-stub" "$@"
fi
"$STUB_DIR/openssl-stub" "$@"
status=$?
exec 0<&-
: > "$STUB_DIR/x509.done"
exit "$status"
`

// scriptSubnet matches the assignment of a slot's subnet in the script, not
// the assignment of a longer name that ends in SUBNET; the script names the
// oracle address of the slot ${SUBNET%.0/24}.2.
var scriptSubnet = regexp.MustCompile(`(^|[^A-Za-z0-9_])SUBNET="([0-9]+\.[0-9]+\.[0-9]+)\.0/24"`)

// scriptSubnetAssignment matches every plain assignment SUBNET=... in the
// script, quoted or not, with the same boundary before the name as
// scriptSubnet. An append (SUBNET+=) or a read builtin is not matched.
var scriptSubnetAssignment = regexp.MustCompile(`(^|[^A-Za-z0-9_])SUBNET=`)

// readScriptSubnets returns the number of SUBNET assignments in the lines, the
// number of them written as SUBNET="a.b.c.0/24", and the oracle address a.b.c.2
// of each of those, without repeats.
func readScriptSubnets(lines []string) (assignments, read int, addresses []string) {
	for _, line := range lines {
		assignments += len(scriptSubnetAssignment.FindAllString(line, -1))
		for _, m := range scriptSubnet.FindAllStringSubmatch(line, -1) {
			read++
			if !slices.Contains(addresses, m[2]+".2") {
				addresses = append(addresses, m[2]+".2")
			}
		}
	}
	return assignments, read, addresses
}

// TestReadScriptSubnetsCountsTheSameLines asserts that the two expressions
// agree on which lines assign SUBNET: a name that ends in SUBNET is in neither
// count, and a form the address read cannot parse is counted as an assignment
// only.
func TestReadScriptSubnetsCountsTheSameLines(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		lines       []string
		assignments int
		read        int
		addresses   []string
	}{
		{"one line per assignment", []string{`  SUBNET="172.30.2.0/24"`, `    SUBNET="172.30.3.0/24"`}, 2, 2, []string{"172.30.2.2", "172.30.3.2"}},
		{"after another assignment on the line", []string{`    2.16) HOST_PORT="8445"; SUBNET="172.30.3.0/24" ;;`}, 1, 1, []string{"172.30.3.2"}},
		{"a name that ends in SUBNET", []string{`  SUBNET="172.30.2.0/24"`, `  PRIME_SUBNET="10.9.0.0/24"`}, 1, 1, []string{"172.30.2.2"}},
		{"a name that ends in SUBNET at the start of a line", []string{`PRIME_SUBNET="10.9.0.0/24"`}, 0, 0, nil},
		{"an address with no quotes", []string{`  SUBNET=172.30.6.0/24`}, 1, 0, nil},
		{"an address from a variable", []string{`  SUBNET="${PREFIX}.0/24"`}, 1, 0, nil},
		{"the same address twice", []string{`  SUBNET="172.30.2.0/24"`, `  SUBNET="172.30.2.0/24"`}, 2, 2, []string{"172.30.2.2"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assignments, read, addresses := readScriptSubnets(tc.lines)
			assert.Equal(t, tc.assignments, assignments, "assignments")
			assert.Equal(t, tc.read, read, "read")
			assert.Equal(t, tc.addresses, addresses, "addresses")
		})
	}
}

// TestPrimeIPSANPassesOnItsFirstTryWithTheKeepStub asserts that prime_ip_san,
// run with the openssl stub that moveK3sImage installs, passes on its first
// try in three cases: with the s_client call writing only after the x509 call
// has exited, for the address of the first slot; fifty times with no forced
// order, for the same address; and once with no forced order for the address
// of every slot of the script. It asserts that the x509 call writes one line,
// the only form in which grep -q cannot exit before the stub's last write
// whatever the shell's printf does, and that moveK3sImage is the one function
// that replaces the openssl stub. A second try calls sleep, which the test
// turns into a failure.
func TestPrimeIPSANPassesOnItsFirstTryWithTheKeepStub(t *testing.T) {
	testfs.SkipOnWindows(t, "scripts/e2e-fidelity is a bash script")
	t.Parallel()
	fn := shellFunction(t, "prime_ip_san")
	k := newKeepRun(t, keepSlots[0])
	k.moveK3sImage()
	stub, err := os.ReadFile(filepath.Join(k.s.stubDir, "openssl"))
	require.NoError(t, err)

	assignments, read, every := readScriptSubnets(scriptLines(t))
	require.NotZero(t, read, "the scan finds the subnet of a slot of the script")
	require.Equal(t, assignments, read, "the scan reads every SUBNET= assignment of the script")
	first := []string{"172.30.1.2"}

	for _, tc := range []struct {
		name       string
		lateWriter bool
		addresses  []string
		runs       int
	}{
		{"the s_client call writes after the x509 call exited", true, first, 1},
		{"no forced order, the address of the first slot", false, first, 50},
		{"no forced order, every slot of the script", false, every, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			testfs.WriteExecutable(t, filepath.Join(dir, "curl"), []byte("#!/bin/sh\nexit 0\n"))
			if tc.lateWriter {
				testfs.WriteExecutable(t, filepath.Join(dir, "openssl-stub"), stub)
				testfs.WriteExecutable(t, filepath.Join(dir, "openssl"), []byte(lateSClientWrapper))
			} else {
				testfs.WriteExecutable(t, filepath.Join(dir, "openssl"), stub)
			}
			for _, address := range tc.addresses {
				for run := range tc.runs {
					code, stdout, stderr := runPrimeIPSAN(t, fn, dir, address)
					require.Equalf(t, 0, code, "address %s, run %d of %d: the check passes on its first try\nstdout: %s\nstderr: %s", address, run+1, tc.runs, stdout, stderr)
					require.Emptyf(t, stderr, "address %s, run %d of %d", address, run+1, tc.runs)
				}
			}
		})
	}

	t.Run("the x509 call writes one line", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		testfs.WriteExecutable(t, filepath.Join(dir, "openssl"), stub)
		cmd := exec.CommandContext(t.Context(), filepath.Join(dir, "openssl"), "x509", "-noout", "-ext", "subjectAltName")
		cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
		out, err := cmd.Output()
		require.NoError(t, err)
		assert.Equal(t, 1, strings.Count(string(out), "\n"), "the output has one line: %q", out)
		assert.True(t, strings.HasSuffix(string(out), "\n"), "the newline is the last byte: %q", out)
	})

	t.Run("moveK3sImage is the one function that replaces the openssl stub", func(t *testing.T) {
		t.Parallel()
		var replacers []string
		for file, src := range readTestSources(t) {
			found, err := functionsReplacingOpenssl(file, src)
			require.NoError(t, err)
			replacers = append(replacers, found...)
		}
		assert.Equal(t, []string{"moveK3sImage"}, replacers,
			"a function that replaces the openssl stub needs this test to run its stub through prime_ip_san")
	})
}

// functionsReplacingOpenssl returns the declarations of the file whose code
// calls replaceStub with the name "openssl", or with a first argument that is
// not a string literal: a name the scan cannot read counts as openssl. A raw
// string literal is read as its text. A function literal counts for the
// declaration that holds it: the function, or the first variable of a
// package-level declaration. A use of replaceStub that is not a call counts as
// a replacement of openssl.
func functionsReplacingOpenssl(file, src string) ([]string, error) {
	parsed, err := parser.ParseFile(token.NewFileSet(), file, src, 0)
	if err != nil {
		return nil, err
	}
	var found []string
	for _, d := range parsed.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body != nil && d.Name.Name != "replaceStub" && callsReplaceStubForOpenssl(d.Body) {
				found = append(found, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				if value, ok := spec.(*ast.ValueSpec); ok && callsReplaceStubForOpenssl(value) {
					found = append(found, value.Names[0].Name)
				}
			}
		}
	}
	return found, nil
}

// callsReplaceStubForOpenssl reports whether the node holds a call of
// replaceStub whose first argument is "openssl" or cannot be read, or a use of
// replaceStub that is not a call (a function value or a method expression): the
// scan cannot read the name such a use passes.
func callsReplaceStubForOpenssl(node ast.Node) bool {
	replaces := false
	called := map[ast.Expr]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			called[call.Fun] = true
		}
		return true
	})
	ast.Inspect(node, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && sel.Sel.Name == "replaceStub" && !called[sel] {
			replaces = true
			return true
		}
		call, ok := n.(*ast.CallExpr)
		if !ok || calledName(call) != "replaceStub" || len(call.Args) == 0 {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			replaces = true
			return true
		}
		if name, err := strconv.Unquote(lit.Value); err != nil || name == "openssl" {
			replaces = true
		}
		return true
	})
	return replaces
}

// TestFunctionsReplacingOpensslReadsEveryForm asserts that the scan names a
// declaration for each form of a call that can replace the openssl stub, and
// none for a call of another stub, another function or no call.
func TestFunctionsReplacingOpensslReadsEveryForm(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		src  string
		want []string
	}{
		{"a quoted name", `func a(s *scenario) { s.replaceStub("openssl", nil) }`, []string{"a"}},
		{"a raw string name", "func a(s *scenario) { s.replaceStub(`openssl`, nil) }", []string{"a"}},
		{"a name in a variable", `func a(s *scenario, n string) { s.replaceStub(n, nil) }`, []string{"a"}},
		{"a name joined from parts", `func a(s *scenario) { s.replaceStub("open"+"ssl", nil) }`, []string{"a"}},
		{"a function literal in a function", `func a(s *scenario) { func() { s.replaceStub("openssl", nil) }() }`, []string{"a"}},
		{"a function literal in a package variable", `var f = func(s *scenario) { s.replaceStub("openssl", nil) }`, []string{"f"}},
		{"a function literal in a variable of a group", "var (\n\tg = 1\n\tf = func(s *scenario) { s.replaceStub(`openssl`, nil) }\n)", []string{"f"}},
		{"a function value", `func a(s *scenario) { f := s.replaceStub; f("openssl", nil) }`, []string{"a"}},
		{"a function value passed on", `func a(s *scenario) { use(s.replaceStub) }`, []string{"a"}},
		{"a method expression", `func a() { f := (*scenario).replaceStub; _ = f }`, []string{"a"}},
		{"a function value in a package variable", `var f = scenarioReplace.replaceStub`, []string{"f"}},
		{"another stub, quoted", `func a(s *scenario) { s.replaceStub("curl", nil) }`, nil},
		{"another stub, raw string", "func a(s *scenario) { s.replaceStub(`curl`, nil) }", nil},
		{"another stub in a package variable", `var f = func(s *scenario) { s.replaceStub("curl", nil) }`, nil},
		{"a call of another function", `func a(s *scenario) { s.other("openssl") }`, nil},
		{"a package variable with no call", `var f = func(s *scenario) { s.other() }`, nil},
		{"no call", `func a() {}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			found, err := functionsReplacingOpenssl("fixture.go", "package fidelity\n\n"+tc.src+"\n")
			require.NoError(t, err)
			assert.Equal(t, tc.want, found)
		})
	}
}

// runPrimeIPSAN runs prime_ip_san from the script once for the address, with
// the stubs in dir first on PATH. sleep is a shell function that ends the run
// with exit code 3. The script calls sleep only after a failed try; a call
// means the first try failed.
func runPrimeIPSAN(t *testing.T, fn, dir, address string) (code int, stdout, stderr string) {
	t.Helper()
	program := "set -euo pipefail\n" +
		"sleep() { echo \"prime_ip_san tried again\" >&2; exit 3; }\n" +
		"BASE_URL=https://127.0.0.1:1 DIAL_ADDR=127.0.0.1 HOST_PORT=1 ORACLE_IP=" + address + "\n" +
		fn +
		"prime_ip_san\n"
	cmd := exec.CommandContext(t.Context(), "bash", "-c", program)
	cmd.Env = []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"), "STUB_DIR=" + dir}
	var out, errOut strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	if err := cmd.Run(); err != nil {
		exitErr, ok := errors.AsType[*exec.ExitError](err)
		require.Truef(t, ok, "running prime_ip_san: %v", err)
		code = exitErr.ExitCode()
	}
	return code, out.String(), errOut.String()
}
