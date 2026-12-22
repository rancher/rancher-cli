package k3k

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const testURL = "https://rancher.example.com/v3/import/secret-token-abc_c-vc.yaml"

func planVC(t *testing.T, w *vcWorld, in input) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	return vcCmd(w).Plan(t.Context(), in)
}

func outcomes(objs []safety.Object) map[string]string {
	out := map[string]string{}
	for _, o := range objs {
		out[o.Kind+" "+o.Name] = o.Outcome
	}
	return out
}

// TestCreateVirtualClusterWritesWhatTheRancherUIWrites asserts the objects of
// a first run: the dry-runs of the provisioning cluster, the k3k Cluster, the
// ConfigMap, the Job and the Secret, then the real creates in the order
// provisioning cluster, k3k Cluster, ConfigMap, Secret, Job, the annotations of
// the provisioning cluster, the two labels with the Rancher cluster id and the
// uid on each of the four host objects and on no other object, and the manifest
// URL in the Secret only.
func TestCreateVirtualClusterWritesWhatTheRancherUIWrites(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	eff, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"k3k-cluster vc/vc1":                     safety.OutcomeWillBeCreated,
		"provisioning-cluster fleet-default/vc1": safety.OutcomeWillBeCreated,
		"configmap vc/import-vc1":                safety.OutcomeWillBeCreated,
		"secret vc/import-vc1":                   safety.OutcomeWillBeCreated,
		"job vc/import-vc1":                      safety.OutcomeWillBeCreated,
	}, outcomes(eff.Objects))
	assert.True(t, eff.Destructive, "a run that writes a Secret is destructive")
	var dry []string
	for _, c := range w.writes() {
		if c.dryRun {
			dry = append(dry, c.String())
		}
	}
	assert.Equal(t, []string{
		"local create clusters fleet-default/vc1 (dry-run)",
		"c-host create clusters vc/vc1 (dry-run)",
		"c-host create configmaps vc/import-vc1 (dry-run)",
		"c-host create jobs vc/import-vc1 (dry-run)",
		"c-host create secrets vc/import-vc1 (dry-run)",
	}, dry)

	_, err = exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{
		"local create clusters fleet-default/vc1",
		"c-host create clusters vc/vc1",
		"c-host create configmaps vc/import-vc1",
		"c-host create secrets vc/import-vc1",
		"c-host create jobs vc/import-vc1",
	}, w.realWrites())
	wantLabels := map[string]string{"cli.rancher.io/virtual-cluster-id": "c-vc", "cli.rancher.io/virtual-cluster-uid": "uid-vc1"}
	for _, host := range []struct{ resource, name string }{{"clusters", "vc1"}, {"configmaps", "import-vc1"}, {"secrets", "import-vc1"}, {"jobs", "import-vc1"}} {
		o := w.get("c-host", host.resource, "vc", host.name)
		require.NotNil(t, o, host.resource)
		assert.Equal(t, wantLabels, o.GetLabels(), host.resource)
	}
	assert.Empty(t, w.get("local", "clusters", "fleet-default", "vc1").GetLabels(), "the provisioning cluster has no label")

	prov := w.get("local", "clusters", "fleet-default", "vc1")
	require.NotNil(t, prov)
	assert.Equal(t, map[string]string{
		"ui.rancher/provider":                            "k3k",
		"ui.rancher/parent-cluster":                      "c-host",
		"ui.rancher/parent-cluster-display":              "prod",
		"ui.rancher/k3k-namespace":                       "vc",
		"ui.rancher/k3k-mode":                            "shared",
		"rancher.io/imported-cluster-version-management": "false",
		"field.cattle.io/creatorId":                      "u-abc",
	}, prov.GetAnnotations())
	_, hasSpec := prov.Object["spec"]
	assert.False(t, hasSpec, "the provisioning cluster has no spec, as the Rancher UI writes it")

	job := w.get("c-host", "jobs", "vc", "import-vc1")
	require.NotNil(t, job)
	assert.Equal(t, testURL, importURL(t, w))
	cm := w.get("c-host", "configmaps", "vc", "import-vc1")
	require.NotNil(t, cm)
	script, _, _ := unstructured.NestedString(cm.Object, "data", scriptKey)
	assert.Equal(t, scriptHash(script), job.GetAnnotations()[ImportScriptAnnotation])
	image, _, _ := unstructured.NestedSlice(job.Object, "spec", "template", "spec", "containers")
	assert.Equal(t, defaultShellImage, image[0].(map[string]any)["image"])
}

// TestCreateVirtualClusterPlanDisplayIdentity asserts the Effect shows the
// provisioning cluster by the virtual cluster's name, never with a "*" marker,
// and that the committed result shows the virtual cluster.
func TestCreateVirtualClusterPlanDisplayIdentity(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	eff, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	assert.Equal(t, "provisioning-cluster", eff.DisplayKind)
	assert.Equal(t, "vc1", eff.DisplayName)
	res, err := exec(t.Context())
	require.NoError(t, err)
	data, ok := res.Data.(map[string]any)
	require.True(t, ok, "%T", res.Data)
	assert.Equal(t, "vc1", data["name"])
	assert.NotContains(t, res.Text, "*")
}

func importURL(t *testing.T, w *vcWorld) string {
	t.Helper()
	job := w.get("c-host", "jobs", "vc", "import-vc1")
	require.NotNil(t, job)
	containers, _, _ := unstructured.NestedSlice(job.Object, "spec", "template", "spec", "containers")
	require.Len(t, containers, 1)
	var env map[string]any
	for _, e := range containers[0].(map[string]any)["env"].([]any) {
		if m := e.(map[string]any); m["name"] == importURLVariable {
			env = m
		}
	}
	require.NotNil(t, env, "the Job has %s", importURLVariable)
	assert.Nil(t, env["value"], "the Job has no URL of its own")
	ref, _, _ := unstructured.NestedStringMap(env, "valueFrom", "secretKeyRef")
	assert.Equal(t, map[string]string{"name": "import-vc1", "key": urlKey}, ref)
	secret := w.get("c-host", "secrets", "vc", "import-vc1")
	require.NotNil(t, secret)
	url, _, _ := unstructured.NestedString(secret.Object, "stringData", urlKey)
	return url
}

