package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kubeconfig"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// costProfileConfig is a directory with the default profile alice at url,
// a stored login with a recorded user.
func costProfileConfig(url string) *config.Config {
	return &config.Config{
		DefaultProfile: "alice",
		Profiles: map[string]config.Server{
			"alice": {URL: url, User: config.User{Kind: config.UserKindUser, ID: "u-alice"}, Provenance: clierr.ProvenanceUserSupplied},
		},
	}
}

// costOps are the operations a run's cost is counted in: config.yaml loads,
// version and pin and binding stamp reads, credentials.yaml reads and
// keychain reads.
var costOps = []string{"configload", "versionread", "pinread", "stampread", "credentialsread", "keyringget"}

// costRow is one command line whose operation counts are asserted.
type costRow struct {
	name string
	argv []string
}

var costRows = []costRow{
	{"a read that reads the credential", []string{"get", "cluster", "-o", "json"}},
	{"a preview", []string{"create", "namespace", "ns1", "--cluster", "local", "--dry-run", "-o", "json"}},
	{"an error before any credential read", []string{"inspect", "pod", "a", "b", "c", "-o", "json"}},
	{"auth status", []string{"auth", "status", "-o", "json"}},
	{"kubeconfig", []string{"kubeconfig", "--cluster", "local"}},
	{"a local command that reads no credential", []string{"config", "status", "-o", "json"}},
}

// costCounts are the operation counts of each row and store, in the order
// of costOps.
//
// Before one load served the run, each row loaded config.yaml once more in
// the store's setup and once more in the client factory or the command's
// own resolution; kubeconfig loaded it four times. Each read of a stored
// credential reads the binding stamp once more after it, which the second
// stamp read of every row that reads one is.
var costCounts = map[string][]int{
	"file/a local command that reads no credential": {2, 2, 0, 2, 0, 0},
	"file/a preview":                                    {1, 2, 0, 2, 1, 0},
	"file/a read that reads the credential":             {1, 2, 0, 2, 1, 0},
	"file/an error before any credential read":          {1, 1, 0, 1, 0, 0},
	"file/auth status":                                  {1, 2, 0, 2, 1, 0},
	"file/kubeconfig":                                   {1, 3, 0, 3, 2, 0},
	"keychain/a local command that reads no credential": {2, 2, 0, 2, 0, 0},
	"keychain/a preview":                                {1, 2, 0, 2, 0, 1},
	"keychain/a read that reads the credential":         {1, 2, 0, 2, 0, 1},
	"keychain/an error before any credential read":      {1, 1, 0, 1, 0, 0},
	"keychain/auth status":                              {1, 2, 0, 2, 0, 1},
	"keychain/kubeconfig":                               {1, 3, 0, 3, 0, 2},
}

// TestARunLoadsConfigOnceAndAddsNoRead asserts the operation counts of one
// run of each row, under the keychain and under the file store: one
// config.yaml load serves the profile object, the store and the connection,
// and the object adds no read of a file, a stamp, the pin or the keychain.
func TestARunLoadsConfigOnceAndAddsNoRead(t *testing.T) {
	var got []string
	for _, store := range []string{objectKeychainStore, objectFileStore} {
		for _, row := range costRows {
			t.Run(store+"/"+row.name, func(t *testing.T) {
				f := newObjectFixture(t, store, costProfileConfig)
				f.counts()
				stdout, stderr, code := runCaptured(t, mustBuildRoot(t), row.argv)
				t.Logf("exit %d\nstdout: %.400s\nstderr: %.400s", code, stdout, stderr)
				counts := f.counts()
				line := make([]int, len(costOps))
				for i, op := range costOps {
					line[i] = counts[op]
				}
				key := store + "/" + row.name
				got = append(got, fmt.Sprintf("%q: %#v,", key, line))
				want, ok := costCounts[key]
				if assert.True(t, ok, "no counts for %s", key) {
					assert.Equal(t, want, line, "operation counts (%s); stderr: %s", strings.Join(costOps, ", "), stderr)
				}
			})
		}
	}
	slices.Sort(got)
	t.Logf("counts:\n%s", strings.Join(got, "\n"))
}

