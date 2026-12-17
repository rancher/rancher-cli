package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/extres"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/engine/oidcclient"
	"github.com/rancher/rancher-cli/internal/engine/projects"
	"github.com/rancher/rancher-cli/internal/engine/provisioning"
	"github.com/rancher/rancher-cli/internal/engine/user"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/secret"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// rancherAPIFieldsGolden is written by `make rancher-api-fields-update`
// (scripts/rancher-api-fields): the top-level fields of the Rancher API
// types the bespoke create commands build, read from the pkg/apis of the
// commit each pinned oracle image names, and the JSON field names of the
// catalog action request types, read from the root module at the same
// commit.
const rancherAPIFieldsGolden = "testdata/rancher-api-fields.golden.json"

type rancherAPIFields struct {
	Module  string `json:"module"`
	Oracles map[string]struct {
		Image         string `json:"image"`
		Label         string `json:"label"`
		Commit        string `json:"commit"`
		PseudoVersion string `json:"pseudoVersion"`
		// ClientPseudoVersion is the version of the pkg/client module at the
		// same commit.
		ClientPseudoVersion string `json:"clientPseudoVersion"`
	} `json:"oracles"`
	Resources []struct {
		Resource string              `json:"resource"`
		Path     string              `json:"path"`
		Fields   map[string][]string `json:"fields"`
	} `json:"resources"`
	CatalogActions []struct {
		Type   string              `json:"type"`
		Fields map[string][]string `json:"fields"`
	} `json:"catalogActions"`
	// AuthConfigTypes are the struct types of pkg/apis management.cattle.io/v3
	// that embed AuthConfig, each with its client type constant (empty when
	// there is none).
	AuthConfigTypes []struct {
		Struct   string   `json:"struct"`
		Constant string   `json:"constant"`
		Editions []string `json:"editions"`
	} `json:"authConfigTypes"`
	// AuthConfigPasswordFields are the fields those structs tag norman
	// type=password, by struct name and json path.
	AuthConfigPasswordFields []struct {
		Struct   string   `json:"struct"`
		Path     string   `json:"path"`
		Editions []string `json:"editions"`
	} `json:"authConfigPasswordFields"`
	// AuthConfigSecretFields are the entries of TypeToFields and
	// SubTypeToFields in Rancher's secrets package, by auth config type value
	// and json path.
	AuthConfigSecretFields []struct {
		Type     string   `json:"type"`
		Path     string   `json:"path"`
		Editions []string `json:"editions"`
	} `json:"authConfigSecretFields"`
}

func loadRancherAPIFields(t *testing.T) rancherAPIFields {
	t.Helper()
	raw, err := os.ReadFile(rancherAPIFieldsGolden)
	require.NoError(t, err)
	var g rancherAPIFields
	require.NoError(t, json.Unmarshal(raw, &g))
	require.NotEmpty(t, g.Resources)
	require.NotEmpty(t, g.CatalogActions)
	return g
}

// notYetOffered is the omission reason for a field a client could set on
// create but no flag offers yet.
const notYetOffered = "not yet offered"

// fieldSource is where a create command takes one golden field from:
// exactly one of a flag, a positional argument, or an omission reason
// saying why no flag sets it.
type fieldSource struct {
	flag, arg, omitted string
}

func byFlag(name string) fieldSource  { return fieldSource{flag: name} }
func byArg(name string) fieldSource   { return fieldSource{arg: name} }
func omitted(why string) fieldSource  { return fieldSource{omitted: why} }
func (s fieldSource) setsField() bool { return s.flag != "" || s.arg != "" }

// fieldCoverageInput is the runtime.Input of a field-coverage dry-run;
// stdin serves --password-stdin.
type fieldCoverageInput struct {
	args   []string
	values map[string]string
	bools  map[string]bool
	lists  map[string][]string
	stdin  string
}

func (i fieldCoverageInput) String(k string) string    { return i.values[k] }
func (i fieldCoverageInput) Bool(k string) bool        { return i.bools[k] }
func (i fieldCoverageInput) Strings(k string) []string { return i.lists[k] }
func (i fieldCoverageInput) Args() []string            { return i.args }
func (i fieldCoverageInput) IsSet(k string) bool {
	_, v := i.values[k]
	_, b := i.bools[k]
	_, l := i.lists[k]
	return v || b || l
}
func (i fieldCoverageInput) Secrets(k string) []secret.Value {
	var out []secret.Value
	for _, v := range i.lists[k] {
		out = append(out, secret.New(v))
	}
	return out
}

// absent is the expected value of a field the dry-run object must not carry.
var absent = new(struct{})

// fieldCoverageRun is one field-coverage dry-run: its input, and the exact
// value every covered field must hold in the object sent (absent for a
// field the input leaves out).
type fieldCoverageRun struct {
	input fieldCoverageInput
	want  map[string]any
}

// createFieldCoverage is one bespoke create command's coverage table: the
// golden resource it builds, every golden field of it with its source,
// and the dry-runs that prove each flag and argument carries its own value
// into its field (see TestCreateFieldCoverageFlagsSetFields for the rules
// the runs must follow).
type createFieldCoverage struct {
	resource string
	// gvrResource is the API resource the command creates; the dry-run
	// object sent to it is the one whose fields are checked.
	gvrResource string
	fields      map[string]fieldSource
	command     func(*fieldRecorder, fieldCoverageInput) runtime.Command
	runs        []fieldCoverageRun
}