// TestTheRancherUIDefaultsOfCreateVirtualCluster asserts each default of the
// Rancher UI form's k3k Cluster: with no field flag, create virtual-cluster
// writes the default or the CRD has the same default, and create k3k-cluster
// writes none of the defaults that differ from the CRD's.
func TestTheRancherUIDefaultsOfCreateVirtualCluster(t *testing.T) {
	t.Parallel()
	uiDefaults := []struct {
		path  []string
		value any
	}{
		{[]string{"mode"}, "shared"},
		{[]string{"agents"}, int64(0)},
		{[]string{"servers"}, int64(1)},
		{[]string{"persistence", "storageRequestSize"}, "5Gi"},
		{[]string{"persistence", "type"}, "dynamic"},
		{[]string{"sync", "storageClasses", "enabled"}, true},
	}
	schema := crdSchema(t)
	w := newVCWorld()
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)
	vc := w.get("c-host", "clusters", "vc", "vc1")
	require.NotNil(t, vc)
	spec, _, _ := unstructured.NestedMap(vc.Object, "spec")

	c := newClient()
	_, k3kExec, err := plan(t, c, baseInput())
	require.NoError(t, err)
	_, err = k3kExec(t.Context())
	require.NoError(t, err)
	plain := created(t, c)

	for _, d := range uiDefaults {
		written, found, _ := unstructured.NestedFieldNoCopy(spec, d.path...)
		field, ok := schemaAt(schema, append([]string{"spec"}, d.path...))
		require.True(t, ok, "the CRD has spec.%s", strings.Join(d.path, "."))
		crdDefault, hasDefault := field["default"]
		if found {
			assert.Equal(t, normalize(d.value), normalize(written), "create virtual-cluster writes the Rancher UI's spec.%s", strings.Join(d.path, "."))
		} else {
			require.True(t, hasDefault, "spec.%s is not written, and the CRD has no default for it", strings.Join(d.path, "."))
			assert.Equal(t, normalize(d.value), normalize(crdDefault), "spec.%s is not written, and the CRD's default differs from the Rancher UI's", strings.Join(d.path, "."))
		}
		if !hasDefault || !assert.ObjectsAreEqual(normalize(d.value), normalize(crdDefault)) {
			_, inPlain, _ := unstructured.NestedFieldNoCopy(plain, d.path...)
			assert.False(t, inPlain, "create k3k-cluster keeps k3k's default of spec.%s", strings.Join(d.path, "."))
		}
	}
}

// TestCreateVirtualClusterUnderAPolicyCopiesThePolicySync asserts that a
// policy's sync replaces the Rancher UI default of the StorageClass sync,
// as the Rancher UI copies it.
func TestCreateVirtualClusterUnderAPolicyCopiesThePolicySync(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.objects[vcKey("c-host", "namespaces", "", "vc")].SetLabels(map[string]string{PolicyLabel: "p1"})
	w.put("c-host", "virtualclusterpolicies", "", policy("p1", map[string]any{"allowedMode": "virtual", "sync": map[string]any{"ingresses": map[string]any{"enabled": true}}}))
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)
	vc := w.get("c-host", "clusters", "vc", "vc1")
	sync, _, _ := unstructured.NestedMap(vc.Object, "spec", "sync")
	assert.Equal(t, map[string]any{"ingresses": map[string]any{"enabled": true}}, sync)
	assert.Equal(t, "virtual", w.get("local", "clusters", "fleet-default", "vc1").GetAnnotations()["ui.rancher/k3k-mode"])
}

// TestTheImportNeverShowsTheManifestURL asserts that the manifest URL, which
// has the token, is only in the Secret that the apply creates, which the Job
// reads: not in the preview, the dry-run of the Secret, the result or the
// error of a refused Secret; and that the script verifies TLS and has none of
// the commands listed in banned.
func TestTheImportNeverShowsTheManifestURL(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.onCreate = k3kReady
	in := vcInput().with("wait", true)
	eff, exec, err := planVC(t, w, in)
	require.NoError(t, err)
	shown, err := json.Marshal(eff)
	require.NoError(t, err)
	assert.NotContains(t, string(shown)+strings.Join(eff.Warnings, "\n"), "secret-token-abc")
	res, err := exec(t.Context())
	require.NoError(t, err)
	data, err := json.Marshal(res.Data)
	require.NoError(t, err)
	assert.NotContains(t, res.Text+string(data)+strings.Join(res.Warnings, "\n"), "secret-token-abc")
	assert.Equal(t, testURL, importURL(t, w), "the Secret that the apply creates has the URL")

	refused := newVCWorld()
	refused.errs["create! "+vcKey("c-host", "secrets", "vc", "import-vc1")] = clierr.New(clierr.CodeValidation, "Secret \"import-vc1\" is invalid: stringData[url]: Invalid value: \""+testURL+"\"")
	_, exec, err = planVC(t, refused, vcInput())
	if err == nil {
		_, err = exec(t.Context())
	}
	require.Error(t, err)
	ce := clierr.From(err)
	assert.NotContains(t, ce.Message+ce.Hint, "secret-token-abc")
	shown, err = json.Marshal(ce)
	require.NoError(t, err)
	assert.NotContains(t, string(shown), "secret-token-abc")

	for _, ca := range []string{"", caKey} {
		script := importScriptVerifyingWith(ca)
		for _, banned := range []string{"--insecure", " -k ", "-sfLk", "config view", "echo $" + importURLVariable, "echo \"$" + importURLVariable, "echo ${" + importURLVariable, "set -x", "cat /kubeconfig"} {
			assert.NotContains(t, script, banned, "the script has no %q", banned)
		}
	}
	assert.Contains(t, importScriptVerifyingWith(caKey), "--cacert "+caKey+" ")
}