// TestARunActsAsTheProfileItsObjectNames asserts, for a change, a read, auth
// status, kubeconfig, auth logout and auth login, under the file store and
// the keychain, what happens when config.yaml changes after the run loaded
// it and before the command runs: the default moves to another profile, or
// the profile is deleted and created again for another user with another
// token. The object names the profile and the user whose token every request
// carries, or the run fails; auth logout and auth login act on the profile
// the object names.
func TestARunActsAsTheProfileItsObjectNames(t *testing.T) {
	changes := map[string]func(t *testing.T, f *objectFixture){
		"the default moves": func(t *testing.T, f *objectFixture) {
			t.Helper()
			rewriteConfig(t, f, func(c *config.Config) { c.DefaultProfile = "bob" })
		},
		"the profile is created again for another user": func(t *testing.T, f *objectFixture) {
			t.Helper()
			ref := config.ServerRef{Name: "alice", URL: f.srv.srv.URL}
			var was config.Server
			rewriteConfig(t, f, func(c *config.Config) {
				was = c.Profiles["alice"]
				delete(c.Profiles, "alice")
			})
			require.NoError(t, f.store.DeleteToken(ref))
			rewriteConfig(t, f, func(c *config.Config) {
				s := was.Clone()
				s.User.ID = "u-mallory"
				c.Profiles["alice"] = s
			})
			f.srv.mu.Lock()
			f.srv.users["mallory-id:secret"] = "u-mallory"
			f.srv.mu.Unlock()
			require.NoError(t, f.store.SetToken(ref, "mallory-id:secret"))
		},
	}
	lines := map[string][]string{
		"a change":    {"create", "namespace", "ns1", "--cluster", "local", "--dry-run", "-o", "json"},
		"a read":      {"get", "cluster", "-o", "json"},
		"auth status": {"auth", "status", "-o", "json"},
		"kubeconfig":  {"kubeconfig", "--cluster", "local"},
		"auth logout": {"auth", "logout", "-o", "json"},
		"auth login":  {"auth", "login", "-o", "json"},
	}
	for _, store := range []string{objectFileStore, objectKeychainStore} {
		for change, apply := range changes {
			for line, argv := range lines {
				t.Run(store+"/"+change+"/"+line, func(t *testing.T) {
					actsAsTheObject(t, store, line, change, argv, apply)
				})
			}
		}
	}
}

// actsAsTheObject is one row of TestARunActsAsTheProfileItsObjectNames.
func actsAsTheObject(t *testing.T, store, line, change string, argv []string, apply func(t *testing.T, f *objectFixture)) {
	t.Helper()
	f := newObjectFixture(t, store, func(url string) *config.Config {
		c := costProfileConfig(url)
		c.Profiles["bob"] = config.Server{URL: url, User: config.User{Kind: config.UserKindUser, ID: "u-bob"}, Provenance: clierr.ProvenanceUserSupplied}
		return c
	})
	prev := openDirectory
	t.Cleanup(func() { openDirectory = prev })
	openDirectory = func(dir string, takesSecrets bool, reading config.Reading) (config.CredStore, *config.CacheAnchor, error) {
		store, anchor, err := prev(dir, takesSecrets, reading)
		apply(t, f)
		return store, anchor, err
	}
	f.srv.takeBearers()
	stdout, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
	// sentAs is the user of every bearer token the run sent.
	sentAs := map[string]bool{}
	bearers := f.srv.takeBearers()
	f.srv.mu.Lock()
	for _, b := range bearers {
		if b != "" {
			sentAs[f.srv.users[b]] = true
		}
	}
	f.srv.mu.Unlock()
	assert.LessOrEqual(t, len(sentAs), 1, "every request is sent as one user: %v; exit %d: %s%s", sentAs, code, stdout, stderr)
	if line == "kubeconfig" {
		return
	}
	doc := stdout
	if code != 0 {
		doc = stderr
	}
	var env map[string]any
	require.NoError(t, json.Unmarshal([]byte(doc), &env), "%s%s", stdout, stderr)
	obj, _ := env["profile"].(map[string]any)
	require.NotNil(t, obj, "%s", doc)
	assert.Equal(t, "alice", obj["name"], "%s", doc)
	if u, ok := obj["user"].(map[string]any); ok {
		for user := range sentAs {
			assert.Equal(t, user, u["id"], "the object names the user of the token the requests carry: %s", doc)
		}
	}
	if line == "auth logout" && change == "the default moves" {
		cfg, err := config.Load(config.FilePath(f.dir))
		require.NoError(t, err)
		assert.NotEmpty(t, cfg.Profiles["alice"].LoggedOutAt, "auth logout acts on the profile the object names")
		assert.Empty(t, cfg.Profiles["bob"].LoggedOutAt, "and not on the default it finds at its own load")
	}
	if line == "auth login" && change == "the default moves" {
		if data, _ := env["data"].(map[string]any); code == 0 {
			assert.Equal(t, "alice", data["server"], "auth login acts on the profile the object names: %s", doc)
		} else {
			assert.NotContains(t, errorMessageOf(env), "'bob'", "auth login acts on the profile the object names: %s", doc)
		}
	}
}