// createFieldCoverageTable is the reviewed table of every bespoke create
// command that builds a Rancher API type. A field of the golden that a
// table does not name, or a table entry the golden does not have, fails
// TestCreateFieldCoverageMatchesGolden; a flag or argument whose value
// stops reaching its field fails TestCreateFieldCoverageFlagsSetFields.
var createFieldCoverageTable = map[string]createFieldCoverage{
	"create project": {
		resource:    "management.cattle.io/v3 Project",
		gvrResource: "projects",
		fields: map[string]fieldSource{
			"clusterName":                   byFlag("cluster"),
			"containerDefaultResourceLimit": byFlag("container-default-resource-limit"),
			"description":                   byFlag("description"),
			"displayName":                   byFlag("display-name"),
			"namespaceDefaultResourceQuota": byFlag("namespace-default-quota"),
			"resourceQuota":                 byFlag("quota-limit"),
		},
		command: func(r *fieldRecorder, _ fieldCoverageInput) runtime.Command { return projects.NewCreate(r) },
		runs: []fieldCoverageRun{{
			input: fieldCoverageInput{
				args: []string{"web"},
				values: map[string]string{
					"cluster":                          "c-x",
					"description":                      "web tier",
					"display-name":                     "Web Frontend",
					"quota-limit":                      "limitsCpu=2",
					"namespace-default-quota":          "limitsCpu=1",
					"container-default-resource-limit": "limitsCpu=100m",
				},
			},
			want: map[string]any{
				"clusterName":                   "c-x",
				"containerDefaultResourceLimit": map[string]any{"limitsCpu": "100m"},
				"description":                   "web tier",
				"displayName":                   "Web Frontend",
				"namespaceDefaultResourceQuota": map[string]any{"limit": map[string]any{"limitsCpu": "1"}},
				"resourceQuota":                 map[string]any{"limit": map[string]any{"limitsCpu": "2"}},
			},
		}, {
			input: fieldCoverageInput{
				args: []string{"api"},
				values: map[string]string{
					"cluster":                          "c-y",
					"description":                      "api tier",
					"display-name":                     "Public API",
					"quota-limit":                      "limitsMemory=4Gi",
					"namespace-default-quota":          "limitsMemory=2Gi",
					"container-default-resource-limit": "requestsMemory=32Mi",
				},
			},
			want: map[string]any{
				"clusterName":                   "c-y",
				"containerDefaultResourceLimit": map[string]any{"requestsMemory": "32Mi"},
				"description":                   "api tier",
				"displayName":                   "Public API",
				"namespaceDefaultResourceQuota": map[string]any{"limit": map[string]any{"limitsMemory": "2Gi"}},
				"resourceQuota":                 map[string]any{"limit": map[string]any{"limitsMemory": "4Gi"}},
			},
		}, {
			// An id and no --display-name: the display name is the id.
			input: fieldCoverageInput{
				args: []string{"docs"},
				values: map[string]string{
					"cluster":                          "c-z",
					"description":                      "docs tier",
					"quota-limit":                      "pods=10",
					"namespace-default-quota":          "pods=5",
					"container-default-resource-limit": "requestsCpu=10m",
				},
			},
			want: map[string]any{
				"clusterName":                   "c-z",
				"containerDefaultResourceLimit": map[string]any{"requestsCpu": "10m"},
				"description":                   "docs tier",
				"displayName":                   "docs",
				"namespaceDefaultResourceQuota": map[string]any{"limit": map[string]any{"pods": "5"}},
				"resourceQuota":                 map[string]any{"limit": map[string]any{"pods": "10"}},
			},
		}},
	},
	"create user": {
		resource:    "management.cattle.io/v3 User",
		gvrResource: "users",
		fields: map[string]fieldSource{
			"description":        byFlag("description"),
			"displayName":        byFlag("display-name"),
			"enabled":            byFlag("enabled"),
			"me":                 omitted("set by the server in its API responses to mark the calling user; a stored value is never read"),
			"mustChangePassword": byFlag("must-change-password"),
			"password":           omitted("deprecated: the password goes to the user's Secret in cattle-local-user-passwords, read from --password-stdin"),
			"principalIds":       omitted(notYetOffered),
			"username":           byArg("username"),
		},
		command: func(r *fieldRecorder, in fieldCoverageInput) runtime.Command {
			return user.NewCreate(r, fieldCoverageSource{in.stdin})
		},
		runs: []fieldCoverageRun{{
			input: fieldCoverageInput{
				args:   []string{"alice"},
				values: map[string]string{"display-name": "Alice", "enabled": "false", "description": "build robot"},
				bools:  map[string]bool{"password-stdin": true, "must-change-password": true},
				stdin:  "correctHorseBattery1",
			},
			want: map[string]any{
				"description": "build robot", "displayName": "Alice", "enabled": false,
				"mustChangePassword": true, "username": "alice",
			},
		}, {
			input: fieldCoverageInput{
				args:   []string{"bob"},
				values: map[string]string{"display-name": "Bob", "enabled": "true", "description": "ops"},
				bools:  map[string]bool{"password-stdin": true},
				stdin:  "correctHorseBattery2",
			},
			want: map[string]any{
				"description": "ops", "displayName": "Bob", "enabled": true,
				"mustChangePassword": absent, "username": "bob",
			},
		}, {
			input: fieldCoverageInput{
				args:   []string{"carol"},
				values: map[string]string{"display-name": "Carol", "enabled": "true", "description": "qa"},
				bools:  map[string]bool{"password-stdin": true, "must-change-password": true},
				stdin:  "correctHorseBattery3",
			},
			want: map[string]any{
				"description": "qa", "displayName": "Carol", "enabled": true,
				"mustChangePassword": true, "username": "carol",
			},
		}},
	},
	"create oidc-client": {
		resource:    "management.cattle.io/v3 OIDCClient",
		gvrResource: "oidcclients",
		fields: map[string]fieldSource{
			"description":                   byFlag("description"),
			"redirectURIs":                  byFlag("redirect-uri"),
			"refreshTokenExpirationSeconds": byFlag("refresh-ttl"),
			"scopes":                        byFlag("scope"),
			"tokenExpirationSeconds":        byFlag("token-ttl"),
		},
		command: func(r *fieldRecorder, _ fieldCoverageInput) runtime.Command {
			return oidcclient.NewCreate(r, fieldCoverageRoots{}, nil)
		},
		runs: []fieldCoverageRun{{
			input: fieldCoverageInput{
				args:   []string{"app-a"},
				values: map[string]string{"description": "app a", "token-ttl": "1h", "refresh-ttl": "24h"},
				lists:  map[string][]string{"redirect-uri": {"https://a.invalid/cb"}, "scope": {"openid"}},
			},
			want: map[string]any{
				"description":                   "app a",
				"redirectURIs":                  []any{"https://a.invalid/cb"},
				"refreshTokenExpirationSeconds": int64(86400),
				"scopes":                        []any{"openid"},
				"tokenExpirationSeconds":        int64(3600),
			},
		}, {
			input: fieldCoverageInput{
				args:   []string{"app-b"},
				values: map[string]string{"description": "app b", "token-ttl": "2h", "refresh-ttl": "48h"},
				lists:  map[string][]string{"redirect-uri": {"https://b.invalid/cb", "https://c.invalid/cb"}, "scope": {"openid", "profile"}},
			},
			want: map[string]any{
				"description":                   "app b",
				"redirectURIs":                  []any{"https://b.invalid/cb", "https://c.invalid/cb"},
				"refreshTokenExpirationSeconds": int64(172800),
				"scopes":                        []any{"openid", "profile"},
				"tokenExpirationSeconds":        int64(7200),
			},
		}},
	},
	"create token": {
		resource:    "ext.cattle.io/v1 Token",
		gvrResource: "tokens",
		fields: map[string]fieldSource{
			"clusterName":   byFlag("cluster"),
			"description":   byFlag("description"),
			"enabled":       omitted(notYetOffered),
			"kind":          omitted("marks a token created by a login (\"session\"); a token this command creates is a derived token, so the field stays empty"),
			"ttl":           byFlag("ttl"),
			"userID":        omitted("the server sets the calling user and refuses any other"),
			"userPrincipal": omitted("the server overwrites it with the calling user's principal"),
		},
		command: func(r *fieldRecorder, _ fieldCoverageInput) runtime.Command { return extres.NewCreateToken(r) },
		runs: []fieldCoverageRun{{
			input: fieldCoverageInput{values: map[string]string{"cluster": "c-x", "description": "ci", "ttl": "1h"}},
			want:  map[string]any{"clusterName": "c-x", "description": "ci", "ttl": int64(3600000)},
		}, {
			input: fieldCoverageInput{values: map[string]string{"cluster": "c-y", "description": "deploy", "ttl": "2h"}},
			want:  map[string]any{"clusterName": "c-y", "description": "deploy", "ttl": int64(7200000)},
		}},
	},
	"create kubeconfig": {
		resource:    "ext.cattle.io/v1 Kubeconfig",
		gvrResource: "kubeconfigs",
		fields: map[string]fieldSource{
			"clusters":            byFlag("clusters"),
			"currentContext":      byFlag("current-context"),
			"description":         byFlag("description"),
			"includeDefaultEntry": byFlag("include-default-entry"),
			"preferRancherProxy":  omitted("Rancher fills it from the kubeconfig-prefer-rancher-proxy setting when it is not sent; no flag sets it yet"),
			"ttl":                 byFlag("ttl"),
		},
		command: func(r *fieldRecorder, _ fieldCoverageInput) runtime.Command { return extres.NewCreateKubeconfig(r) },
		runs: []fieldCoverageRun{{
			input: fieldCoverageInput{values: map[string]string{
				"clusters": "c-x,c-y", "current-context": "c-x", "description": "ci",
				"ttl": "1h", "include-default-entry": "false",
			}},
			want: map[string]any{
				"clusters": []any{"c-x", "c-y"}, "currentContext": "c-x", "description": "ci",
				"includeDefaultEntry": false, "ttl": int64(3600),
			},
		}, {
			input: fieldCoverageInput{values: map[string]string{
				"clusters": "c-x,c-y,c-z", "current-context": "c-y", "description": "ops",
				"ttl": "2h", "include-default-entry": "true",
			}},
			want: map[string]any{
				"clusters": []any{"c-x", "c-y", "c-z"}, "currentContext": "c-y", "description": "ops",
				"includeDefaultEntry": true, "ttl": int64(7200),
			},
		}},
	},
	"create password-change-request": {
		resource:    "ext.cattle.io/v1 PasswordChangeRequest",
		gvrResource: "passwordchangerequests",
		fields: map[string]fieldSource{
			"currentPassword": byFlag("current-password-stdin"),
			"newPassword":     byFlag("password-stdin"),
			"userID":          byArg("user"),
		},
		command: func(r *fieldRecorder, in fieldCoverageInput) runtime.Command {
			return extres.NewCreatePasswordChangeRequest(r, fieldCoverageSource{in.stdin})
		},
		runs: []fieldCoverageRun{{
			input: fieldCoverageInput{args: []string{"u-abc123"}, bools: map[string]bool{"current-password-stdin": true, "password-stdin": true}, stdin: "currentHorse1\ncorrectHorseBattery1"},
			want:  map[string]any{"currentPassword": "currentHorse1", "newPassword": "correctHorseBattery1", "userID": "u-abc123"},
		}, {
			input: fieldCoverageInput{args: []string{"u-def456"}, bools: map[string]bool{"current-password-stdin": true, "password-stdin": true}, stdin: "currentHorse2\r\ncorrectHorseBattery2"},
			want:  map[string]any{"currentPassword": "currentHorse2", "newPassword": "correctHorseBattery2", "userID": "u-def456"},
		}, {
			input: fieldCoverageInput{args: []string{"u-ghi789"}, bools: map[string]bool{"password-stdin": true}, stdin: "correctHorseBattery3"},
			want:  map[string]any{"currentPassword": absent, "newPassword": "correctHorseBattery3", "userID": "u-ghi789"},
		}},
	},
	"create cluster": {
		resource:    "provisioning.cattle.io/v1 Cluster",
		gvrResource: "clusters",
		fields: map[string]fieldSource{
			"agentEnvVars":                                         omitted(notYetOffered),
			"cloudCredentialSecretName":                            byFlag("cloud-credential"),
			"clusterAPIConfig":                                     omitted(notYetOffered),
			"clusterAgentDeploymentCustomization":                  omitted(notYetOffered),
			"defaultClusterRoleForProjectMembers":                  omitted("deprecated: Rancher documents the field as unused"),
			"defaultPodSecurityAdmissionConfigurationTemplateName": omitted(notYetOffered),
			"enableNetworkPolicy":                                  omitted(notYetOffered),
			"fleetAgentDeploymentCustomization":                    omitted(notYetOffered),
			"kubernetesVersion":                                    byFlag("k8s-version"),
			"localClusterAuthEndpoint":                             omitted(notYetOffered),
			"redeploySystemAgentGeneration":                        omitted("raised on an existing cluster to redeploy its system agent; a new cluster has no agent to redeploy"),
			"rkeConfig":                                            byFlag("machine-config"),
			"webhookDeploymentCustomization":                       omitted(notYetOffered),
		},
		command: func(r *fieldRecorder, _ fieldCoverageInput) runtime.Command {
			return provisioning.NewCreateCluster(r, fieldCoverageRoots{})
		},
		runs: []fieldCoverageRun{{
			input: fieldCoverageInput{
				args: []string{"node-1"},
				values: map[string]string{
					"machine-config": "digitaloceanconfig/cfg", "cloud-credential": "cc-abc",
					"k8s-version": "v1.30.5+rke2r1", "pool-name": "pool1", "quantity": "1",
				},
				bools: map[string]bool{"etcd": true, "controlplane": true, "worker": true},
			},
			want: map[string]any{
				"cloudCredentialSecretName": "cattle-global-data:cc-abc",
				"kubernetesVersion":         "v1.30.5+rke2r1",
				"rkeConfig": map[string]any{"machinePools": []any{map[string]any{
					"name": "pool1", "etcdRole": true, "controlPlaneRole": true, "workerRole": true,
					"quantity":         int64(1),
					"machineConfigRef": map[string]any{"kind": "DigitaloceanConfig", "name": "cfg"},
				}}},
			},
		}, {
			input: fieldCoverageInput{
				args: []string{"node-2"},
				values: map[string]string{
					"machine-config": "amazonec2config/aws-cfg", "cloud-credential": "cc-def",
					"k8s-version": "v1.31.1+k3s1", "pool-name": "workers", "quantity": "3",
				},
				bools: map[string]bool{"etcd": true, "worker": true},
			},
			want: map[string]any{
				"cloudCredentialSecretName": "cattle-global-data:cc-def",
				"kubernetesVersion":         "v1.31.1+k3s1",
				"rkeConfig": map[string]any{"machinePools": []any{map[string]any{
					"name": "workers", "etcdRole": true, "controlPlaneRole": false, "workerRole": true,
					"quantity":         int64(3),
					"machineConfigRef": map[string]any{"kind": "Amazonec2Config", "name": "aws-cfg"},
				}}},
			},
		}},
	},
}