// TestTheImportJobVerifiesWithTheCACertsSetting asserts that a cacerts
// setting with a value goes into the ConfigMap and the script reads it.
func TestTheImportJobVerifiesWithTheCACertsSetting(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	setting := obj("management.cattle.io/v3", "Setting", "", "cacerts")
	setting.Object["value"] = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
	w.put("local", "settings", "", setting)
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)
	cm := w.get("c-host", "configmaps", "vc", "import-vc1")
	ca, _, _ := unstructured.NestedString(cm.Object, "data", caKey)
	assert.Contains(t, ca, "BEGIN CERTIFICATE")
	script, _, _ := unstructured.NestedString(cm.Object, "data", scriptKey)
	assert.Contains(t, script, "--cacert "+caKey+" ")
}

// settingWarnings returns the warnings of the preview about a setting that
// cannot be read.
func settingWarnings(eff safety.Effect) []string {
	var out []string
	for _, w := range eff.Warnings {
		if strings.HasPrefix(w, "cannot read the setting ") {
			out = append(out, w)
		}
	}
	return out
}

// TestCreateVirtualClusterReadsTheImportSettingsThroughSteveAfterA403 asserts
// that the three import settings are read through the Steve API, as the caller,
// after the local cluster's Kubernetes API answers 403; that the Job and the
// ConfigMap then have the image and the CA certificates of those settings and
// the preview has no warning; that the Job uses the value of shell-image and
// never its default; and that a setting that both APIs refuse warns, with the
// image that the Job uses in the warning of shell-image and of
// system-default-registry.
func TestCreateVirtualClusterReadsTheImportSettingsThroughSteveAfterA403(t *testing.T) {
	t.Parallel()
	const (
		pem          = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n"
		cacertsText  = "cannot read the setting cacerts (%s): the import Job verifies Rancher's certificate with the CA certificates of its image only"
		imageText    = "cannot read the setting %s (%s): the import Job uses the image %s"
		defaultImage = "rancher/shell:v0.7.0"
	)
	names := []string{"shell-image", "system-default-registry", "cacerts"}
	denied := func(name string) error { return forbiddenErr("settings", name) }
	message := func(name string) string { return clierr.From(denied(name)).Message }

	tests := []struct {
		name string
		// values are the settings that the world has, by name.
		values map[string]string
		// defaults are the default fields of the settings, by name.
		defaults map[string]string
		// refused are the settings that the Kubernetes API answers 403 for.
		refused []string
		// steveErrs is the error of the Steve read of a setting, by name.
		steveErrs    map[string]error
		wantWarnings []string
		wantImage    string
		wantCA       string
		wantSteve    []string
	}{
		{
			name:      "Steve serves the three settings",
			values:    map[string]string{"shell-image": "rancher/shell:v0.5.2", "system-default-registry": "registry.example.com", "cacerts": pem},
			refused:   names,
			wantImage: "registry.example.com/rancher/shell:v0.5.2", wantCA: pem,
			wantSteve: names,
		},
		{
			name:    "Steve answers 403 for the three settings",
			values:  map[string]string{"shell-image": "rancher/shell:v0.5.2", "system-default-registry": "registry.example.com", "cacerts": pem},
			refused: names,
			steveErrs: map[string]error{
				"shell-image": denied("shell-image"), "system-default-registry": denied("system-default-registry"), "cacerts": denied("cacerts"),
			},
			wantWarnings: []string{
				fmt.Sprintf(imageText, "shell-image", message("shell-image"), defaultImage),
				fmt.Sprintf(imageText, "system-default-registry", message("system-default-registry"), defaultImage),
				fmt.Sprintf(cacertsText, message("cacerts")),
			},
			wantImage: defaultImage,
			wantSteve: names,
		},
		{
			name:         "Steve answers 404 for cacerts",
			values:       map[string]string{"shell-image": "rancher/shell:v0.5.2"},
			refused:      []string{"cacerts"},
			wantWarnings: []string{fmt.Sprintf(cacertsText, message("cacerts"))},
			wantImage:    "rancher/shell:v0.5.2",
			wantSteve:    []string{"cacerts"},
		},
		{
			name:         "only shell-image is refused by both",
			values:       map[string]string{"system-default-registry": "registry.example.com", "cacerts": pem},
			refused:      []string{"shell-image"},
			steveErrs:    map[string]error{"shell-image": denied("shell-image")},
			wantWarnings: []string{fmt.Sprintf(imageText, "shell-image", message("shell-image"), "registry.example.com/"+defaultImage)},
			wantImage:    "registry.example.com/" + defaultImage, wantCA: pem,
			wantSteve: []string{"shell-image"},
		},
		{
			name:         "only system-default-registry is refused by both",
			values:       map[string]string{"shell-image": "rancher/shell:v0.5.2", "cacerts": pem},
			refused:      []string{"system-default-registry"},
			steveErrs:    map[string]error{"system-default-registry": denied("system-default-registry")},
			wantWarnings: []string{fmt.Sprintf(imageText, "system-default-registry", message("system-default-registry"), "rancher/shell:v0.5.2")},
			wantImage:    "rancher/shell:v0.5.2", wantCA: pem,
			wantSteve: []string{"system-default-registry"},
		},
		{
			name:    "both image settings are refused by both",
			values:  map[string]string{"cacerts": pem},
			refused: []string{"shell-image", "system-default-registry"},
			steveErrs: map[string]error{
				"shell-image": denied("shell-image"), "system-default-registry": denied("system-default-registry"),
			},
			wantWarnings: []string{
				fmt.Sprintf(imageText, "shell-image", message("shell-image"), defaultImage),
				fmt.Sprintf(imageText, "system-default-registry", message("system-default-registry"), defaultImage),
			},
			wantImage: defaultImage, wantCA: pem,
			wantSteve: []string{"shell-image", "system-default-registry"},
		},
		{
			name:      "the Kubernetes API serves an empty value and a default",
			values:    map[string]string{"shell-image": ""},
			defaults:  map[string]string{"shell-image": "rancher/shell:v9.9.9"},
			wantImage: defaultImage,
		},
		{
			name:      "Steve serves an empty value and a default",
			values:    map[string]string{"shell-image": ""},
			defaults:  map[string]string{"shell-image": "rancher/shell:v9.9.9"},
			refused:   []string{"shell-image"},
			wantImage: defaultImage,
			wantSteve: []string{"shell-image"},
		},
		{
			name:      "the Kubernetes API answers 404 for each",
			wantImage: defaultImage,
		},
		{
			name:      "the Kubernetes API serves the three settings",
			values:    map[string]string{"shell-image": "rancher/shell:v0.5.2", "system-default-registry": "registry.example.com", "cacerts": pem},
			wantImage: "registry.example.com/rancher/shell:v0.5.2", wantCA: pem,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			for name, value := range tc.values {
				setting := obj("management.cattle.io/v3", "Setting", "", name)
				setting.Object["value"] = value
				if def, ok := tc.defaults[name]; ok {
					setting.Object["default"] = def
				}
				w.put("local", "settings", "", setting)
			}
			for _, name := range tc.refused {
				w.errs["get "+vcKey("local", "settings", "", name)] = denied(name)
			}
			maps.Copy(w.settingErrs, tc.steveErrs)

			eff, exec, err := planVC(t, w, vcInput())
			require.NoError(t, err)
			assert.Equal(t, tc.wantWarnings, settingWarnings(eff))
			_, err = exec(t.Context())
			require.NoError(t, err)

			job := w.get("c-host", "jobs", "vc", "import-vc1")
			require.NotNil(t, job)
			containers, _, _ := unstructured.NestedSlice(job.Object, "spec", "template", "spec", "containers")
			require.NotEmpty(t, containers)
			assert.Equal(t, tc.wantImage, containers[0].(map[string]any)["image"])
			cm := w.get("c-host", "configmaps", "vc", "import-vc1")
			require.NotNil(t, cm)
			ca, _, _ := unstructured.NestedString(cm.Object, "data", caKey)
			assert.Equal(t, strings.TrimSpace(tc.wantCA), ca)

			var steve []string
			w.mu.Lock()
			for _, c := range w.calls {
				if rest, ok := strings.CutPrefix(c.name, "/v1/management.cattle.io.settings/"); ok && c.verb == "steve" {
					steve = append(steve, rest)
				}
			}
			w.mu.Unlock()
			assert.ElementsMatch(t, tc.wantSteve, steve, "the settings read through Steve")
		})
	}
}

