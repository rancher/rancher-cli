package auth

import (
	"bytes"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/cmdtest"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/ui"
)

// TestTheSwitchHintOfALoginIsLeftOutForAnEntryNameThatCannotBePrinted asserts
// the lines and the error of a login that point at auth set-default-profile
// keep their facts and leave out the command and its lead-in, with the note
// once, when the entry name cannot be printed: the line of a login that leaves
// no default, the line of a login that leaves another one the default, and the
// refusal of a login that names no entry when one entry exists and none is
// the default, which gives no hint either.
func TestTheSwitchHintOfALoginIsLeftOutForAnEntryNameThatCannotBePrinted(t *testing.T) {
	t.Parallel()
	for name, value := range unprintableValues {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			login := func(t *testing.T, dir string, store config.CredStore) string {
				t.Helper()
				res, err := newPlainLoginCmd(dir, store).Execute(t.Context(),
					cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{value}}, cmdtest.StdinPrompter("id:sec\n"))
				require.NoError(t, err)
				return res.Text
			}

			dir, store := cmdtest.FilePolicyDir(t)
			seedServer(t, dir, value, "https://r.ex", "", false)
			line := strings.TrimSpace(lineHolding(t, login(t, dir, store), "there is no default profile"))
			assert.Equal(t, "there is no default profile; to use "+clierr.ShellQuote(value)+"; "+clierr.LeftOutNote, line)

			dir, store = cmdtest.FilePolicyDir(t)
			seedServer(t, dir, "prod", "https://prod.ex", "", true)
			seedServer(t, dir, value, "https://x.ex", "", false)
			line = strings.TrimSpace(lineHolding(t, login(t, dir, store), "the default profile is"))
			assert.Equal(t, "the default profile is 'prod'; to use "+clierr.ShellQuote(value)+"; "+clierr.LeftOutNote, line)

			cfg := cmdtest.WithEntries(&config.Config{}, map[string]config.Server{value: {URL: "https://r.example.com"}})
			_, err := resolveLoginTarget(cfg, "", "", "")
			ce := asClierr(t, err)
			assert.Equal(t, clierr.CodeNoDefaultProfile, ce.Code)
			assert.Equal(t, "no default profile; the only profile is "+clierr.ShellQuote(value)+"; "+clierr.LeftOutNote, ce.Message)
			assert.Empty(t, ce.Hint)
		})
	}
}

// TestTheCAChangeOfAProfileWithARotatedCAIsLeftOutForANameThatCannotBePrinted
// asserts the certificate failure of a --url login to a profile that exists,
// at a server whose certificate its saved CA no longer verifies: no trust
// prompt, the failure and the meaning of <file> are kept, and the auth
// set-server-ca command, its lead-in and the hint are left out, with the note
// once, at the end, when the profile name cannot be printed. The plain login
// of the profile has the same rule.
func TestTheCAChangeOfAProfileWithARotatedCAIsLeftOutForANameThatCannotBePrinted(t *testing.T) {
	t.Parallel()
	fix := selfSignedFixture(t, "127.0.0.1", time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	tlsSrv := newTLSFake(t, fix)
	for name, value := range unprintableValues {
		for _, urlPath := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, --url %v", name, urlPath), func(t *testing.T) {
				t.Parallel()
				dir, store := cmdtest.FilePolicyDir(t)
				seedServer(t, dir, value, tlsSrv.URL, "", false)
				in := cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{value}, Str: map[string]string{}}
				if urlPath {
					in.Str["url"] = tlsSrv.URL
				}
				_, err := tlsLoginCmd(dir, store).Execute(t.Context(), in, ui.New(&bytes.Buffer{}, newLineReader("y", "id:sec"), false, true))
				ce := asClierr(t, err)
				assert.Equal(t, clierr.CodeTLSTrust, ce.Code)
				assert.Empty(t, ce.Hint)
				assert.Equal(t, 1, strings.Count(ce.Message, clierr.LeftOutNote), ce.Message)
				assert.True(t, strings.HasSuffix(ce.Message, "; "+clierr.LeftOutNote), ce.Message)
				assert.Contains(t, ce.Message, config.CAFileMeaning)
				assert.NotContains(t, ce.Message, "auth set-server-ca")
				assert.NotContains(t, ce.Message, "auth login")
			})
		}
	}
}