// createFieldCoverageOutOfScope names the create commands the table does
// not cover, each with the reason.
var createFieldCoverageOutOfScope = map[string]string{
	"create cloud-credential": "its fields come from the node driver annotations the server serves and from fixed rows for s3 and alibaba, not from the Rancher API types",
	"create k3k-cluster":      "builds a k3k Cluster (k3k.io), not a Rancher API type; the tests of internal/engine/k3k check its fields against the recorded k3k CRD",
	"create virtual-cluster":  "builds a k3k Cluster (k3k.io), a provisioning cluster with the annotations the Rancher UI writes, and the ConfigMap, Secret and Job of the import; the tests of internal/engine/k3k check the k3k Cluster against the recorded k3k CRD and the others against what the Rancher UI writes",
	"create machine-config":   "its fields come from each node driver's schema, which the server generates, not from the Rancher API types",
	"create namespace":        "builds a core Kubernetes Namespace, not a Rancher API type",
	"create secret":           "builds a core Kubernetes Secret, not a Rancher API type",
	"create resource":         "takes a whole manifest, so it has no field flags",
}

// TestCreateFieldCoverageClosedWorld asserts every create command is
// either in the coverage table or named out of scope with a reason, so a
// new bespoke create command fails here until it is classified.
func TestCreateFieldCoverageClosedWorld(t *testing.T) {
	t.Parallel()
	m, err := buildManifest("v-test")
	require.NoError(t, err)
	var creates []string
	for _, c := range m.Commands {
		if strings.HasPrefix(c.Name, "create ") {
			creates = append(creates, c.Name)
		}
	}
	require.NotEmpty(t, creates)
	for _, name := range creates {
		_, inTable := createFieldCoverageTable[name]
		_, out := createFieldCoverageOutOfScope[name]
		assert.True(t, inTable != out, "%s must be in exactly one of createFieldCoverageTable and createFieldCoverageOutOfScope", name)
	}
	for _, name := range slices.Concat(slices.Collect(maps.Keys(createFieldCoverageTable)), slices.Collect(maps.Keys(createFieldCoverageOutOfScope))) {
		assert.Contains(t, creates, name, "%s is classified but no such command exists", name)
	}
	for name, why := range createFieldCoverageOutOfScope {
		assert.NotEmpty(t, why, "%s needs a reason", name)
	}
}