// TestTheImportJobImageIsTheRancherUIs asserts the image of the Job as the
// Rancher UI picks it.
func TestTheImportJobImageIsTheRancherUIs(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ setting, registry, want string }{
		{"", "", "rancher/shell:v0.7.0"},
		{"rancher/shell:v0.5.2", "", "rancher/shell:v0.5.2"},
		{"", "registry.example.com", "registry.example.com/rancher/shell:v0.7.0"},
		{"registry.example.com/rancher/shell:v0.5.2", "other.example.com", "registry.example.com/rancher/shell:v0.5.2"},
		{"localhost/shell:v1", "registry.example.com", "localhost/shell:v1"},
	} {
		assert.Equal(t, c.want, shellImage(c.setting, c.registry), "%+v", c)
	}
}

// TestRunningTheCommandAgainOnAnActiveVirtualClusterIsAConflict asserts that
// running the command again on a virtual cluster whose Rancher cluster is
// Active ends with CONFLICT, "virtual cluster <name> exists and is imported",
// before any create, update or delete, dry-runs included, even when its import
// Job and ConfigMap differ from this CLI's.
func TestRunningTheCommandAgainOnAnActiveVirtualClusterIsAConflict(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	prov := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
	_ = unstructured.SetNestedField(prov.Object, "c-vc", "status", "clusterName")
	w.put("local", "clusters", "fleet-default", prov)
	w.states["c-vc"] = "active"
	w.put("c-host", "clusters", "vc", build("vc1", "vc", map[string]any{"mode": "shared"}))
	w.put("c-host", "jobs", "vc", obj("batch/v1", "Job", "vc", "import-vc1"))
	cm := obj("v1", "ConfigMap", "vc", "import-vc1")
	cm.Object["data"] = map[string]any{scriptKey: "another script"}
	w.put("c-host", "configmaps", "vc", cm)

	_, exec, err := planVC(t, w, vcInput().with("mode", "virtual"))
	require.Error(t, err)
	assert.Nil(t, exec)
	ce := clierr.From(err)
	assert.Equal(t, clierr.CodeConflict, ce.Code)
	assert.Equal(t, 5, clierr.ExitCode(ce.Code))
	assert.Equal(t, "virtual cluster vc1 exists and is imported", ce.Message)
	assert.Empty(t, w.writes(), "no create, update or delete, dry-runs included")
}