// TestAuthLogoutAndLoginRefuseADefaultDeletedAfterTheRunLoadedConfig asserts,
// under the file store and the keychain, that auth logout and auth login with
// no name, no --url and no selection fail as an unknown profile that names
// the default profile the run loaded when that profile is deleted, and
// another made the default, after the run loaded config.yaml and before the
// command runs: they carry the name-only object of the deleted profile and
// leave the new default's login as it was.
func TestAuthLogoutAndLoginRefuseADefaultDeletedAfterTheRunLoadedConfig(t *testing.T) {
	for _, store := range []string{objectFileStore, objectKeychainStore} {
		for line, argv := range map[string][]string{
			"auth logout": {"auth", "logout", "-o", "json"},
			"auth login":  {"auth", "login", "-o", "json"},
		} {
			t.Run(store+"/"+line, func(t *testing.T) {
				f := newObjectFixture(t, store, func(url string) *config.Config {
					c := costProfileConfig(url)
					c.Profiles["bob"] = config.Server{URL: url, User: config.User{Kind: config.UserKindUser, ID: "u-bob"}, Provenance: clierr.ProvenanceUserSupplied}
					return c
				})
				prev := openDirectory
				t.Cleanup(func() { openDirectory = prev })
				openDirectory = func(dir string, takesSecrets bool, reading config.Reading) (config.CredStore, *config.CacheAnchor, error) {
					store, anchor, err := prev(dir, takesSecrets, reading)
					rewriteConfig(t, f, func(c *config.Config) {
						delete(c.Profiles, "alice")
						c.DefaultProfile = "bob"
					})
					return store, anchor, err
				}
				stdout, stderr, code := runCaptured(t, mustBuildRoot(t), argv)
				require.NotZero(t, code, "%s", stdout)
				env, wrote := envelopeObject(stdout, stderr, code)
				require.True(t, wrote, "%s", stderr)
				assert.Equal(t, clierr.CodeNotFound, errorCodeOf(env), "%s", stderr)
				assert.Contains(t, errorMessageOf(env), "'alice'", "the error names the profile the run loaded as its default: %s", stderr)
				assert.Equal(t, map[string]any{"name": "alice", "chosenBy": "default"}, env["profile"], "%s", stderr)
				cfg, err := config.Load(config.FilePath(f.dir))
				require.NoError(t, err)
				assert.Empty(t, cfg.Profiles["bob"].LoggedOutAt, "the new default is left as it was")
			})
		}
	}
}

// rewriteConfig loads the fixture's config.yaml, changes it and writes it
// with the code's own writer.
func rewriteConfig(t *testing.T, f *objectFixture, change func(*config.Config)) {
	t.Helper()
	c, err := config.Load(config.FilePath(f.dir))
	require.NoError(t, err)
	change(c)
	require.NoError(t, c.Write())
}