// TestCreateFieldCoverageMatchesGolden asserts each command's table names
// exactly the golden fields of its resource, each with one source, and
// that every flag and argument it names exists on the command.
func TestCreateFieldCoverageMatchesGolden(t *testing.T) {
	t.Parallel()
	g := loadRancherAPIFields(t)
	m, err := buildManifest("v-test")
	require.NoError(t, err)
	commands := map[string]runtime.SchemaCommand{}
	for _, c := range m.Commands {
		commands[c.Name] = c
	}
	golden := map[string]map[string][]string{}
	for _, r := range g.Resources {
		golden[r.Resource] = r.Fields
	}

	used := map[string]bool{}
	for name, cov := range createFieldCoverageTable {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fields, ok := golden[cov.resource]
			require.True(t, ok, "%s: resource %q is not in %s; add it to scripts/rancher-api-fields and run make rancher-api-fields-update", name, cov.resource, rancherAPIFieldsGolden)
			for _, f := range slices.Sorted(maps.Keys(fields)) {
				_, ok := cov.fields[f]
				assert.True(t, ok, "%s: field %q of %s (in %v) is not in its table; name the flag that sets it, or omit it with a reason", name, f, cov.resource, fields[f])
			}
			for _, f := range slices.Sorted(maps.Keys(cov.fields)) {
				_, ok := fields[f]
				assert.True(t, ok, "%s: table entry %q is not a field of %s in %s; remove it", name, f, cov.resource, rancherAPIFieldsGolden)
			}

			cmd, ok := commands[name]
			require.True(t, ok)
			for f, src := range cov.fields {
				n := 0
				for _, s := range []string{src.flag, src.arg, src.omitted} {
					if s != "" {
						n++
					}
				}
				assert.Equal(t, 1, n, "%s: field %q needs exactly one of a flag, an argument or an omission reason", name, f)
				if src.flag != "" {
					assert.True(t, slices.ContainsFunc(cmd.Flags, func(a runtime.ArgSpec) bool { return a.Name == src.flag }),
						"%s: field %q names flag --%s, which the command does not have", name, f, src.flag)
				}
				if src.arg != "" {
					assert.True(t, slices.ContainsFunc(cmd.Args, func(a runtime.ArgSpec) bool { return a.Name == src.arg }),
						"%s: field %q names argument <%s>, which the command does not have", name, f, src.arg)
				}
			}
		})
		used[cov.resource] = true
	}
	for r := range golden {
		assert.True(t, used[r], "%s lists %s, which no create command in the table builds", rancherAPIFieldsGolden, r)
	}
}

// TestCreateFieldCoverageFlagsSetFields runs each command's dry-runs
// against a fake that records the objects sent, and asserts every covered
// field holds exactly the value its run expects. The table itself must
// follow three rules, checked first, so that a field written from anything
// but its own flag or argument fails some run:
//   - the first two runs expect a different value in every covered field
//     (a constant fails one of them);
//   - within a run, no two covered fields expect the same value (a field
//     written from another flag's value fails);
//   - for every two covered boolean fields (absent counts as false), some
//     run expects them equal and some run expects them different (a field
//     written from the other boolean, or from its negation, fails).
//
// A value nested inside one covered field (the machine pool's roles) is
// one field to these rules; its inputs are chosen by hand so that no two
// of them always match (etcd and control plane differ in the second run).
func TestCreateFieldCoverageFlagsSetFields(t *testing.T) {
	t.Parallel()
	g := loadRancherAPIFields(t)
	paths := map[string]string{}
	for _, r := range g.Resources {
		paths[r.Resource] = r.Path
	}
	for name, cov := range createFieldCoverageTable {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var covered []string
			for f, src := range cov.fields {
				if src.setsField() {
					covered = append(covered, f)
				}
				if src.flag != "" {
					assert.True(t, cov.runs[0].input.IsSet(src.flag), "%s: the first run must set --%s (field %q)", name, src.flag, f)
				}
			}
			slices.Sort(covered)
			require.GreaterOrEqual(t, len(cov.runs), 2, "%s needs at least two runs", name)
			for i, run := range cov.runs {
				assert.Equal(t, covered, slices.Sorted(maps.Keys(run.want)), "%s: run %d must expect a value for exactly the covered fields", name, i)
			}
			for _, f := range covered {
				assert.NotEqual(t, cov.runs[0].want[f], cov.runs[1].want[f], "%s: the runs must expect different values for %q", name, f)
			}
			isBool := func(f string) bool {
				return slices.ContainsFunc(cov.runs, func(r fieldCoverageRun) bool { _, ok := r.want[f].(bool); return ok })
			}
			boolValue := func(v any) bool { b, _ := v.(bool); return b }
			for a, fa := range covered {
				for _, fb := range covered[a+1:] {
					if isBool(fa) && isBool(fb) {
						equal, differ := false, false
						for _, run := range cov.runs {
							if boolValue(run.want[fa]) == boolValue(run.want[fb]) {
								equal = true
							} else {
								differ = true
							}
						}
						assert.True(t, equal && differ, "%s: some run must expect %q and %q equal, and some run different", name, fa, fb)
						continue
					}
					for i, run := range cov.runs {
						va, vb := run.want[fa], run.want[fb]
						if va == absent || vb == absent {
							continue
						}
						assert.NotEqual(t, va, vb, "%s: run %d expects the same value for %q and %q", name, i, fa, fb)
					}
				}
			}

			var prefix []string
			if p := paths[cov.resource]; p != "" {
				prefix = strings.Split(p, ".")
			}
			for i, run := range cov.runs {
				rec := &fieldRecorder{}
				mc, ok := cov.command(rec, run.input).(runtime.MutatingCommand)
				require.True(t, ok)
				_, _, err := mc.Plan(t.Context(), run.input)
				require.NoError(t, err, "%s: run %d", name, i)
				obj := rec.dryRuns[cov.gvrResource]
				require.NotNil(t, obj, "%s sent no dry-run %s create", name, cov.gvrResource)
				for _, f := range covered {
					path := append(slices.Clone(prefix), f)
					got, found, err := unstructured.NestedFieldNoCopy(obj.Object, path...)
					require.NoError(t, err)
					where := fmt.Sprintf("%s run %d: %s -> %s", name, i, describeSource(cov.fields[f]), strings.Join(path, "."))
					if run.want[f] == absent {
						assert.False(t, found, "%s: want the field left out, got %v", where, got)
						continue
					}
					if assert.True(t, found, "%s: field not set", where) {
						assert.Equal(t, run.want[f], got, where)
					}
				}
			}
		})
	}
}

func describeSource(s fieldSource) string {
	if s.flag != "" {
		return "--" + s.flag
	}
	return "<" + s.arg + ">"
}

// scriptAssignment reads the first NAME="value" line of a script.
func scriptAssignment(t *testing.T, path, name string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	m := regexp.MustCompile(`(?m)^` + name + `="([^"]+)"$`).FindSubmatch(raw)
	require.NotEmptyf(t, m, "%s: no %s=\"...\" assignment", path, name)
	return string(m[1])
}