// TestRunningTheCommandAgainOnAnInterruptedImportGoesOn asserts that running
// the command again on a virtual cluster whose Rancher cluster exists and is
// not Active yet previews the objects again and is no conflict.
func TestRunningTheCommandAgainOnAnInterruptedImportGoesOn(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	prov := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
	_ = unstructured.SetNestedField(prov.Object, "c-vc", "status", "clusterName")
	_ = unstructured.SetNestedField(prov.Object, "u-abc", "metadata", "annotations", "field.cattle.io/creatorId")
	w.put("local", "clusters", "fleet-default", prov)
	w.states["c-vc"] = "pending"
	eff, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	assert.NotNil(t, exec)
	assert.Equal(t, safety.PreviewServerDryRun, eff.PreviewSource)
	assert.Equal(t, safety.OutcomeExists, outcomes(eff.Objects)["provisioning-cluster fleet-default/vc1"])
}

// TestRunningTheCommandAgainStopsWhenTheRancherClusterCannotBeRead asserts
// that running the command again, when the provisioning cluster has
// status.clusterName and the caller cannot read the Rancher cluster through
// Steve, ends with the code of that read before any write, dry-runs included:
// the command cannot tell whether the import is done.
func TestRunningTheCommandAgainStopsWhenTheRancherClusterCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		err       error
		code      string
		retryable bool
	}{
		{"a refused read", forbiddenErr("clusters", "c-vc"), clierr.CodeRBAC, false},
		{"a server error", clierr.New(clierr.CodeGeneric, "the server responded 503 Service Unavailable").WithRetryable(true), clierr.CodeGeneric, true},
		{"a missing cluster", notFound("clusters", "c-vc"), clierr.CodeNotFound, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			prov := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
			_ = unstructured.SetNestedField(prov.Object, "c-vc", "status", "clusterName")
			_ = unstructured.SetNestedField(prov.Object, "u-abc", "metadata", "annotations", "field.cattle.io/creatorId")
			w.put("local", "clusters", "fleet-default", prov)
			w.stateErrs["c-vc"] = tc.err
			_, exec, err := planVC(t, w, vcInput())
			require.Error(t, err)
			assert.Nil(t, exec)
			ce := clierr.From(err)
			assert.Equal(t, tc.code, ce.Code)
			assert.Equal(t, tc.retryable, ce.Retryable)
			assert.NotEqual(t, clierr.CodeConflict, ce.Code)
			assert.Empty(t, w.writes(), "no create, update or delete, dry-runs included")
		})
	}
}

// TestTheImportConfigMapIsImmutable asserts that the import ConfigMap is
// created with immutable: true, and that running the command again replaces a
// ConfigMap with the same data that is not immutable: a dry-run delete with
// its resourceVersion in the preview, and at apply the delete with that
// resourceVersion before the create.
func TestTheImportConfigMapIsImmutable(t *testing.T) {
	t.Parallel()
	imp := buildImport("vc1", "vc", defaultShellImage, "", importURLPlaceholder)
	immutable, found, err := unstructured.NestedBool(imp.configMap.Object, "immutable")
	require.NoError(t, err)
	assert.True(t, found && immutable, "the ConfigMap that the command creates is immutable")

	w := newVCWorld()
	prov := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
	_ = unstructured.SetNestedField(prov.Object, "c-vc", "status", "clusterName")
	_ = unstructured.SetNestedField(prov.Object, "u-abc", "metadata", "annotations", "field.cattle.io/creatorId")
	prov.SetUID("uid-vc1")
	w.put("local", "clusters", "fleet-default", prov)
	w.states["c-vc"] = "pending"
	w.put("c-host", "clusters", "vc", labeled(build("vc1", "vc", map[string]any{"mode": "shared"}), "c-vc", "uid-vc1"))
	mutable := labeled(imp.configMap.DeepCopy(), "c-vc", "uid-vc1")
	delete(mutable.Object, "immutable")
	w.put("c-host", "configmaps", "vc", mutable)
	rv := mutable.GetResourceVersion()
	eff, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	assert.Equal(t, safety.OutcomeWillBeReplaced, outcomes(eff.Objects)["configmap vc/import-vc1"])
	var deletes []vcCall
	for _, c := range w.writes() {
		if c.verb == "delete" && c.resource == "configmaps" {
			deletes = append(deletes, c)
		}
	}
	require.Len(t, deletes, 1, "one dry-run delete in the preview")
	assert.True(t, deletes[0].dryRun)
	assert.Equal(t, rv, deletes[0].rv, "the delete is bound by the resourceVersion that the preview read")

	_, err = exec(t.Context())
	require.NoError(t, err)
	var applied []vcCall
	for _, c := range w.writes() {
		if !c.dryRun && c.resource == "configmaps" {
			applied = append(applied, c)
		}
	}
	require.Len(t, applied, 2, "the apply deletes the ConfigMap and creates it again")
	assert.Equal(t, "delete", applied[0].verb)
	assert.Equal(t, rv, applied[0].rv, "the delete at apply carries the resourceVersion that the preview read")
	assert.Equal(t, "create", applied[1].verb)

	kept := newVCWorld()
	kept.put("local", "clusters", "fleet-default", prov.DeepCopy())
	kept.states["c-vc"] = "pending"
	kept.put("c-host", "clusters", "vc", labeled(build("vc1", "vc", map[string]any{"mode": "shared"}), "c-vc", "uid-vc1"))
	kept.put("c-host", "configmaps", "vc", labeled(imp.configMap.DeepCopy(), "c-vc", "uid-vc1"))
	eff, _, err = planVC(t, kept, vcInput())
	require.NoError(t, err)
	assert.Equal(t, safety.OutcomeExists, outcomes(eff.Objects)["configmap vc/import-vc1"], "an immutable ConfigMap with the same data is kept")
}