// TestTheCAChangeOfAProfileWhoseSavedCAFileIsMissingIsLeftOutForANameThatCannotBePrinted
// asserts the refusal of a login to a profile whose saved CA file cannot be
// read keeps the problem, the meaning of <file> and the instruction to restore
// the file or replace the CA, and leaves out the auth set-server-ca command and
// its lead-in, with the note once, when the profile name cannot be printed.
func TestTheCAChangeOfAProfileWhoseSavedCAFileIsMissingIsLeftOutForANameThatCannotBePrinted(t *testing.T) {
	t.Parallel()
	for name, value := range unprintableValues {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir, store := cmdtest.FilePolicyDir(t)
			seedServer(t, dir, value, "https://r.ex", filepath.Join(t.TempDir(), "missing.pem"), false)
			_, err := tlsLoginCmd(dir, store).Execute(t.Context(),
				cmdtest.Input{Flag: map[string]bool{"token-stdin": true}, Pos: []string{value}}, cmdtest.StdinPrompter("id:sec\n"))
			ce := asClierr(t, err)
			assert.Equal(t, 1, strings.Count(ce.Message, clierr.LeftOutNote), ce.Message)
			assert.True(t, strings.HasPrefix(ce.Message, "the CA of profile "+clierr.ShellQuote(value)+" cannot be read: "), ce.Message)
			assert.True(t, strings.HasSuffix(ce.Message, "; restore the file, or replace the CA saved for the profiles at its server; "+config.CAFileMeaning+"; "+clierr.LeftOutNote), ce.Message)
			assert.NotContains(t, ce.Message, "auth set-server-ca")
			assert.NotContains(t, ce.Message, "auth delete-profile")
		})
	}
}

// TestTheSetServerCAHintOfACacertWithoutAURLIsLeftOutForAValueThatCannotBePrinted
// asserts the refusal of --cacert without --url for a registered entry keeps
// the sentence about the CA of the profile's server and gives no command and no hint,
// with the note once, whether the entry name or the --cacert path cannot be
// printed, and gives the command for printable values.
func TestTheSetServerCAHintOfACacertWithoutAURLIsLeftOutForAValueThatCannotBePrinted(t *testing.T) {
	t.Parallel()
	plain := &config.Config{Profiles: map[string]config.Server{"prod": {URL: "https://r.example.com"}}}
	_, err := resolveLoginTarget(plain, "prod", "", "/etc/ca.pem")
	ce := asClierr(t, err)
	assert.Equal(t, clierr.NewCommand(config.SetServerCAWords).Arg("prod").FlagValue("--cacert", "/etc/ca.pem").String(), ce.Hint)
	for name, value := range unprintableValues {
		t.Run(name+", the entry", func(t *testing.T) {
			t.Parallel()
			cfg := cmdtest.WithEntries(&config.Config{}, map[string]config.Server{value: {URL: "https://r.example.com"}})
			_, err := resolveLoginTarget(cfg, value, "", "/etc/ca.pem")
			ce := asClierr(t, err)
			assert.Equal(t, fmt.Sprintf("--cacert without --url would change the CA of the server of profile %q, which auth set-server-ca does, for every profile at that server; %s", value, clierr.LeftOutNote), ce.Message)
			assert.Empty(t, ce.Hint)
		})
		t.Run(name+", the CA path", func(t *testing.T) {
			t.Parallel()
			_, err := resolveLoginTarget(plain, "prod", "", "/etc/"+value+".pem")
			ce := asClierr(t, err)
			assert.Equal(t, fmt.Sprintf("--cacert without --url would change the CA of the server of profile %q, which auth set-server-ca does, for every profile at that server; %s", "prod", clierr.LeftOutNote), ce.Message)
			assert.Empty(t, ce.Hint)
		})
	}
}