// pseudoVersionRE is the shape of a pkg/apis pseudo-version: no release
// tag, a UTC commit time and the commit's first 12 hex digits.
var pseudoVersionRE = regexp.MustCompile(`^v0\.0\.0-[0-9]{14}-[0-9a-f]{12}$`)

// rancherAPIFieldsLabels is the label that names the Rancher commit of each
// edition's oracle image: the table label_key holds in
// scripts/rancher-api-fields.
var rancherAPIFieldsLabels = map[string]string{
	"community": "org.opencontainers.image.revision",
	"prime":     "org.opencontainers.image.oss.revision",
}

// rancherAPIFieldsImages maps each edition to its image assignment in
// scripts/e2e-fidelity.
var rancherAPIFieldsImages = map[string]string{
	"community": "ORACLE_IMAGE",
	"prime":     "PRIME_ORACLE_IMAGE",
}

// rancherAPIFieldsCatalogTypes is the catalog action request types the
// golden lists, in order: the fixed type list of scripts/rancher-api-fields.
var rancherAPIFieldsCatalogTypes = []string{
	"ChartInstallAction",
	"ChartInstall",
	"ChartUpgradeAction",
	"ChartUpgrade",
	"ChartUninstallAction",
}

// checkRancherAPIFields returns what is wrong with a golden's oracles and
// per-field edition lists against the image references of
// scripts/e2e-fidelity, keyed by edition.
func checkRancherAPIFields(g rancherAPIFields, images map[string]string) []string {
	var problems []string
	for edition := range g.Oracles {
		if _, ok := rancherAPIFieldsLabels[edition]; !ok {
			problems = append(problems, "the golden has an oracle for the unknown edition "+edition)
		}
	}
	for _, edition := range slices.Sorted(maps.Keys(rancherAPIFieldsLabels)) {
		got, ok := g.Oracles[edition]
		if !ok {
			problems = append(problems, "the golden has no "+edition+" oracle")
			continue
		}
		if !pinnedImageRE.MatchString(images[edition]) {
			problems = append(problems, fmt.Sprintf("%s image %q in scripts/e2e-fidelity is not a repository:tag@sha256:digest reference", edition, images[edition]))
		}
		if got.Image != images[edition] {
			problems = append(problems, fmt.Sprintf("%s image is %q, scripts/e2e-fidelity has %q", edition, got.Image, images[edition]))
		}
		if got.Label != rancherAPIFieldsLabels[edition] {
			problems = append(problems, fmt.Sprintf("%s label is %q, want %q", edition, got.Label, rancherAPIFieldsLabels[edition]))
		}
		if !commitRE.MatchString(got.Commit) {
			problems = append(problems, fmt.Sprintf("%s commit %q is not 40 lowercase hex digits", edition, got.Commit))
		} else if !strings.HasSuffix(got.PseudoVersion, got.Commit[:12]) {
			problems = append(problems, fmt.Sprintf("%s pseudo-version %q does not end with the first 12 digits of commit %s", edition, got.PseudoVersion, got.Commit))
		}
		if !pseudoVersionRE.MatchString(got.PseudoVersion) {
			problems = append(problems, fmt.Sprintf("%s pseudo-version %q is not a pkg/apis pseudo-version", edition, got.PseudoVersion))
		}
	}
	for _, r := range g.Resources {
		for f, editions := range r.Fields {
			if len(editions) == 0 {
				problems = append(problems, fmt.Sprintf("%s %s names no edition", r.Resource, f))
			}
			for _, e := range editions {
				if _, ok := rancherAPIFieldsLabels[e]; !ok {
					problems = append(problems, fmt.Sprintf("%s %s names the unknown edition %q", r.Resource, f, e))
				}
			}
		}
	}
	var catalogTypes []string
	for _, c := range g.CatalogActions {
		catalogTypes = append(catalogTypes, c.Type)
		if len(c.Fields) == 0 {
			problems = append(problems, fmt.Sprintf("catalog action %s lists no field", c.Type))
		}
		for f, editions := range c.Fields {
			if len(editions) == 0 {
				problems = append(problems, fmt.Sprintf("catalog action %s %s names no edition", c.Type, f))
			}
			for _, e := range editions {
				if _, ok := g.Oracles[e]; !ok {
					problems = append(problems, fmt.Sprintf("catalog action %s %s names the edition %q, which is not one of the golden's oracles", c.Type, f, e))
				}
			}
		}
	}
	if !slices.Equal(catalogTypes, rancherAPIFieldsCatalogTypes) {
		problems = append(problems, fmt.Sprintf("the golden lists the catalog action types %v, want %v", catalogTypes, rancherAPIFieldsCatalogTypes))
	}
	return problems
}

// commitRE is the shape of a commit id.
var commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// pinnedImageRE is the shape of a pinned image reference: a repository, a
// tag and a sha256 digest.
var pinnedImageRE = regexp.MustCompile(`^[^\s@:]+(:[0-9]+)?(/[^\s@:]+)*:[^\s@:/]+@sha256:[0-9a-f]{64}$`)

func rancherAPIFieldsPinnedImages(t *testing.T) map[string]string {
	t.Helper()
	images := map[string]string{}
	for edition, name := range rancherAPIFieldsImages {
		images[edition] = scriptAssignment(t, "../../scripts/e2e-fidelity", name)
	}
	return images
}

// TestRancherAPIFieldsPinsMatchOracles asserts the golden was written from
// the oracle images pinned in scripts/e2e-fidelity: exactly the editions
// community and prime, each with its image reference (tag and digest), the
// label that names its commit, a 40-digit commit, and a pseudo-version of
// that commit; that every field names only those editions; and that the
// catalog action types are the five the script reads, each field with an
// edition. Bumping an
// oracle image fails until the golden is regenerated. The link from the
// label to the commit is checked by scripts/rancher-api-fields, which
// reads the labels from the registries.
func TestRancherAPIFieldsPinsMatchOracles(t *testing.T) {
	t.Parallel()
	g := loadRancherAPIFields(t)
	assert.Empty(t, checkRancherAPIFields(g, rancherAPIFieldsPinnedImages(t)), "run make rancher-api-fields-update")
}