// TestCreateVirtualClusterStopsWhenTheProvisioningClustersCannotBeListed
// asserts that create stops before any write, dry-runs included, with the
// code of the refused read and the list that it refused, when neither the
// Kubernetes API nor Steve lets the caller list the provisioning clusters:
// the host check cannot tell whether the host is a virtual cluster.
func TestCreateVirtualClusterStopsWhenTheProvisioningClustersCannotBeListed(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.errs["list "+vcKey("local", "clusters", "fleet-default", "")] = forbiddenErr("clusters", "")
	w.steveErrs[""] = forbiddenErr("clusters", "")
	_, _, err := planVC(t, w, vcInput())
	require.ErrorContains(t, err, "cannot check whether cluster c-host is a virtual cluster: the list of the provisioning clusters (list on clusters.provisioning.cattle.io, in fleet-default through the Kubernetes API of the local cluster and, after a 403, in every namespace through the Steve API) failed")
	require.ErrorContains(t, err, "list on clusters.provisioning.cattle.io")
	require.ErrorContains(t, err, "nothing was written")
	assert.Equal(t, clierr.CodeRBAC, clierr.From(err).Code)
	assert.Empty(t, w.writes(), "no create, update or delete, dry-runs included")
}

// TestRunningTheCommandAgainReplacesAnImportJobThatThisCLIDidNotWrite asserts
// that running the command again on a virtual cluster that is not Active keeps
// the objects that exist, and replaces, under --yes (destructive), a Job
// without the script annotation and a ConfigMap with another script: a
// dry-run delete with the resourceVersion in the preview, then the delete and
// the create.
func TestRunningTheCommandAgainReplacesAnImportJobThatThisCLIDidNotWrite(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	prov := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
	_ = unstructured.SetNestedField(prov.Object, "c-vc", "status", "clusterName")
	_ = unstructured.SetNestedField(prov.Object, "u-abc", "metadata", "annotations", "field.cattle.io/creatorId")
	prov.SetUID("uid-vc1")
	w.put("local", "clusters", "fleet-default", prov)
	w.states["c-vc"] = "pending"
	w.put("c-host", "clusters", "vc", labeled(build("vc1", "vc", map[string]any{"mode": "shared"}), "c-vc", "uid-vc1"))
	w.put("c-host", "jobs", "vc", labeled(obj("batch/v1", "Job", "vc", "import-vc1"), "c-vc", "uid-vc1"))
	cm := labeled(obj("v1", "ConfigMap", "vc", "import-vc1"), "c-vc", "uid-vc1")
	cm.Object["data"] = map[string]any{scriptKey: "another script"}
	w.put("c-host", "configmaps", "vc", cm)
	jobRV := w.get("c-host", "jobs", "vc", "import-vc1").GetResourceVersion()

	eff, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	assert.True(t, eff.Destructive, "a replace requires --yes")
	assert.Equal(t, map[string]string{
		"k3k-cluster vc/vc1":                     safety.OutcomeExists,
		"provisioning-cluster fleet-default/vc1": safety.OutcomeExists,
		"configmap vc/import-vc1":                safety.OutcomeWillBeReplaced,
		"secret vc/import-vc1":                   safety.OutcomeWillBeCreated,
		"job vc/import-vc1":                      safety.OutcomeWillBeReplaced,
	}, outcomes(eff.Objects))
	assert.Contains(t, w.writes(), vcCall{cluster: "c-host", verb: "delete", resource: "jobs", namespace: "vc", name: "import-vc1", dryRun: true, rv: jobRV})
	_, err = exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{
		"c-host delete configmaps vc/import-vc1",
		"c-host create configmaps vc/import-vc1",
		"c-host create secrets vc/import-vc1",
		"c-host delete jobs vc/import-vc1",
		"c-host create jobs vc/import-vc1",
	}, w.realWrites())
}

// TestRunningTheCommandAgainKeepsTheImportObjectsOfThisCLI asserts that
// running the command again keeps a ConfigMap with this CLI's data and a Job
// with the hash of its script that has not failed, and replaces the Job once
// it failed, or when it has no annotation with that hash (the ConfigMap is
// kept in each case).
func TestRunningTheCommandAgainKeepsTheImportObjectsOfThisCLI(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name         string
		failed       bool
		annotation   string
		wantReplaced bool
	}{
		{"a Job with the hash", false, "hash", false},
		{"a Job that failed", true, "hash", true},
		{"a Job without the annotation", false, "", true},
		{"a Job with another hash", false, "other", true},
	} {
		w := newVCWorld()
		prov := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
		_ = unstructured.SetNestedField(prov.Object, "c-vc", "status", "clusterName")
		_ = unstructured.SetNestedField(prov.Object, "u-abc", "metadata", "annotations", "field.cattle.io/creatorId")
		prov.SetUID("uid-vc1")
		w.put("local", "clusters", "fleet-default", prov)
		w.states["c-vc"] = "pending"
		w.put("c-host", "clusters", "vc", labeled(build("vc1", "vc", map[string]any{"mode": "shared"}), "c-vc", "uid-vc1"))
		imp := buildImport("vc1", "vc", defaultShellImage, "", importURLPlaceholder)
		w.put("c-host", "configmaps", "vc", labeled(imp.configMap.DeepCopy(), "c-vc", "uid-vc1"))
		job := labeled(imp.job.DeepCopy(), "c-vc", "uid-vc1")
		annotations := job.GetAnnotations()
		switch c.annotation {
		case "":
			delete(annotations, ImportScriptAnnotation)
		case "other":
			annotations[ImportScriptAnnotation] = "not-the-hash-of-this-script"
		}
		job.SetAnnotations(annotations)
		if c.failed {
			_ = unstructured.SetNestedSlice(job.Object, []any{map[string]any{"type": "Failed", "status": "True"}}, "status", "conditions")
		}
		w.put("c-host", "jobs", "vc", job)
		eff, _, err := planVC(t, w, vcInput())
		require.NoError(t, err, c.name)
		want := safety.OutcomeExists
		if c.wantReplaced {
			want = safety.OutcomeWillBeReplaced
		}
		assert.Equal(t, safety.OutcomeExists, outcomes(eff.Objects)["configmap vc/import-vc1"], c.name)
		assert.Equal(t, want, outcomes(eff.Objects)["job vc/import-vc1"], c.name)
	}
}