// failingClusters is a cluster client factory whose every call fails, for a
// kubeconfig run that stops after it resolved its connection.
type failingClusters struct{}

var errNoClusterClient = errors.New("no cluster client in this test")

func (failingClusters) Cluster(context.Context, string) (engine.ClusterClient, error) {
	return nil, errNoClusterClient
}

func (failingClusters) ImpersonatedCluster(context.Context, string, engine.Impersonation) (engine.ClusterClient, error) {
	return nil, errNoClusterClient
}

func (failingClusters) ResolveCluster(context.Context, string) (string, error) {
	return "", errNoClusterClient
}

func (failingClusters) Root() (engine.RootClient, error) { return nil, errNoClusterClient }

// TestKubeconfigBuildsTheObjectAgainAfterItsOwnResolution asserts that the
// profile object of a kubeconfig run is built again after kubeconfig's own
// resolution of its connection, before the client factory's: a stored login
// whose store holds no token gives the credential source none and no user,
// and a profile created again for another user after the run's load gives
// the object of config.yaml as that resolution loaded it again.
func TestKubeconfigBuildsTheObjectAgainAfterItsOwnResolution(t *testing.T) {
	restoreRawArgv(t)
	var d runtime.Descriptor
	for _, c := range profileCommands(t) {
		if c.name == "kubeconfig" {
			d = c.desc
		}
	}
	require.Equal(t, "kubeconfig", d.Name)
	for _, store := range []string{objectFileStore, objectKeychainStore} {
		t.Run(store+"/a stored login whose store holds no token", func(t *testing.T) {
			f := newObjectFixture(t, store, func(url string) *config.Config {
				return &config.Config{DefaultProfile: "empty", Profiles: map[string]config.Server{
					"empty": {URL: url, User: config.UserByID("u-empty"), Provenance: clierr.ProvenanceUserSupplied},
				}}
			})
			obj := kubeconfigObject(t, f, d, nil)
			require.NotNil(t, obj)
			assert.Equal(t, "empty", obj.Name)
			assert.Equal(t, "none", obj.Credential.Source)
			assert.Nil(t, obj.User)
		})
		t.Run(store+"/the profile created again for another user", func(t *testing.T) {
			f := newObjectFixture(t, store, costProfileConfig)
			obj := kubeconfigObject(t, f, d, func(t *testing.T) {
				t.Helper()
				ref := config.ServerRef{Name: "alice", URL: f.srv.srv.URL}
				rewriteConfig(t, f, func(c *config.Config) {
					s := c.Profiles["alice"]
					s.User = config.UserByID("u-mallory")
					c.Profiles["alice"] = s
				})
				require.NoError(t, f.store.SetToken(ref, "mallory-id:secret"))
			})
			require.NotNil(t, obj)
			require.NotNil(t, obj.User)
			assert.Equal(t, "u-mallory", obj.User.ID)
			assert.Equal(t, "stored", obj.Credential.Source)
		})
	}
}

// kubeconfigObject runs kubeconfig as a run through the root builds it, from
// one load of the fixture's config, with change made after that load, and
// returns the profile object the run holds after kubeconfig resolved its
// connection.
func kubeconfigObject(t *testing.T, f *objectFixture, d runtime.Descriptor, change func(t *testing.T)) *output.Profile {
	t.Helper()
	cfg, err := config.Load(config.FilePath(f.dir))
	require.NoError(t, err)
	store, err := config.NewLazyStore(cfg, f.dir, false)
	require.NoError(t, err)
	object := newProfileObject(d, nil, cfg, profileRun{})
	require.NotNil(t, object)
	if change != nil {
		change(t)
	}
	cmd := kubeconfig.NewCommandForRun(f.dir, store, failingClusters{}, failingClusters{}, config.Selection{}, cfg, object.resolvedFunc())
	read, ok := cmd.(runtime.ReadCommand)
	require.True(t, ok)
	_, err = read.Execute(t.Context(), flagInput{cluster: "local"}, nil)
	require.Error(t, err)
	obj, _ := object.forPipeline().Object()
	return obj
}
