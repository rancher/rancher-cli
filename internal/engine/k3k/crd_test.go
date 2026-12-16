package k3k

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

// crdSchema is the openAPIV3Schema of v1beta1 in the recorded copy of the
// k3k Cluster CRD (testdata/k3k.io_clusters.yaml, written by make
// k3k-crd-update without the description fields).
func crdSchema(t *testing.T) map[string]any {
	t.Helper()
	data, err := os.ReadFile("testdata/k3k.io_clusters.yaml")
	require.NoError(t, err)
	var crd map[string]any
	require.NoError(t, yaml.Unmarshal(data, &crd))
	spec, _ := crd["spec"].(map[string]any)
	require.Equal(t, "k3k.io", spec["group"])
	versions, _ := spec["versions"].([]any)
	for _, v := range versions {
		version, _ := v.(map[string]any)
		if version["name"] != Version {
			continue
		}
		s, _ := version["schema"].(map[string]any)
		schema, ok := s["openAPIV3Schema"].(map[string]any)
		require.True(t, ok, "the CRD has no openAPIV3Schema for %s", Version)
		return schema
	}
	require.FailNow(t, "the CRD has no version "+Version)
	return nil
}

// schemaAt walks the schema along path: a property, the additionalProperties
// of a map, or "[]" for the items of a list.
func schemaAt(schema map[string]any, path []string) (map[string]any, bool) {
	s := schema
	for _, seg := range path {
		if seg == "[]" {
			items, ok := s["items"].(map[string]any)
			if !ok {
				return nil, false
			}
			s = items
			continue
		}
		props, _ := s["properties"].(map[string]any)
		if next, ok := props[seg].(map[string]any); ok {
			s = next
			continue
		}
		if extra, ok := s["additionalProperties"].(map[string]any); ok {
			s = extra
			continue
		}
		return nil, false
	}
	return s, true
}

// acceptsValue reports whether the schema's type takes value.
func acceptsValue(s map[string]any, value any) bool {
	want := ""
	switch value.(type) {
	case string:
		want = "string"
	case int64:
		want = "integer"
	case bool:
		want = "boolean"
	default:
		return false
	}
	if s["type"] == want {
		return true
	}
	if s["x-kubernetes-int-or-string"] == true && (want == "string" || want == "integer") {
		return true
	}
	return false
}

// leaves calls fn with the path and value of every scalar in v; a list item
// is the path segment "[]".
func leaves(v any, path []string, fn func(path []string, value any)) {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			leaves(x[k], append(slices.Clone(path), k), fn)
		}
	case []any:
		for _, item := range x {
			leaves(item, append(slices.Clone(path), "[]"), fn)
		}
	default:
		fn(path, v)
	}
}

// fieldFlagCases sets every field flag at least once, with the flags each
// one needs.
func fieldFlagCases() map[string]input {
	b := baseInput()
	virtual := b.with(flagMode, "virtual")
	return map[string]input{
		"mode":                     virtual,
		"servers":                  b.with(flagServers, "3"),
		"agents":                   virtual.with(flagAgents, "2"),
		"k8s-version":              b.with(flagVersion, "v1.35.10+k3s1"),
		"persistence":              b.with(flagPersistenceType, "dynamic").with(flagStorageClassName, "local-path").with(flagStorageRequestSize, "5Gi"),
		"cidrs and dns":            b.with(flagClusterCIDR, "10.52.0.0/16").with(flagServiceCIDR, "10.53.0.0/16").with(flagClusterDNS, "10.53.0.10"),
		"ingress":                  b.with(flagExpose, "ingress").with(flagTLSSAN, []string{"vc.example.com", "10.0.0.5"}).with(flagIngressClassName, "nginx"),
		"load-balancer":            b.with(flagExpose, "load-balancer").with(flagServerPort, "6443").with(flagEtcdPort, "2379"),
		"node-port":                b.with(flagExpose, "node-port").with(flagServerPort, "30443").with(flagEtcdPort, "30379"),
		"none":                     b.with(flagExpose, "none"),
		"server args and envs":     b.with(flagServerArg, []string{"--disable=traefik"}).with(flagServerEnv, []string{"A=1"}),
		"agent args and envs":      virtual.with(flagAgentArg, []string{"--node-label=a=b"}).with(flagAgentEnv, []string{"B=2"}),
		"node-selector":            b.with(flagNodeSelector, []string{"kubernetes.io/os=linux", "pool=vc"}),
		"sync":                     b.with(flagSyncIngresses, true).with(flagSyncPriorityClasses, false).with(flagSyncStorageClasses, true),
		"ephemeral persistence":    b.with(flagPersistenceType, "ephemeral"),
		"hcp with an exposure":     b.with(flagMode, "hcp").with(flagExpose, "node-port"),
		"one server and no agents": virtual.with(flagServers, "1").with(flagAgents, "0"),
	}
}