// TestFromK3kClusterImportsTheExistingK3kCluster asserts that
// --from-k3k-cluster writes no k3k Cluster, takes the mode of the existing
// one for the annotation, and warns when it is not ready.
func TestFromK3kClusterImportsTheExistingK3kCluster(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.put("c-host", "clusters", "vc", build("vc1", "vc", map[string]any{"mode": "virtual"}))
	in := input{args: []string{"vc1"}, strs: map[string]string{"cluster": "c-host", flagFromK3kCluster: "vc/vc1"}, slices: map[string][]string{}, bools: map[string]bool{"wait": false}}
	eff, exec, err := planVC(t, w, in)
	require.NoError(t, err)
	assert.Equal(t, safety.OutcomeExists, outcomes(eff.Objects)["k3k-cluster vc/vc1"])
	assert.True(t, slices.ContainsFunc(eff.Warnings, func(s string) bool { return strings.Contains(s, "is not ready") }), "%v", eff.Warnings)
	_, err = exec(t.Context())
	require.NoError(t, err)
	assert.NotContains(t, w.realWrites(), "c-host create clusters vc/vc1")
	assert.Equal(t, "virtual", w.get("local", "clusters", "fleet-default", "vc1").GetAnnotations()["ui.rancher/k3k-mode"])
}

// TestFromK3kClusterRefusals asserts the refusals of --from-k3k-cluster
// before any request.
func TestFromK3kClusterRefusals(t *testing.T) {
	t.Parallel()
	base := input{args: []string{"vc1"}, strs: map[string]string{"cluster": "c-host"}, slices: map[string][]string{}, bools: map[string]bool{}}
	for _, c := range []struct {
		name string
		in   input
		want string
	}{
		{"not namespace/name", base.with(flagFromK3kCluster, "vc1"), "is not namespace/name"},
		{"another name", base.with(flagFromK3kCluster, "vc/vc2"), "differs from the virtual cluster's name"},
		{"with --namespace", base.with(flagFromK3kCluster, "vc/vc1").with("namespace", "vc"), "conflicts with --namespace"},
		{"with a field flag", base.with(flagFromK3kCluster, "vc/vc1").with(flagMode, "virtual"), "remove --mode"},
		{"not found", base.with(flagFromK3kCluster, "other/vc1"), "does not exist on cluster"},
	} {
		w := newVCWorld()
		_, _, err := planVC(t, w, c.in)
		require.ErrorContains(t, err, c.want, c.name)
		assert.Empty(t, w.writes(), c.name)
	}
}

// TestCreateVirtualClusterRefusesAHostThatCannotHostOne asserts the refusal
// of the local cluster and of a virtual cluster as the host.
func TestCreateVirtualClusterRefusesAHostThatCannotHostOne(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	_, _, err := planVC(t, w, vcInput().with("cluster", "local"))
	require.ErrorContains(t, err, "--cluster local")

	for _, annotation := range []string{"ui.rancher/provider", "ui.rancher/parent-cluster"} {
		w := newVCWorld()
		host := w.get("local", "clusters", "fleet-default", "prod")
		host.SetAnnotations(map[string]string{annotation: map[string]string{"ui.rancher/provider": "k3k"}[annotation] + "x"})
		if annotation == "ui.rancher/provider" {
			host.SetAnnotations(map[string]string{annotation: "k3k"})
		}
		// The Kubernetes API refuses the list to a cluster's owner and
		// members; the check reads the list through Steve.
		w.errs["list "+vcKey("local", "clusters", "fleet-default", "")] = forbiddenErr("clusters", "")
		_, _, err := planVC(t, w, vcInput())
		require.ErrorContains(t, err, "is a virtual cluster", annotation)
		assert.Empty(t, w.writes())
	}
}

// TestCreateVirtualClusterRefusesAProvisioningClusterOfAnotherKind asserts
// CONFLICT for a provisioning cluster of the name that is not this virtual
// cluster.
func TestCreateVirtualClusterRefusesAProvisioningClusterOfAnotherKind(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name        string
		annotations map[string]string
		want        string
	}{
		{"not virtual", nil, "is not a virtual cluster"},
		{"other host", map[string]string{"ui.rancher/provider": "k3k", "ui.rancher/parent-cluster": "c-other", "ui.rancher/k3k-namespace": "vc"}, "ui.rancher/parent-cluster"},
		{"other namespace", map[string]string{"ui.rancher/provider": "k3k", "ui.rancher/parent-cluster": "c-host", "ui.rancher/k3k-namespace": "other"}, "ui.rancher/k3k-namespace"},
	} {
		w := newVCWorld()
		p := obj("provisioning.cattle.io/v1", "Cluster", "fleet-default", "vc1")
		p.SetAnnotations(c.annotations)
		w.put("local", "clusters", "fleet-default", p)
		_, _, err := planVC(t, w, vcInput())
		require.ErrorContains(t, err, c.want, c.name)
		assert.Equal(t, clierr.CodeConflict, clierr.From(err).Code, c.name)
	}
}

// TestTheClusterRegistrationTokenIsReadAgainAfterARefusal asserts that a
// refused (403) and a missing (404) token are read again within the time
// limit.
func TestTheClusterRegistrationTokenIsReadAgainAfterARefusal(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.tokenErrs["c-vc"] = []error{forbiddenErr("clusterregistrationtokens", "default-token"), notFound("clusterregistrationtokens", "default-token")}
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, testURL, importURL(t, w))
}

