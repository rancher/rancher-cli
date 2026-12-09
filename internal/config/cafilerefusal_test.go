package config

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/remedytest"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCAFileRefusalSaysTheSourceTheReasonAndWhatToChange asserts the refusal of
// a CA file that cannot be read is VALIDATION, and that its text says where the
// CA came from and the reason the operating system gives. For the variable, and
// for the CA a profile or kubectl login saves, the text also says what to
// change; for a CA from a flag it adds nothing. No text has any part of the
// path.
func TestCAFileRefusalSaysTheSourceTheReasonAndWhatToChange(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "s3cretpath9")
	reason := testfs.ReadReason(t, missing)
	kubectlLogin := ExecLoginPrefix + "host-8443"
	for _, tc := range []struct {
		name string
		from CASource
		want string
	}{
		{"the variable", CASource{Kind: CASourceVariable},
			"RANCHER_CLI_CACERT cannot be read: " + reason + "; unset it, or set it to the path of a file with the server's CA certificate"},
		{"a profile", CASource{Kind: CASourceEntry, Entry: "prod"}, clierr.Text(
			"the CA of profile 'prod' cannot be read: "+reason+"; restore the file, or replace the CA saved for the profiles at its server; "+CAFileMeaning,
			clierr.Lead("; run: "), clierr.NewCommand(SetServerCAWords).Arg("prod").FlagText(CAFileFlag))},
		{"a kubectl login", CASource{Kind: CASourceEntry, Entry: kubectlLogin},
			"the CA of kubectl login '" + kubectlLogin + "' cannot be read: " + reason + "; restore the file"},
		{"the flag", CASource{Kind: CASourceFlag}, "--cacert cannot be read: " + reason},
		{"the flag of a login", CASource{Kind: CASourceLoginFlag}, "--cacert cannot be read: " + reason},
		{"the flag of the legacy token command", CASource{Kind: CASourceFlag, Shim: true}, "--cacerts cannot be read: " + reason},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ResolveCAFrom(missing, tc.from)
			cafe, ok := errors.AsType[*CAFileError](err)
			require.True(t, ok, "%v", err)
			ce := cafe.Refusal()
			assert.Equal(t, clierr.CodeValidation, ce.Code)
			assert.Equal(t, tc.want, ce.Message)
			assert.Empty(t, ce.Hint, "no hint: the fix is not one command with every value known")
			require.ErrorIs(t, ce, fs.ErrNotExist)
			assert.NotContains(t, fmt.Sprintf("%v %+v %#v", ce.Message, ce, cafe), "s3cretpath9")
			got := CAFileRefusal(err)
			assert.Equal(t, ce.Message, got.(*clierr.Error).Message)
			if tc.from.Kind == CASourceEntry && tc.from.Entry == "prod" {
				remedytest.AssertClauseOnce(t, ce.Message, CAFileMeaning, CAFileArg("--cacert"), true)
			}
		})
	}
}

// TestCAFileErrorReasonAndRefusalOfOtherErrors asserts Reason is the reason the
// operating system gives and empty when it gave none, and that CAFileRefusal
// returns an error that is not a CA file error, and nil, unchanged.
func TestCAFileErrorReasonAndRefusalOfOtherErrors(t *testing.T) {
	t.Parallel()
	assert.Equal(t, fs.ErrPermission.Error(), newCAFileError(&fs.PathError{Op: "open", Path: "/s3cretpath9", Err: fs.ErrPermission}).Reason())
	assert.Empty(t, newCAFileError(errors.New("a directory")).Reason())
	assert.Equal(t, "the CA file cannot be read", newCAFileError(errors.New("a directory")).Error())
	other := errors.New("another")
	assert.Equal(t, other, CAFileRefusal(other))
	assert.NoError(t, CAFileRefusal(nil))
}