// TestRancherAPIFieldsPinsMutations asserts the pins check fails for each
// change to an otherwise passing golden or image pin.
func TestRancherAPIFieldsPinsMutations(t *testing.T) {
	t.Parallel()
	images := rancherAPIFieldsPinnedImages(t)
	good := loadRancherAPIFields(t)
	require.Empty(t, checkRancherAPIFields(good, images))

	clone := func(t *testing.T) rancherAPIFields {
		t.Helper()
		raw, err := json.Marshal(good)
		require.NoError(t, err)
		var g rancherAPIFields
		require.NoError(t, json.Unmarshal(raw, &g))
		return g
	}
	firstField := func(g rancherAPIFields) (resource, field string) {
		r := g.Resources[0]
		return r.Resource, slices.Sorted(maps.Keys(r.Fields))[0]
	}
	cases := []struct {
		name   string
		mutate func(g *rancherAPIFields, images map[string]string)
		want   string
	}{
		{"digest changed with the tag kept", func(g *rancherAPIFields, _ map[string]string) {
			o := g.Oracles["prime"]
			o.Image = o.Image[:len(o.Image)-1] + "0"
			if o.Image == good.Oracles["prime"].Image {
				o.Image = o.Image[:len(o.Image)-1] + "1"
			}
			g.Oracles["prime"] = o
		}, "prime image is"},
		{"tag changed", func(g *rancherAPIFields, _ map[string]string) {
			o := g.Oracles["community"]
			o.Image = strings.Replace(o.Image, ":v", ":v9", 1)
			g.Oracles["community"] = o
		}, "community image is"},
		{"pin changed in scripts/e2e-fidelity", func(_ *rancherAPIFields, images map[string]string) {
			images["community"] += "x"
		}, "community image is"},
		{"pin and golden both lost the digest", func(g *rancherAPIFields, images map[string]string) {
			o := g.Oracles["prime"]
			o.Image, _, _ = strings.Cut(o.Image, "@")
			g.Oracles["prime"] = o
			images["prime"] = o.Image
		}, "is not a repository:tag@sha256:digest reference"},
		{"edition removed", func(g *rancherAPIFields, _ map[string]string) {
			delete(g.Oracles, "prime")
		}, "the golden has no prime oracle"},
		{"third edition added", func(g *rancherAPIFields, _ map[string]string) {
			g.Oracles["enterprise"] = g.Oracles["prime"]
		}, "unknown edition enterprise"},
		{"label changed", func(g *rancherAPIFields, _ map[string]string) {
			o := g.Oracles["prime"]
			o.Label = rancherAPIFieldsLabels["community"]
			g.Oracles["prime"] = o
		}, "prime label is"},
		{"commit shortened", func(g *rancherAPIFields, _ map[string]string) {
			o := g.Oracles["community"]
			o.Commit = o.Commit[:39]
			g.Oracles["community"] = o
		}, "community commit"},
		{"commit does not match the pseudo-version", func(g *rancherAPIFields, _ map[string]string) {
			o := g.Oracles["community"]
			o.Commit = strings.Repeat("a", 40)
			g.Oracles["community"] = o
		}, "does not end with the first 12 digits"},
		{"pseudo-version is not a pseudo-version", func(g *rancherAPIFields, _ map[string]string) {
			o := g.Oracles["prime"]
			o.PseudoVersion = "v1.2.3-" + o.Commit[:12]
			g.Oracles["prime"] = o
		}, "is not a pkg/apis pseudo-version"},
		{"field list emptied", func(g *rancherAPIFields, _ map[string]string) {
			res, f := firstField(*g)
			for _, r := range g.Resources {
				if r.Resource == res {
					r.Fields[f] = nil
				}
			}
		}, "names no edition"},
		{"field names an unknown edition", func(g *rancherAPIFields, _ map[string]string) {
			res, f := firstField(*g)
			for _, r := range g.Resources {
				if r.Resource == res {
					r.Fields[f] = append(r.Fields[f], "v2.15.2")
				}
			}
		}, "names the unknown edition"},
		{"catalog action type removed", func(g *rancherAPIFields, _ map[string]string) {
			g.CatalogActions = g.CatalogActions[1:]
		}, "the golden lists the catalog action types"},
		{"catalog action type added", func(g *rancherAPIFields, _ map[string]string) {
			g.CatalogActions = append(g.CatalogActions, g.CatalogActions[0])
		}, "the golden lists the catalog action types"},
		{"catalog action types out of order", func(g *rancherAPIFields, _ map[string]string) {
			g.CatalogActions[0], g.CatalogActions[1] = g.CatalogActions[1], g.CatalogActions[0]
		}, "the golden lists the catalog action types"},
		{"catalog action without fields", func(g *rancherAPIFields, _ map[string]string) {
			g.CatalogActions[0].Fields = nil
		}, "lists no field"},
		{"catalog action field emptied", func(g *rancherAPIFields, _ map[string]string) {
			c := g.CatalogActions[0]
			c.Fields[slices.Sorted(maps.Keys(c.Fields))[0]] = nil
		}, "catalog action ChartInstallAction"},
		{"catalog action field names an edition that is not an oracle", func(g *rancherAPIFields, _ map[string]string) {
			c := g.CatalogActions[0]
			f := slices.Sorted(maps.Keys(c.Fields))[0]
			c.Fields[f] = append(c.Fields[f], "v2.15.2")
		}, "which is not one of the golden's oracles"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := clone(t)
			imgs := maps.Clone(images)
			tc.mutate(&g, imgs)
			problems := checkRancherAPIFields(g, imgs)
			require.NotEmpty(t, problems)
			assert.Contains(t, strings.Join(problems, "\n"), tc.want)
		})
	}
}

// fieldRecorder is the ClusterClient and ClusterClientFactory of the
// field-coverage dry-runs: it records the first dry-run object sent to
// each API resource and answers every create with a copy of what it got.
type fieldRecorder struct {
	dryRuns map[string]*unstructured.Unstructured
}

func (r *fieldRecorder) Create(_ context.Context, gvr schema.GroupVersionResource, _ string, obj *unstructured.Unstructured, dryRun bool) (*unstructured.Unstructured, error) {
	if dryRun {
		if r.dryRuns == nil {
			r.dryRuns = map[string]*unstructured.Unstructured{}
		}
		if _, ok := r.dryRuns[gvr.Resource]; !ok {
			r.dryRuns[gvr.Resource] = obj.DeepCopy()
		}
	}
	out := obj.DeepCopy()
	if out.GetName() == "" {
		out.SetName("preview")
	}
	return out, nil
}

// Get returns the cloud-credential lookup of create cluster, the project
// lookup of create secret --project and the namespace lookup of create
// k3k-cluster.
func (r *fieldRecorder) Get(_ context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	if gvr.Resource == "projects" {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "management.cattle.io/v3", "kind": "Project",
			"metadata": map[string]any{"name": name, "namespace": ns},
			"status":   map[string]any{"backingNamespace": ns + "-" + name},
		}}, nil
	}
	if gvr.Resource == "secrets" {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Secret",
			"metadata": map[string]any{"name": name, "namespace": ns},
		}}, nil
	}
	if gvr.Resource == "namespaces" {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "Namespace",
			"metadata": map[string]any{"name": name},
		}}, nil
	}
	return nil, fmt.Errorf("fieldRecorder: unexpected get %s %s/%s", gvr.Resource, ns, name)
}

func (r *fieldRecorder) List(context.Context, schema.GroupVersionResource, string, string) (*unstructured.UnstructuredList, error) {
	return &unstructured.UnstructuredList{}, nil
}

func (r *fieldRecorder) Update(context.Context, schema.GroupVersionResource, string, *unstructured.Unstructured, bool) (*unstructured.Unstructured, error) {
	return nil, errors.New("fieldRecorder: unexpected update")
}

func (r *fieldRecorder) Delete(context.Context, schema.GroupVersionResource, string, string, string, bool) error {
	return errors.New("fieldRecorder: unexpected delete")
}

func (r *fieldRecorder) Logs(context.Context, string, string, engine.LogOptions) (string, error) {
	return "", errors.New("fieldRecorder: unexpected logs")
}

func (r *fieldRecorder) PostReview(context.Context, engine.ReviewRequest) (engine.ReviewResponse, error) {
	return engine.ReviewResponse{}, errors.New("fieldRecorder: unexpected review")
}

func (r *fieldRecorder) ServerResources(context.Context) ([]engine.APIResource, error) {
	return nil, errors.New("fieldRecorder: unexpected discovery")
}

func (r *fieldRecorder) Cluster(context.Context, string) (engine.ClusterClient, error) {
	return r, nil
}