// TestNoClusterRegistrationTokenStopsAfterTheProvisioningCluster asserts that
// a run whose token never comes stops after the time limit, says what exists
// and gives the delete as the hint.
func TestNoClusterRegistrationTokenStopsAfterTheProvisioningCluster(t *testing.T) {
	saved := tokenTimeLimit
	tokenTimeLimit = 20 * time.Millisecond
	t.Cleanup(func() { tokenTimeLimit = saved })
	w := newVCWorld()
	delete(w.tokens, "c-vc")
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.ErrorContains(t, err, "no cluster registration token")
	ce := clierr.From(err)
	assert.Contains(t, ce.Hint, "delete virtual-cluster")
	details, ok := ce.Details.(VirtualClusterObjects)
	require.True(t, ok)
	assert.Equal(t, safety.OutcomeCreated, outcomes(details.Objects)["provisioning-cluster fleet-default/vc1"])
	assert.Equal(t, safety.OutcomeNotAttempted, outcomes(details.Objects)["job vc/import-vc1"])
	assert.NotContains(t, w.realWrites(), "c-host create jobs vc/import-vc1")
}

// TestAFailedImportJobGivesTheLogCommandForThisCLIsJob asserts that the wait
// ends at a Failed Job with its message, and gives how to read the log only
// for a Job that carries the script annotation.
func TestAFailedImportJobGivesTheLogCommandForThisCLIsJob(t *testing.T) {
	t.Parallel()
	target := virtualTarget{name: "vc1", namespace: "vc", host: "c-host", typed: "c-host"}
	ours := obj("batch/v1", "Job", "vc", "import-vc1")
	ours.SetAnnotations(map[string]string{ImportScriptAnnotation: "abc"})
	err := jobFailed(ours, target, "BackoffLimitExceeded", "abc")
	require.ErrorContains(t, err, "kubectl logs job/import-vc1 -n vc")
	other := obj("batch/v1", "Job", "vc", "import-vc1")
	err = jobFailed(other, target, "BackoffLimitExceeded", "abc")
	require.ErrorContains(t, err, "BackoffLimitExceeded")
	assert.NotContains(t, err.Error(), "kubectl")
	for _, banned := range []string{"get job", "-o yaml", "-o json", "describe"} {
		assert.NotContains(t, clierr.From(jobFailed(ours, target, "x", "abc")).Message, banned)
	}
}

// TestCreateVirtualClusterWaitsUntilTheRancherClusterIsActive asserts the
// three waits and the result.
func TestCreateVirtualClusterWaitsUntilTheRancherClusterIsActive(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.onCreate = k3kReady
	_, exec, err := planVC(t, w, vcInput().with("wait", true))
	require.NoError(t, err)
	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Contains(t, res.Text, "c-vc is Active")
	data := res.Data.(map[string]any)
	assert.Equal(t, true, data["waited"])
	assert.Equal(t, "c-vc", data["cluster"])
}

// TestTheEditionRequirementOfCreateVirtualCluster asserts that the edition
// gate of create virtual-cluster carries only the Feature key of its
// PRIME_REQUIRED details.
func TestTheEditionRequirementOfCreateVirtualCluster(t *testing.T) {
	t.Parallel()
	d := createVirtualCmd{}.Describe()
	assert.Equal(t, runtime.EditionRequirement{Feature: VirtualClustersFeature}, d.Edition)
	assert.True(t, d.IsPrime())
}

// TestRunningTheCommandAgainRefusesAProvisioningClusterThatAnotherUserCreated
// asserts that the import goes only into a provisioning cluster whose
// creatorId is the caller's user ID.
func TestRunningTheCommandAgainRefusesAProvisioningClusterThatAnotherUserCreated(t *testing.T) {
	t.Parallel()
	for _, creator := range []string{"", "u-other"} {
		w := newVCWorld()
		prov := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
		if creator != "" {
			_ = unstructured.SetNestedField(prov.Object, creator, "metadata", "annotations", "field.cattle.io/creatorId")
		}
		w.put("local", "clusters", "fleet-default", prov)
		_, _, err := planVC(t, w, vcInput())
		require.ErrorContains(t, err, "not your user ID u-abc", creator)
		assert.Equal(t, clierr.CodeConflict, clierr.From(err).Code)
		for _, c := range w.realWrites() {
			assert.Fail(t, "a write after the refusal", c)
		}
	}
}

// TestTheJobIsNotCreatedWhenItsConfigMapChanged asserts that a ConfigMap
// whose data changes between the preview and the create of the Job stops the
// run before the Job.
func TestTheJobIsNotCreatedWhenItsConfigMapChanged(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.onCreate = func(w *vcWorld, cluster, resource string, o *unstructured.Unstructured) {
		if resource == "configmaps" {
			o.Object["data"] = map[string]any{scriptKey: "another script"}
		}
	}
	_, exec, err := planVC(t, w, vcInput())
	require.NoError(t, err)
	_, err = exec(t.Context())
	require.ErrorContains(t, err, "changed while this command ran")
	assert.NotContains(t, w.realWrites(), "c-host create jobs vc/import-vc1")
}

// TestTheResultOfCreateK3kClusterGivesTheImport asserts the result line of
// create k3k-cluster with the command that imports the k3k Cluster.
func TestTheResultOfCreateK3kClusterGivesTheImport(t *testing.T) {
	t.Parallel()
	c := newClient()
	_, exec, err := plan(t, c, baseInput())
	require.NoError(t, err)
	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Contains(t, clierr.Plain(res.Text).WithoutMark(), "to import it on Rancher Prime, run: ")
	assert.Contains(t, clierr.Plain(res.Text).WithoutMark(), "create virtual-cluster 'vc1' --cluster 'c-host' --from-k3k-cluster 'vc/vc1' --dry-run")
}
