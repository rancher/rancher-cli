package configcmd

import (
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
)

// editBaseline is the bytes of a config file that holds cfg.
func editBaseline(t *testing.T, cfg *config.Config) []byte {
	t.Helper()
	cfg.SetPath(config.FilePath(t.TempDir()))
	require.NoError(t, cfg.Write())
	b, err := os.ReadFile(cfg.Path())
	require.NoError(t, err)
	return b
}

// refusedEditMessage is the message of the refusal of an edit of baseline to
// edited, which keeps the binding stamp the write of baseline gave.
func refusedEditMessage(t *testing.T, baseline []byte, edited *config.Config) string {
	t.Helper()
	parsed, perr := config.ParseConfig(baseline)
	require.NoError(t, perr)
	edited.BindingStamp = parsed.BindingStamp
	err := checkEditRestrictions("config.yaml", baseline, true, edited)
	ce, ok := errors.AsType[*clierr.Error](err)
	require.True(t, ok, "got %v", err)
	return ce.Message
}

// TestConfigEditRefusalOfAnAddedEntryKeepsItsFactsWhenTheNameCannotBePrinted
// asserts the refusal of an edit that adds an entry whose name cannot be
// printed keeps the sentence about the entry and the URL placeholder, leaves
// out the auth login command and its lead-in, and holds the note once.
func TestConfigEditRefusalOfAnAddedEntryKeepsItsFactsWhenTheNameCannotBePrinted(t *testing.T) {
	t.Parallel()
	for caseName, value := range unprintableTokenNames {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			edited := cmdtest.WithEntries(&config.Config{}, map[string]config.Server{value: {URL: "https://a.example.com"}})
			err := checkEditRestrictions("config.yaml", nil, false, edited)
			ce, ok := errors.AsType[*clierr.Error](err)
			require.True(t, ok)
			assert.Equal(t, "config edit cannot change: profiles."+value+" added; <url> is the server's address; "+clierr.LeftOutNote, ce.Message)
		})
	}
}

// TestConfigEditRefusalOfAChangedEntryKeepsItsFactsWhenTheNameCannotBePrinted
// asserts the refusal of an edit that changes an entry whose name cannot be
// printed keeps the sentence about the entry, what <file> is and the URL
// placeholder, leaves out the set-server-ca command, the move sequence and
// their lead-ins, and holds the note once.
func TestConfigEditRefusalOfAChangedEntryKeepsItsFactsWhenTheNameCannotBePrinted(t *testing.T) {
	t.Parallel()
	for caseName, value := range unprintableTokenNames {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			baseline := editBaseline(t, cmdtest.WithEntries(&config.Config{}, map[string]config.Server{value: {URL: "https://a.example.com"}}))
			edited := cmdtest.WithEntries(&config.Config{}, map[string]config.Server{value: {URL: "https://b.example.com"}})
			want := "config edit cannot change: profiles." + value + " changed; " +
				config.CAFileMeaning + "; <url> is the server's address; " + clierr.LeftOutNote
			assert.Equal(t, want, refusedEditMessage(t, baseline, edited))
		})
	}
}

// TestConfigEditRefusalOfACredentialStoreKeepsItsFactsWhenTheNameCannotBePrinted
// asserts the refusal of an edit that sets or changes the credential store to
// a name that cannot be printed keeps the sentence about the entry to log in
// and leaves out the auth login command and its lead-in, with the note once.
func TestConfigEditRefusalOfACredentialStoreKeepsItsFactsWhenTheNameCannotBePrinted(t *testing.T) {
	t.Parallel()
	for caseName, value := range unprintableTokenNames {
		t.Run(caseName, func(t *testing.T) {
			t.Parallel()
			const facts = "; <new-name> stands for a name of your choice; log out the other profiles and kubectl logins first when there are any"
			set := refusedEditMessage(t, editBaseline(t, &config.Config{}), &config.Config{CredentialStore: value})
			assert.Equal(t, "config edit cannot change: credentialStore set"+facts+"; "+clierr.LeftOutNote, set)

			changed := refusedEditMessage(t, editBaseline(t, &config.Config{CredentialStore: "file"}), &config.Config{CredentialStore: value})
			assert.Equal(t, "config edit cannot change: credentialStore changed"+facts+"; "+clierr.LeftOutNote, changed)
		})
	}
}