func (r *fieldRecorder) ImpersonatedCluster(context.Context, string, engine.Impersonation) (engine.ClusterClient, error) {
	return r, nil
}

func (r *fieldRecorder) ResolveCluster(_ context.Context, s string) (string, error) { return s, nil }

// fieldCoverageRoots has no root client: create cluster's version check
// degrades to no warning without one, and oidc-client's Plan needs none.
type fieldCoverageRoots struct{}

func (fieldCoverageRoots) Root() (engine.RootClient, error) {
	return nil, errors.New("fieldCoverageRoots: no root client")
}

// fieldCoverageSource serves --password-stdin.
type fieldCoverageSource struct{ body string }

func (s fieldCoverageSource) Read(string) ([]byte, error) { return []byte(s.body + "\n"), nil }

// authConfigExcludedStructs are the structs of the golden's auth config types
// that are never an AuthConfig object's type on their own, each with the
// reason. They have no fixture in
// internal/engine/kinds/testdata/authconfig-fixtures.json.
var authConfigExcludedStructs = map[string]string{
	"LdapConfig": "the base struct that OpenLdapConfig and FreeIpaConfig embed; Rancher saves no object of this type",
	"SamlConfig": "the base struct that the SAML auth providers embed; it has no client type constant and Rancher saves no object of this type",
}

// authConfigMainOnlyFixtures lists the types of the fixtures in
// internal/engine/kinds/testdata/authconfig-fixtures.json that the golden has
// no auth config struct for, because only Rancher main has them, each with the
// reason. Remove an entry when the golden gains the type.
var authConfigMainOnlyFixtures = map[string]string{}

func authConfigFixtureTypes(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(authConfigFixturesPath)
	require.NoError(t, err)
	var cases []struct {
		Type string `json:"type"`
	}
	require.NoError(t, json.Unmarshal(raw, &cases))
	out := map[string]bool{}
	for _, c := range cases {
		out[c.Type] = true
	}
	return out
}

// authConfigCovers reports whether the authconfig row's own redaction hides
// the value at a dotted json path.
func authConfigCovers(t *testing.T) func(path string) bool {
	t.Helper()
	row, ok := kinds.ByKey("authconfig")
	require.True(t, ok)
	r := row.Redaction()
	return func(path string) bool { return r.Covers(strings.Split(path, ".")) }
}

// checkAuthConfigGolden returns what is wrong with the golden's auth config
// sections: an excluded struct with no reason or not in the golden; a struct
// with no client type constant that is not excluded; a struct that is not
// excluded and has no fixture; a password-tagged field or an entry of Rancher's
// secret field lists that the row's redaction does not hide; a secret field
// entry for a type the golden's types do not list; an entry with no edition or
// an unknown one; and a client pseudo-version that does not name the commit.
func checkAuthConfigGolden(g rancherAPIFields, fixtureTypes map[string]bool, excluded map[string]string, covers func(path string) bool) []string {
	var problems []string
	inGolden := map[string]bool{}
	constants := map[string]bool{}
	checkEditions := func(what string, editions []string) {
		if len(editions) == 0 {
			problems = append(problems, what+" names no edition")
		}
		for _, e := range editions {
			if _, ok := g.Oracles[e]; !ok {
				problems = append(problems, fmt.Sprintf("%s names the edition %q, which is not one of the golden's oracles", what, e))
			}
		}
	}
	for _, t := range g.AuthConfigTypes {
		inGolden[t.Struct] = true
		if t.Constant != "" {
			constants[t.Constant] = true
		}
		checkEditions("auth config type "+t.Struct, t.Editions)
		_, isExcluded := excluded[t.Struct]
		switch {
		case isExcluded:
		case t.Constant == "":
			problems = append(problems, fmt.Sprintf("auth config struct %s has no client type constant and is not in the exclusion list", t.Struct))
		case !fixtureTypes[t.Constant]:
			problems = append(problems, fmt.Sprintf("auth config struct %s (type %s) has no fixture in internal/engine/kinds/testdata/authconfig-fixtures.json and is not in the exclusion list", t.Struct, t.Constant))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(excluded)) {
		if excluded[name] == "" {
			problems = append(problems, fmt.Sprintf("the exclusion of %s has no reason", name))
		}
		if !inGolden[name] {
			problems = append(problems, fmt.Sprintf("the exclusion list names %s, which is not an auth config struct of the golden", name))
		}
	}
	for _, p := range g.AuthConfigPasswordFields {
		checkEditions(fmt.Sprintf("password field %s %s", p.Struct, p.Path), p.Editions)
		if !inGolden[p.Struct] {
			problems = append(problems, fmt.Sprintf("password field %s %s names a struct that is not in the golden's types", p.Struct, p.Path))
		}
		if !covers(p.Path) {
			problems = append(problems, fmt.Sprintf("the password field %s of %s is not hidden by the authconfig row", p.Path, p.Struct))
		}
	}
	for _, f := range g.AuthConfigSecretFields {
		checkEditions(fmt.Sprintf("secret field %s %s", f.Type, f.Path), f.Editions)
		if !constants[f.Type] {
			problems = append(problems, fmt.Sprintf("the secret field %s of %s names a type that is not in the golden's per-type section", f.Path, f.Type))
		}
		if !covers(f.Path) {
			problems = append(problems, fmt.Sprintf("the secret field %s of %s is not hidden by the authconfig row", f.Path, f.Type))
		}
	}
	for edition, o := range g.Oracles {
		if !pseudoVersionRE.MatchString(o.ClientPseudoVersion) || (len(o.Commit) >= 12 && !strings.HasSuffix(o.ClientPseudoVersion, o.Commit[:12])) {
			problems = append(problems, fmt.Sprintf("%s client pseudo-version %q is not a pkg/client pseudo-version of commit %s", edition, o.ClientPseudoVersion, o.Commit))
		}
	}
	return problems
}

// checkAuthConfigFixtureTypes returns what is wrong with the fixture types
// against the golden: a fixture type that is not the client type constant of
// any auth config struct of the golden and is not in mainOnly (the fixture
// types that only Rancher main has, each with a reason); a mainOnly entry with
// no reason; and a mainOnly entry whose type the golden has now.
func checkAuthConfigFixtureTypes(g rancherAPIFields, fixtureTypes map[string]bool, mainOnly map[string]string) []string {
	var problems []string
	constants := map[string]bool{}
	for _, t := range g.AuthConfigTypes {
		constants[t.Constant] = true
	}
	for _, typ := range slices.Sorted(maps.Keys(fixtureTypes)) {
		if _, ok := mainOnly[typ]; !constants[typ] && !ok {
			problems = append(problems, fmt.Sprintf("the golden has no auth config struct for the fixture type %s, and authConfigMainOnlyFixtures does not list it", typ))
		}
	}
	for _, typ := range slices.Sorted(maps.Keys(mainOnly)) {
		if mainOnly[typ] == "" {
			problems = append(problems, fmt.Sprintf("the entry %s of authConfigMainOnlyFixtures has no reason", typ))
		}
		if constants[typ] {
			problems = append(problems, fmt.Sprintf("the golden has an auth config struct for %s now: remove its entry from authConfigMainOnlyFixtures", typ))
		}
	}
	return problems
}

// TestRancherAPIFieldsAuthConfigFixturesAreKnown asserts every fixture type is
// the type of an auth config struct of the golden or is in
// authConfigMainOnlyFixtures with a reason. A mistyped fixture type, or a
// fixture for a type Rancher dropped, fails the test.
func TestRancherAPIFieldsAuthConfigFixturesAreKnown(t *testing.T) {
	t.Parallel()
	g := loadRancherAPIFields(t)
	require.NotEmpty(t, g.AuthConfigTypes)
	fixtureTypes := authConfigFixtureTypes(t)
	require.NotEmpty(t, fixtureTypes)
	assert.Empty(t, checkAuthConfigFixtureTypes(g, fixtureTypes, authConfigMainOnlyFixtures))

	// The rows below need a fixture type that no auth config struct of the
	// golden has, whatever the pinned Rancher versions are. They add a type
	// Rancher does not define to the real fixture types.
	const fakeType = "notARancherAuthConfig"
	withFake := maps.Clone(fixtureTypes)
	withFake[fakeType] = true
	for _, tc := range []struct {
		name         string
		fixtureTypes map[string]bool
		mainOnly     map[string]string
		want         string
	}{
		{"a mistyped fixture type", map[string]bool{"githubConfg": true}, nil, "the golden has no auth config struct for the fixture type githubConfg"},
		{"the entry for a type the golden lacks is removed", withFake, map[string]string{}, "the golden has no auth config struct for the fixture type " + fakeType},
		{"an entry with no reason", withFake, map[string]string{fakeType: ""}, "the entry " + fakeType + " of authConfigMainOnlyFixtures has no reason"},
		{"an entry for a type the golden has now", withFake, map[string]string{fakeType: "a reason", "githubConfig": "a reason"}, "the golden has an auth config struct for githubConfig now"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			problems := checkAuthConfigFixtureTypes(g, tc.fixtureTypes, tc.mainOnly)
			require.NotEmpty(t, problems)
			assert.Contains(t, strings.Join(problems, "\n"), tc.want)
		})
	}
}