// TestEveryFieldFlagWritesAFieldTheCRDHas asserts that every flag of create
// k3k-cluster that sets a field writes a path that the recorded k3k Cluster CRD
// has, with a value of the type that the CRD gives it, and that the cases set
// every such flag: a new flag fails until it has a case.
func TestEveryFieldFlagWritesAFieldTheCRDHas(t *testing.T) {
	t.Parallel()
	schema := crdSchema(t)
	set := map[string]bool{}
	for name, in := range fieldFlagCases() {
		for _, f := range fieldFlags() {
			if in.IsSet(f.Name) {
				set[f.Name] = true
			}
		}
		o, err := readOptions(in)
		require.NoError(t, err, name)
		require.NoError(t, o.checkMode(""), name)
		obj := build("vc1", "vc", o.spec)
		leaves(obj.Object["spec"], []string{"spec"}, func(path []string, value any) {
			s, ok := schemaAt(schema, path)
			if assert.True(t, ok, "%s: the CRD has no field %s", name, strings.Join(path, ".")) {
				assert.True(t, acceptsValue(s, value), "%s: the CRD field %s does not take %T %v", name, strings.Join(path, "."), value, value)
			}
		})
	}
	for _, f := range fieldFlags() {
		assert.True(t, set[f.Name], "--%s has no case in fieldFlagCases", f.Name)
	}
}

// TestModeEnumIsTheCRDEnum asserts the values of --mode are the enum of
// spec.mode in the recorded CRD, in its order.
func TestModeEnumIsTheCRDEnum(t *testing.T) {
	t.Parallel()
	s, ok := schemaAt(crdSchema(t), []string{"spec", "mode"})
	require.True(t, ok)
	var want []string
	for _, v := range s["enum"].([]any) {
		want = append(want, v.(string))
	}
	assert.Equal(t, want, flagEnum(t, flagMode))
	assert.Equal(t, want, Modes)
}

// TestPersistenceTypeEnumIsK3ksPersistenceModes asserts the values of
// --persistence-type are the PersistenceMode constants of k3k's API types,
// recorded with the CRD in testdata/k3k-persistence-modes.json, and that the
// CRD itself still has no enum for the field (when it gets one, the flag
// must equal it too).
func TestPersistenceTypeEnumIsK3ksPersistenceModes(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/k3k-persistence-modes.json")
	require.NoError(t, err)
	var recorded struct {
		Tag   string   `json:"tag"`
		Modes []string `json:"modes"`
	}
	require.NoError(t, json.Unmarshal(data, &recorded))
	require.NotEmpty(t, recorded.Modes)
	assert.ElementsMatch(t, recorded.Modes, flagEnum(t, flagPersistenceType))
	assert.ElementsMatch(t, recorded.Modes, PersistenceTypes)
	s, ok := schemaAt(crdSchema(t), []string{"spec", "persistence", "type"})
	require.True(t, ok)
	if enum, has := s["enum"].([]any); has {
		var crd []string
		for _, v := range enum {
			crd = append(crd, fmt.Sprint(v))
		}
		assert.ElementsMatch(t, crd, PersistenceTypes, "the CRD has an enum for spec.persistence.type now")
	}
}

// TestServerPortWithALoadBalancerNeedsK3k130 asserts --server-port with
// --expose load-balancer is refused on a host whose k3k app is older than
// 1.3.0, read as the Rancher UI reads it (a pre-release of 1.3.0 counts as
// 1.3.0, a missing part as 0), and allowed on 1.3.0 and later, when the
// version cannot be read, and with node-port.
func TestServerPortWithALoadBalancerNeedsK3k130(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "1.3.0", LoadBalancerServerPortSince)
	lb := options{expose: "load-balancer", typed: []string{flagExpose, flagServerPort}}
	np := options{expose: "node-port", typed: []string{flagExpose, flagServerPort}}
	for _, c := range []struct {
		o       options
		version string
		refused bool
	}{
		{lb, "v1.2.1", true},
		{lb, "1.2.9", true},
		{lb, "v1.3.0-rc2", false},
		{lb, "v1.2", true},
		{lb, "v1.2.1-rc3", true},
		{lb, "v1.3.0", false},
		{lb, "1.3.1", false},
		{lb, "v2.0.0", false},
		{lb, "", false},
		{lb, "not-a-version", false},
		{np, "v1.2.1", false},
		{options{expose: "load-balancer", typed: []string{flagExpose, flagEtcdPort}}, "v1.2.1", false},
	} {
		err := checkServerPort(c.o, hostApps{listed: true, count: 1, version: c.version}, "c-host")
		if c.refused {
			require.ErrorContains(t, err, "needs k3k 1.3.0 or later", "%s %s", c.o.expose, c.version)
			continue
		}
		assert.NoError(t, err, "%s %s", c.o.expose, c.version)
	}
}

// flagEnum is the enum of a flag of create k3k-cluster.
func flagEnum(t *testing.T, name string) []string {
	t.Helper()
	for _, f := range (createCmd{}).Describe().Flags {
		if f.Name == name {
			return f.Enum
		}
	}
	require.FailNow(t, "no flag --"+name)
	return nil
}
