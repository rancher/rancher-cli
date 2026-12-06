package resources

import (
	"fmt"
	"io/fs"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pathCanary is a value no refusal of a file that cannot be read may show: a
// secret pasted in place of the path.
const pathCanary = "s3cretpath9"

// unreadableSource is the file source of a machine where every file fails to
// open with the reason, as a missing file or a denied one does.
type unreadableSource struct{ reason error }

func (s unreadableSource) Read(path string) ([]byte, error) {
	return nil, &fs.PathError{Op: "open", Path: path, Err: s.reason}
}

// TestCreateUnreadableManifestNamesTheFlagNotThePath asserts the refusal of a
// manifest that cannot be read is VALIDATION, names --filename and gives the
// reason the operating system gives, and has no part of the path in its message
// or in any printing of the error. A path of - is stdin and has no reason.
func TestCreateUnreadableManifestNamesTheFlagNotThePath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, path, want string }{
		{"a path that is the canary", pathCanary, "--filename cannot be read: the reason"},
		{"a directory path", "dir/" + pathCanary + ".yaml", "--filename cannot be read: the reason"},
		{"stdin", "-", "cannot read stdin for --filename"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fac := &recFactory{client: &createClient{}, resolve: map[string]string{"prod": "c-abc"}}
			cmd := NewCreate(fac, unreadableSource{reason: fmt.Errorf("the reason")})
			_, _, err := planCreate(t, cmd, input{s: map[string]string{"filename": tc.path, "cluster": "prod"}})
			requireValidation(t, err)
			require.EqualError(t, err, tc.want)
			assert.NotContains(t, fmt.Sprintf("%v %+v %#v", err, err, err), pathCanary)
		})
	}
}

// TestPatchUnreadablePatchFileNamesTheFlagNotThePath asserts the refusal of a
// patch file that cannot be read is VALIDATION, names --patch-file and gives
// the reason the operating system gives, and has no part of the path. A path of
// - is stdin and has no reason.
func TestPatchUnreadablePatchFileNamesTheFlagNotThePath(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, path, want string }{
		{"a path that is the canary", pathCanary, "--patch-file cannot be read: the reason"},
		{"stdin", "-", "cannot read stdin for --patch-file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fac := &recFactory{client: &patchClient{obj: objFromJSON(t, configMapJSON)}, resolve: map[string]string{"prod": "c-abc"}}
			cmd := NewPatch(mustKind(t, "configmap"), fac, unreadableSource{reason: fmt.Errorf("the reason")})
			_, _, err := planPatch(t, cmd, input{args: []string{"app"}, s: map[string]string{"cluster": "prod", "namespace": "default", "patch-file": tc.path}})
			requireValidation(t, err)
			require.EqualError(t, err, tc.want)
			assert.NotContains(t, fmt.Sprintf("%v %+v %#v", err, err, err), pathCanary)
		})
	}
}