// TestRancherAPIFieldsAuthConfigSecretsAreHidden asserts the golden's auth
// config sections against the authconfig row: every struct that embeds
// AuthConfig has a client type constant and a fixture in
// internal/engine/kinds/testdata/authconfig-fixtures.json unless the exclusion
// list names it with a reason, every password-tagged field and every entry of
// Rancher's secret field lists is hidden by the row's own redaction, and every
// type those lists name is one of the golden's types.
func TestRancherAPIFieldsAuthConfigSecretsAreHidden(t *testing.T) {
	t.Parallel()
	g := loadRancherAPIFields(t)
	require.NotEmpty(t, g.AuthConfigTypes)
	require.NotEmpty(t, g.AuthConfigPasswordFields)
	require.NotEmpty(t, g.AuthConfigSecretFields)
	assert.Empty(t, checkAuthConfigGolden(g, authConfigFixtureTypes(t), authConfigExcludedStructs, authConfigCovers(t)), "run make rancher-api-fields-update")
}

// TestRancherAPIFieldsAuthConfigMutations asserts the auth config check fails
// for each change to an otherwise passing golden or exclusion list.
func TestRancherAPIFieldsAuthConfigMutations(t *testing.T) {
	t.Parallel()
	good := loadRancherAPIFields(t)
	fixtureTypes := authConfigFixtureTypes(t)
	covers := authConfigCovers(t)
	require.Empty(t, checkAuthConfigGolden(good, fixtureTypes, authConfigExcludedStructs, covers))

	clone := func(t *testing.T) rancherAPIFields {
		t.Helper()
		raw, err := json.Marshal(good)
		require.NoError(t, err)
		var g rancherAPIFields
		require.NoError(t, json.Unmarshal(raw, &g))
		return g
	}
	both := []string{"community", "prime"}
	cases := []struct {
		name   string
		mutate func(g *rancherAPIFields, excluded map[string]string)
		want   string
	}{
		{"a new type with a constant that has no fixture", func(g *rancherAPIFields, _ map[string]string) {
			g.AuthConfigTypes = append(g.AuthConfigTypes, struct {
				Struct   string   `json:"struct"`
				Constant string   `json:"constant"`
				Editions []string `json:"editions"`
			}{"NewProviderConfig", "newProviderConfig", both})
		}, "has no fixture"},
		{"a new type with no constant", func(g *rancherAPIFields, _ map[string]string) {
			g.AuthConfigTypes = append(g.AuthConfigTypes, struct {
				Struct   string   `json:"struct"`
				Constant string   `json:"constant"`
				Editions []string `json:"editions"`
			}{"NewProviderConfig", "", both})
		}, "has no client type constant"},
		{"a new password field that no hidden path of the row covers", func(g *rancherAPIFields, _ map[string]string) {
			g.AuthConfigPasswordFields = append(g.AuthConfigPasswordFields, struct {
				Struct   string   `json:"struct"`
				Path     string   `json:"path"`
				Editions []string `json:"editions"`
			}{"OKTAConfig", "openLdapConfig.bindSecret", both})
		}, "is not hidden by the authconfig row"},
		{"a nested password field covered only by its last segment", func(g *rancherAPIFields, _ map[string]string) {
			g.AuthConfigPasswordFields = append(g.AuthConfigPasswordFields, struct {
				Struct   string   `json:"struct"`
				Path     string   `json:"path"`
				Editions []string `json:"editions"`
			}{"OKTAConfig", "ldap.serviceAccountPassword", both})
		}, "is not hidden by the authconfig row"},
		{"a new secret field entry that no path covers", func(g *rancherAPIFields, _ map[string]string) {
			g.AuthConfigSecretFields = append(g.AuthConfigSecretFields, struct {
				Type     string   `json:"type"`
				Path     string   `json:"path"`
				Editions []string `json:"editions"`
			}{"githubConfig", "webhookSecret", both})
		}, "the secret field webhookSecret of githubConfig is not hidden"},
		{"a secret field entry for a type the golden lacks", func(g *rancherAPIFields, _ map[string]string) {
			g.AuthConfigTypes = slices.DeleteFunc(g.AuthConfigTypes, func(t struct {
				Struct   string   `json:"struct"`
				Constant string   `json:"constant"`
				Editions []string `json:"editions"`
			}) bool {
				return t.Struct == "OKTAConfig" || t.Struct == "ShibbolethConfig"
			})
		}, "names a type that is not in the golden's per-type section"},
		{"an exclusion without a reason", func(_ *rancherAPIFields, excluded map[string]string) {
			excluded["LdapConfig"] = ""
		}, "the exclusion of LdapConfig has no reason"},
		{"an exclusion removed", func(_ *rancherAPIFields, excluded map[string]string) {
			delete(excluded, "SamlConfig")
		}, "has no client type constant and is not in the exclusion list"},
		{"an exclusion that names no struct of the golden", func(_ *rancherAPIFields, excluded map[string]string) {
			excluded["GoneConfig"] = "a base struct"
		}, "which is not an auth config struct of the golden"},
		{"a type with no edition", func(g *rancherAPIFields, _ map[string]string) {
			g.AuthConfigTypes[0].Editions = nil
		}, "names no edition"},
		{"a client pseudo-version of another commit", func(g *rancherAPIFields, _ map[string]string) {
			o := g.Oracles["community"]
			o.ClientPseudoVersion = "v0.0.0-20260101000000-aaaaaaaaaaaa"
			g.Oracles["community"] = o
		}, "client pseudo-version"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := clone(t)
			excluded := maps.Clone(authConfigExcludedStructs)
			tc.mutate(&g, excluded)
			problems := checkAuthConfigGolden(g, fixtureTypes, excluded, covers)
			require.NotEmpty(t, problems)
			assert.Contains(t, strings.Join(problems, "\n"), tc.want)
		})
	}
}
