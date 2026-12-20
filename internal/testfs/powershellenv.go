package testfs

import (
	"strings"
	"testing"
)

// cacheVariable names the variable that sets the directory PowerShell 7 uses
// for its cache on macOS and Linux.
const cacheVariable = "XDG_CACHE_HOME"

// PowerShellEnv returns a copy of env with XDG_CACHE_HOME set to a new
// temporary directory of the test, replacing any entry of that name. A test
// that starts pwsh or powershell takes its environment from this function,
// called once with the test's own t. PowerShell 7 writes a startup profile
// cache under $XDG_CACHE_HOME/powershell (~/.cache/powershell by default);
// processes that start together rewrite one shared file, and a damaged file
// then breaks every later PowerShell start on the machine. A directory for
// each test keeps tests apart from each other and from the user's cache.
// Names are compared without regard to case on Windows, where the environment
// is case-insensitive. PowerShell keeps its cache elsewhere there and ignores
// the entry.
func PowerShellEnv(tb testing.TB, env []string) []string {
	tb.Helper()
	out := make([]string, 0, len(env)+1)
	for _, entry := range env {
		if !isEnvVariable(entry, cacheVariable) {
			out = append(out, entry)
		}
	}
	return append(out, cacheVariable+"="+tb.TempDir())
}

// isEnvVariable reports whether the entry (name=value) has the given name.
// The name ends at the first equals sign after the first character: =C:=C:\dir
// has the name =C:.
func isEnvVariable(entry, name string) bool {
	got := entry
	if i := strings.IndexByte(entry[min(1, len(entry)):], '='); i >= 0 {
		got = entry[:i+1]
	}
	if OnWindows() {
		return strings.EqualFold(got, name)
	}
	return got == name
}
