package k3k

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func deleteVC(t *testing.T, w *vcWorld) (safety.Effect, runtime.ExecuteFunc, error) {
	t.Helper()
	cmd, ok := NewDeleteVirtualCluster(vcFactory{w: w}, vcFactory{w: w}).(runtime.MutatingCommand)
	require.True(t, ok)
	return cmd.Plan(t.Context(), input{args: []string{"vc1"}, strs: map[string]string{}, slices: map[string][]string{}, bools: map[string]bool{"wait": false}})
}

// hostObjects puts the Job, the ConfigMap and the Secret import-vc1 and the
// k3k Cluster vc1 in namespace ns of cluster, each after change has set its
// labels.
func hostObjects(w *vcWorld, cluster, ns string, change func(*unstructured.Unstructured)) {
	secret := obj("v1", "Secret", ns, "import-vc1")
	secret.SetAnnotations(map[string]string{ImportScriptAnnotation: "abc"})
	for _, o := range []struct {
		resource string
		obj      *unstructured.Unstructured
	}{
		{"jobs", obj("batch/v1", "Job", ns, "import-vc1")},
		{"configmaps", obj("v1", "ConfigMap", ns, "import-vc1")},
		{"secrets", secret},
		{"clusters", build("vc1", ns, map[string]any{"mode": "shared"})},
	} {
		change(o.obj)
		w.put(cluster, o.resource, ns, o.obj)
	}
}

func withLabels(id, uid string) func(*unstructured.Unstructured) {
	return func(o *unstructured.Unstructured) {
		labels := map[string]string{}
		if id != "" {
			labels["cli.rancher.io/virtual-cluster-id"] = id
		}
		if uid != "" {
			labels["cli.rancher.io/virtual-cluster-uid"] = uid
		}
		o.SetLabels(labels)
	}
}

// previewDeleteText is the command that previews the delete of a host object.
func previewDeleteText(kind, cluster, ns, name string) clierr.Command {
	c := clierr.NewCommand("delete k3k-cluster")
	switch kind {
	case "Job":
		c = clierr.NewCommand("delete job")
	case "ConfigMap":
		c = clierr.NewCommand("delete configmap")
	case "Secret":
		c = clierr.NewCommand("delete secret")
	}
	return c.Arg(name).FlagValue("--cluster", cluster).FlagValue("--namespace", ns).Flag("--dry-run")
}

const labelsOfVC1 = "cli.rancher.io/virtual-cluster-id: c-vc and cli.rancher.io/virtual-cluster-uid: uid-vc1"

// leftText is the message of a host object that the delete leaves.
func leftText(kind, ns, name, host, middle string) string {
	return clierr.Text(fmt.Sprintf("%s %s/%s on host cluster %s %s", kind, ns, name, host, middle),
		clierr.Lead("; to preview its delete, run: "), previewDeleteText(kind, host, ns, name))
}

// TestDeleteVirtualClusterDeletesOnlyTheHostObjectsWithTheLabelsOfItsCluster
// asserts that delete virtual-cluster deletes a host object only when its
// labels cli.rancher.io/virtual-cluster-id and cli.rancher.io/virtual-cluster-uid
// equal the Rancher cluster id and the uid of the provisioning cluster, lists
// every other host object as not deleted with the command that previews its
// delete, and stops before any delete when it cannot read the management
// cluster of the host cluster.
func TestDeleteVirtualClusterDeletesOnlyTheHostObjectsWithTheLabelsOfItsCluster(t *testing.T) {
	t.Parallel()
	hostKinds := []struct{ resource, kind, kindName, name string }{
		{"jobs", "Job", "job", "import-vc1"},
		{"configmaps", "ConfigMap", "configmap", "import-vc1"},
		{"secrets", "Secret", "secret", "import-vc1"},
		{"clusters", "k3k Cluster", "k3k-cluster", "vc1"},
	}
	// leftRow runs the delete on host objects with the labels that change sets
	// and asserts that none is deleted, with the message of each.
	leftRow := func(t *testing.T, w *vcWorld, host, ns string, message func(kind, name string) string) {
		t.Helper()
		eff, exec, err := deleteVC(t, w)
		require.NoError(t, err)
		want := []safety.Object{{Kind: "provisioning-cluster", Name: "fleet-default/vc1", Outcome: safety.OutcomeWillBeDeleted}}
		for _, h := range hostKinds {
			want = append(want, safety.Object{Kind: h.kindName, Name: ns + "/" + h.name, Outcome: safety.OutcomeNotDeleted, Message: message(h.kind, h.name)})
		}
		assert.Equal(t, want, eff.Objects)
		require.Len(t, eff.Warnings, 3)
		assert.Equal(t, "4 objects on host cluster "+host+" in namespace "+ns+" do not have the labels of provisioning cluster fleet-default/vc1 and stay; the message of each gives the command that previews its delete", eff.Warnings[2])
		res, err := exec(t.Context())
		require.NoError(t, err)
		assert.Equal(t, want[1:], resultObjects(t, res)[1:])
		assert.Equal(t, []string{"local delete clusters fleet-default/vc1"}, w.realWrites())
		assert.Empty(t, w.unbound)
		for _, h := range hostKinds {
			assert.NotNil(t, w.get(host, h.resource, ns, h.name), "%s stays", h.resource)
		}
	}
	messageOfOne := func(middle string) func(kind, name string) string {
		return func(kind, name string) string { return leftText(kind, "vc", name, "c-host", middle) }
	}
	notLabeled := "does not have the labels " + labelsOfVC1 + ", the Rancher cluster id and the uid of provisioning cluster fleet-default/vc1; the command does not delete it"

	for _, row := range []struct {
		name    string
		labels  func(*unstructured.Unstructured)
		message func(kind, name string) string
	}{
		{"no labels", withLabels("", ""), messageOfOne(notLabeled)},
		{"the id label only", withLabels("c-vc", ""), messageOfOne(notLabeled)},
		{"a different id and the uid", withLabels("c-other-id", "uid-vc1"), messageOfOne(notLabeled)},
		{"the id and a different uid", withLabels("c-vc", "uid-old"), messageOfOne(
			"has the labels cli.rancher.io/virtual-cluster-id: c-vc and cli.rancher.io/virtual-cluster-uid: uid-old, and provisioning cluster fleet-default/vc1 has this Rancher cluster id and the uid uid-vc1; the command does not delete it")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			existingVirtualCluster(w)
			delete(w.objects, vcKey("c-host", "clusters", "vc", "vc1"))
			hostObjects(w, "c-host", "vc", row.labels)
			leftRow(t, w, "c-host", "vc", row.message)
		})
	}

	t.Run("both labels match", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		delete(w.objects, vcKey("c-host", "clusters", "vc", "vc1"))
		hostObjects(w, "c-host", "vc", withLabels("c-vc", "uid-vc1"))
		eff, exec, err := deleteVC(t, w)
		require.NoError(t, err)
		for _, o := range eff.Objects {
			assert.Equal(t, safety.OutcomeWillBeDeleted, o.Outcome, o.Kind)
			assert.Empty(t, o.Message, o.Kind)
		}
		require.Len(t, eff.Warnings, 2, "no object is left")
		_, err = exec(t.Context())
		require.NoError(t, err)
		assert.Equal(t, []string{
			"local delete clusters fleet-default/vc1", "c-host delete jobs vc/import-vc1", "c-host delete configmaps vc/import-vc1",
			"c-host delete secrets vc/import-vc1", "c-host delete clusters vc/vc1",
		}, w.realWrites())
		assert.Empty(t, w.unbound)
	})

	t.Run("no labels in the namespace of the k3k-namespace annotation", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		delete(w.objects, vcKey("c-host", "clusters", "vc", "vc1"))
		prov := w.get("local", "clusters", "fleet-default", "vc1")
		ann := prov.GetAnnotations()
		ann["ui.rancher/k3k-namespace"] = "other"
		prov.SetAnnotations(ann)
		hostObjects(w, "c-host", "other", withLabels("", ""))
		leftRow(t, w, "c-host", "other", func(kind, name string) string { return leftText(kind, "other", name, "c-host", notLabeled) })
	})

	t.Run("no labels on the host of the parent-cluster annotation", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		delete(w.objects, vcKey("c-host", "clusters", "vc", "vc1"))
		w.states["c-other"] = "active"
		prov := w.get("local", "clusters", "fleet-default", "vc1")
		ann := prov.GetAnnotations()
		ann["ui.rancher/parent-cluster"] = "c-other"
		prov.SetAnnotations(ann)
		hostObjects(w, "c-other", "vc", withLabels("", ""))
		leftRow(t, w, "c-other", "vc", func(kind, name string) string { return leftText(kind, "vc", name, "c-other", notLabeled) })
	})

	t.Run("no Rancher cluster id", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		delete(w.objects, vcKey("c-host", "clusters", "vc", "vc1"))
		unstructured.RemoveNestedField(w.get("local", "clusters", "fleet-default", "vc1").Object, "status", "clusterName")
		hostObjects(w, "c-host", "vc", withLabels("c-vc", "uid-vc1"))
		leftRow(t, w, "c-host", "vc", func(kind, name string) string {
			return clierr.Text("provisioning cluster fleet-default/vc1 has no Rancher cluster id yet; no host object can have its label cli.rancher.io/virtual-cluster-id, and the command does not delete "+
				fmt.Sprintf("%s vc/%s on host cluster c-host", kind, name), clierr.Lead("; to preview its delete, run: "), previewDeleteText(kind, "c-host", "vc", name))
		})
	})

	internalError := clierr.FromStatus(errors.NewInternalError(fmt.Errorf("down")), nil)
	for _, row := range []struct {
		name    string
		read    error
		code    string
		message string
	}{
		{"the server responds to the host read with 404", notFound("clusters", "c-host"), clierr.CodeNotFound, "cluster not found: 'c-host'"},
		{"the server responds to the host read with 403", forbiddenErr("clusters", "c-host"), clierr.CodeRBAC, "you cannot read cluster 'c-host' (GET /v1/management.cattle.io.clusters/c-host answered 403)"},
		{"the server responds to the host read with 500", internalError, clierr.From(internalError).Code, clierr.From(internalError).Message},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			existingVirtualCluster(w)
			delete(w.objects, vcKey("c-host", "clusters", "vc", "vc1"))
			hostObjects(w, "c-host", "vc", withLabels("c-vc", "uid-vc1"))
			w.stateErrs["c-host"] = row.read
			w.calls = nil
			_, exec, err := deleteVC(t, w)
			require.Error(t, err)
			assert.Nil(t, exec)
			ce := clierr.From(err)
			assert.Equal(t, row.code, ce.Code)
			assert.Equal(t, "cannot read host cluster c-host of virtual cluster vc1 (annotation ui.rancher/parent-cluster of provisioning cluster fleet-default/vc1): "+
				row.message+"; nothing was deleted; the command in the hint previews the delete of the provisioning cluster alone", ce.Message)
			assert.Equal(t, clierr.NewCommand("delete provisioning-cluster").Arg("vc1").Flag("--dry-run").Field(), ce.Hint)
			assert.Empty(t, w.writes(), "no delete, dry-runs included")
			assert.Empty(t, w.unbound)
			for _, c := range w.calls {
				assert.NotEqual(t, "c-host", c.cluster, "no request goes to the host cluster: %s", c)
			}
		})
	}
}

// TestCreateVirtualClusterReplacesOnlyTheImportObjectsWithTheLabelsOfItsCluster
// asserts that create virtual-cluster keeps or replaces an existing host object
// only when its labels equal the Rancher cluster id and the uid of the
// provisioning cluster, and ends with CONFLICT before any write at every other
// existing host object.
func TestCreateVirtualClusterReplacesOnlyTheImportObjectsWithTheLabelsOfItsCluster(t *testing.T) {
	t.Parallel()
	const (
		mismatch = " and does not have the labels " + labelsOfVC1 + ", the Rancher cluster id and the uid of provisioning cluster fleet-default/vc1"
		newRun   = ", and this run creates provisioning cluster fleet-default/vc1; no object that exists now can have the labels cli.rancher.io/virtual-cluster-id and cli.rancher.io/virtual-cluster-uid with the Rancher cluster id and the uid of that new cluster"
		noID     = ", and provisioning cluster fleet-default/vc1 has no Rancher cluster id yet; no object can have its label cli.rancher.io/virtual-cluster-id"
	)
	importCommand := clierr.NewCommand("create virtual-cluster").Arg("vc1").FlagValue("--cluster", "c-host").FlagValue("--from-k3k-cluster", "vc/vc1").Flag("--dry-run")
	// conflict asserts the CONFLICT of a plan: the message, the hint and no
	// write.
	conflict := func(t *testing.T, w *vcWorld, err error, kind, why string) {
		t.Helper()
		require.Error(t, err)
		ce := clierr.From(err)
		assert.Equal(t, clierr.CodeConflict, ce.Code)
		if kind == "k3k Cluster" {
			assert.Equal(t, clierr.Text("k3k Cluster vc/vc1 exists on host cluster c-host"+why+"; nothing was written",
				clierr.Lead("; to import an existing k3k Cluster, run: "), importCommand, "; the command in the hint previews its delete"), ce.Message)
			assert.Equal(t, previewDeleteText(kind, "c-host", "vc", "vc1").Field(), ce.Hint)
		} else {
			assert.Equal(t, kind+" vc/import-vc1 exists on host cluster c-host"+why+"; the command does not replace it; nothing was written; the command in the hint previews its delete", ce.Message)
			assert.Equal(t, previewDeleteText(kind, "c-host", "vc", "import-vc1").Field(), ce.Hint)
		}
		assert.Empty(t, w.realWrites())
		assert.Empty(t, w.unbound)
	}
	// replaced runs the plan and the apply of a run that replaces what it
	// finds, and asserts that no delete reached a host object without the
	// labels.
	replaced := func(t *testing.T, w *vcWorld, want map[string]string) {
		t.Helper()
		eff, exec, err := planVC(t, w, vcInput())
		require.NoError(t, err)
		got := outcomes(eff.Objects)
		for k, v := range want {
			assert.Equal(t, v, got[k], k)
		}
		_, err = exec(t.Context())
		require.NoError(t, err)
		assert.Empty(t, w.unbound)
	}
	wrong := []struct {
		name   string
		labels func(*unstructured.Unstructured)
		why    string
	}{
		{"without labels", withLabels("", ""), mismatch},
		{"with a different id", withLabels("c-other-id", "uid-vc1"), mismatch},
		{"with a different uid", withLabels("c-vc", "uid-old"), mismatch},
	}

	importObject := func(kind string) *unstructured.Unstructured {
		imp := buildImport("vc1", "vc", defaultShellImage, "", importURLPlaceholder)
		switch kind {
		case "ConfigMap":
			return imp.configMap
		case "Job":
			return imp.job
		}
		return imp.secret
	}
	resource := map[string]string{"ConfigMap": "configmaps", "Job": "jobs", "Secret": "secrets"}
	for _, kind := range []string{"ConfigMap", "Job", "Secret"} {
		for _, row := range wrong {
			t.Run("a "+kind+" "+row.name, func(t *testing.T) {
				t.Parallel()
				w := newVCWorld()
				existingVirtualCluster(w)
				o := importObject(kind).DeepCopy()
				row.labels(o)
				w.put("c-host", resource[kind], "vc", o)
				_, _, err := planVC(t, w, vcInput())
				conflict(t, w, err, kind, row.why)
			})
		}
	}

	t.Run("a ConfigMap with matching labels", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		cm := labeled(obj("v1", "ConfigMap", "vc", "import-vc1"), "c-vc", "uid-vc1")
		cm.Object["data"] = map[string]any{scriptKey: "another script"}
		w.put("c-host", "configmaps", "vc", cm)
		replaced(t, w, map[string]string{"configmap vc/import-vc1": safety.OutcomeWillBeReplaced})
		assert.Equal(t, map[string]string{"cli.rancher.io/virtual-cluster-id": "c-vc", "cli.rancher.io/virtual-cluster-uid": "uid-vc1"}, w.get("c-host", "configmaps", "vc", "import-vc1").GetLabels())
	})
	t.Run("a Job with matching labels", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		w.put("c-host", "jobs", "vc", labeled(obj("batch/v1", "Job", "vc", "import-vc1"), "c-vc", "uid-vc1"))
		replaced(t, w, map[string]string{"job vc/import-vc1": safety.OutcomeWillBeReplaced})
	})
	t.Run("a Secret with matching labels and a Job that is not kept", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		imp := buildImport("vc1", "vc", defaultShellImage, "", "https://rancher.example.com/v3/import/old-token_c-vc.yaml")
		w.put("c-host", "configmaps", "vc", labeled(imp.configMap.DeepCopy(), "c-vc", "uid-vc1"))
		w.put("c-host", "secrets", "vc", labeled(imp.secret.DeepCopy(), "c-vc", "uid-vc1"))
		w.put("c-host", "jobs", "vc", labeled(obj("batch/v1", "Job", "vc", "import-vc1"), "c-vc", "uid-vc1"))
		replaced(t, w, map[string]string{"secret vc/import-vc1": safety.OutcomeWillBeReplaced, "job vc/import-vc1": safety.OutcomeWillBeReplaced})
		assert.Equal(t, testURL, importURL(t, w), "the replaced Secret has the URL read now")
	})
	t.Run("a Secret with matching labels and no import-script annotation", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		w.put("c-host", "secrets", "vc", labeled(obj("v1", "Secret", "vc", "import-vc1"), "c-vc", "uid-vc1"))
		_, _, err := planVC(t, w, vcInput())
		require.ErrorContains(t, err, "this CLI did not write it")
		assert.Equal(t, clierr.CodeConflict, clierr.From(err).Code)
		assert.Empty(t, w.realWrites())
	})

	for _, row := range wrong {
		t.Run("a k3k Cluster "+row.name, func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			existingVirtualCluster(w)
			k3k := build("vc1", "vc", map[string]any{"mode": "shared"})
			row.labels(k3k)
			w.put("c-host", "clusters", "vc", k3k)
			_, _, err := planVC(t, w, vcInput())
			conflict(t, w, err, "k3k Cluster", row.why)
		})
	}
	t.Run("a k3k Cluster with matching labels", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		eff, exec, err := planVC(t, w, vcInput())
		require.NoError(t, err)
		assert.Equal(t, safety.OutcomeExists, outcomes(eff.Objects)["k3k-cluster vc/vc1"])
		_, err = exec(t.Context())
		require.NoError(t, err)
		assert.NotContains(t, w.realWrites(), "c-host create clusters vc/vc1")
	})

	t.Run("a new provisioning cluster and an existing k3k Cluster", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		w.put("c-host", "clusters", "vc", labeled(build("vc1", "vc", map[string]any{"mode": "shared"}), "c-vc", "uid-vc1"))
		_, _, err := planVC(t, w, vcInput())
		conflict(t, w, err, "k3k Cluster", newRun)
	})
	t.Run("a new provisioning cluster and an existing import object", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		w.put("c-host", "configmaps", "vc", labeled(importObject("ConfigMap").DeepCopy(), "c-vc", "uid-vc1"))
		_, _, err := planVC(t, w, vcInput())
		conflict(t, w, err, "ConfigMap", newRun)
	})
	t.Run("a new provisioning cluster and objects with the placeholder labels", func(t *testing.T) {
		t.Parallel()
		for _, kind := range []string{"k3k Cluster", "ConfigMap"} {
			w := newVCWorld()
			if kind == "k3k Cluster" {
				w.put("c-host", "clusters", "vc", labeled(build("vc1", "vc", map[string]any{"mode": "shared"}), "the-rancher-cluster-id", "the-provisioning-cluster-uid"))
			} else {
				w.put("c-host", "configmaps", "vc", labeled(importObject("ConfigMap").DeepCopy(), "the-rancher-cluster-id", "the-provisioning-cluster-uid"))
			}
			_, _, err := planVC(t, w, vcInput())
			conflict(t, w, err, kind, newRun)
		}
	})
	t.Run("no Rancher cluster id and an existing k3k Cluster", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		unstructured.RemoveNestedField(w.get("local", "clusters", "fleet-default", "vc1").Object, "status", "clusterName")
		w.put("c-host", "clusters", "vc", labeled(build("vc1", "vc", map[string]any{"mode": "shared"}), "the-rancher-cluster-id", "uid-vc1"))
		_, _, err := planVC(t, w, vcInput())
		conflict(t, w, err, "k3k Cluster", noID)
	})
	t.Run("no Rancher cluster id and an existing import object", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		unstructured.RemoveNestedField(w.get("local", "clusters", "fleet-default", "vc1").Object, "status", "clusterName")
		delete(w.objects, vcKey("c-host", "clusters", "vc", "vc1"))
		w.put("c-host", "configmaps", "vc", labeled(importObject("ConfigMap").DeepCopy(), "the-rancher-cluster-id", "uid-vc1"))
		_, _, err := planVC(t, w, vcInput())
		conflict(t, w, err, "ConfigMap", noID)
	})

	t.Run("no uid in the create response", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		w.noUID = true
		_, exec, err := planVC(t, w, vcInput())
		require.NoError(t, err)
		_, err = exec(t.Context())
		require.Error(t, err)
		ce := clierr.From(err)
		assert.Equal(t, clierr.CodeGeneric, ce.Code)
		assert.Contains(t, ce.Message, "the response to the create of provisioning cluster fleet-default/vc1 has no metadata.uid: the command creates no object on host cluster c-host without it, and nothing was created there")
		details, ok := ce.Details.(VirtualClusterObjects)
		require.True(t, ok, "%T", ce.Details)
		assert.Equal(t, map[string]string{
			"provisioning-cluster fleet-default/vc1": safety.OutcomeCreated,
			"k3k-cluster vc/vc1":                     safety.OutcomeNotAttempted,
			"configmap vc/import-vc1":                safety.OutcomeNotAttempted,
			"secret vc/import-vc1":                   safety.OutcomeNotAttempted,
			"job vc/import-vc1":                      safety.OutcomeNotAttempted,
		}, outcomes(details.Objects))
		assert.Equal(t, []string{"local create clusters fleet-default/vc1"}, w.realWrites(), "no host object is created")
	})

	t.Run("from-k3k-cluster with matching labels", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		eff, exec, err := planVC(t, w, fromK3kInput())
		require.NoError(t, err)
		assert.Equal(t, safety.OutcomeExists, outcomes(eff.Objects)["k3k-cluster vc/vc1"])
		for _, warning := range eff.Warnings {
			assert.NotContains(t, warning, "is imported as it is")
		}
		_, err = exec(t.Context())
		require.NoError(t, err)
		_, err = deleteWith(t, w)
		require.NoError(t, err)
		assert.Nil(t, w.get("c-host", "clusters", "vc", "vc1"), "the delete deletes the k3k Cluster that has the labels")
		assert.Empty(t, w.unbound)
	})
}

// fromK3kInput is create virtual-cluster vc1 --cluster c-host --from-k3k-cluster vc/vc1.
func fromK3kInput() input {
	return input{args: []string{"vc1"}, strs: map[string]string{"cluster": "c-host", flagFromK3kCluster: "vc/vc1"}, slices: map[string][]string{}, bools: map[string]bool{"wait": false}}
}

// deleteWith runs delete virtual-cluster vc1 on w and returns its result.
func deleteWith(t *testing.T, w *vcWorld) (runtime.Result, error) {
	t.Helper()
	_, exec, err := deleteVC(t, w)
	if err != nil {
		return runtime.Result{}, err
	}
	return exec(t.Context())
}

// bodiesOf is the decoded bodies of the creates of resource that w was sent on
// cluster, the dry-runs or the real ones, in order.
func bodiesOf(t *testing.T, w *vcWorld, cluster, resource string, dryRun bool) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, b := range w.bodies {
		if b.call.cluster == cluster && b.call.resource == resource && b.call.dryRun == dryRun {
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(b.body), &m))
			out = append(out, m)
		}
	}
	return out
}

// labelsOfBody is metadata.labels of a decoded body.
func labelsOfBody(t *testing.T, body map[string]any) map[string]string {
	t.Helper()
	o := &unstructured.Unstructured{Object: body}
	return o.GetLabels()
}

// hasKeyWithPrefix reports whether a decoded value has a map key with prefix at
// any depth.
func hasKeyWithPrefix(v any, prefix string) bool {
	switch x := v.(type) {
	case map[string]any:
		for k, child := range x {
			if strings.HasPrefix(k, prefix) || hasKeyWithPrefix(child, prefix) {
				return true
			}
		}
	case []any:
		for _, child := range x {
			if hasKeyWithPrefix(child, prefix) {
				return true
			}
		}
	}
	return false
}

const (
	secretPart = "the Secret vc/import-vc1 that --apply creates has in its key url the manifest URL of the Rancher cluster agent, which the command reads during --apply and never shows; the Job reads it into RANCHER_IMPORT_URL"
	labelsPart = "the objects that --apply creates on host cluster c-host get the labels cli.rancher.io/virtual-cluster-id and cli.rancher.io/virtual-cluster-uid; the dry-runs of the preview have the placeholder the-rancher-cluster-id in place of the Rancher cluster id"
)

// TestCreateVirtualClusterPreviewHasThePlaceholdersOfTheValuesItHasNotRead
// asserts the dry-run bodies of the host objects: the two labels with the
// placeholders when the run creates the provisioning cluster, the id
// placeholder and the uid when the provisioning cluster has no
// status.clusterName, and the values when it has both; the one warning that says
// so; the Job's pod template, which is the one that --apply creates and has no
// label key of the CLI; and the values in every host object that --apply
// creates.
func TestCreateVirtualClusterPreviewHasThePlaceholdersOfTheValuesItHasNotRead(t *testing.T) {
	t.Parallel()
	hostResources := []string{"clusters", "configmaps", "jobs", "secrets"}
	placeholders := map[string]string{"cli.rancher.io/virtual-cluster-id": "the-rancher-cluster-id", "cli.rancher.io/virtual-cluster-uid": "the-provisioning-cluster-uid"}
	values := map[string]string{"cli.rancher.io/virtual-cluster-id": "c-vc", "cli.rancher.io/virtual-cluster-uid": "uid-vc1"}

	t.Run("a new provisioning cluster", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		eff, exec, err := planVC(t, w, vcInput())
		require.NoError(t, err)
		for _, r := range hostResources {
			dry := bodiesOf(t, w, "c-host", r, true)
			require.Len(t, dry, 1, r)
			assert.Equal(t, placeholders, labelsOfBody(t, dry[0]), r)
		}
		assert.Contains(t, eff.Warnings, labelsPart+" and the-provisioning-cluster-uid in place of the uid of provisioning cluster fleet-default/vc1, which --apply creates first; "+secretPart)
		for _, warning := range eff.Warnings {
			assert.NotContains(t, warning, "differs from this preview only in its key")
		}
		_, err = exec(t.Context())
		require.NoError(t, err)
		for _, r := range hostResources {
			real := bodiesOf(t, w, "c-host", r, false)
			require.Len(t, real, 1, r)
			assert.Equal(t, values, labelsOfBody(t, real[0]), r)
		}
		jobDry, jobReal := bodiesOf(t, w, "c-host", "jobs", true)[0], bodiesOf(t, w, "c-host", "jobs", false)[0]
		dryTemplate, _, _ := unstructured.NestedMap(jobDry, "spec", "template")
		realTemplate, _, _ := unstructured.NestedMap(jobReal, "spec", "template")
		assert.Equal(t, dryTemplate, realTemplate, "the pod template of the preview is the one that --apply creates")
		assert.False(t, hasKeyWithPrefix(realTemplate, "cli.rancher.io"), "the pod template has no label of the CLI")
		assert.Empty(t, labelsOfBody(t, bodiesOf(t, w, "local", "clusters", false)[0]), "the provisioning cluster has no label")
	})

	t.Run("a provisioning cluster without status.clusterName", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		prov := provisioningCluster(virtualTarget{name: "vc1", namespace: "vc", host: "c-host", hostDisplay: "prod"}, "shared")
		_ = unstructured.SetNestedField(prov.Object, "u-abc", "metadata", "annotations", "field.cattle.io/creatorId")
		prov.SetUID("uid-vc1")
		w.put("local", "clusters", "fleet-default", prov)
		eff, _, err := planVC(t, w, vcInput())
		require.NoError(t, err)
		for _, r := range hostResources {
			dry := bodiesOf(t, w, "c-host", r, true)
			require.Len(t, dry, 1, r)
			assert.Equal(t, map[string]string{"cli.rancher.io/virtual-cluster-id": "the-rancher-cluster-id", "cli.rancher.io/virtual-cluster-uid": "uid-vc1"}, labelsOfBody(t, dry[0]), r)
		}
		assert.Contains(t, eff.Warnings, labelsPart+": provisioning cluster fleet-default/vc1 has no status.clusterName yet, and --apply waits until Rancher sets it; "+secretPart)
	})

	t.Run("a provisioning cluster with the id and the uid", func(t *testing.T) {
		t.Parallel()
		w := newVCWorld()
		existingVirtualCluster(w)
		delete(w.objects, vcKey("c-host", "clusters", "vc", "vc1"))
		eff, _, err := planVC(t, w, vcInput())
		require.NoError(t, err)
		for _, r := range hostResources {
			dry := bodiesOf(t, w, "c-host", r, true)
			require.Len(t, dry, 1, r)
			assert.Equal(t, values, labelsOfBody(t, dry[0]), r)
		}
		assert.Contains(t, eff.Warnings, secretPart)
		for _, warning := range eff.Warnings {
			assert.NotContains(t, warning, "placeholder")
		}
	})
}

// importedWithoutLabelsText is the warning of a run that imports the k3k Cluster
// vc/vc1 without the labels of provisioning cluster fleet-default/vc1.
func importedWithoutLabelsText() string {
	return clierr.Text("k3k Cluster vc/vc1 is imported as it is, without the labels cli.rancher.io/virtual-cluster-id and cli.rancher.io/virtual-cluster-uid, which have the Rancher cluster id and the uid of provisioning cluster fleet-default/vc1 as their values: the command delete virtual-cluster deletes the Rancher cluster and the import objects that have those labels, and leaves this k3k Cluster",
		clierr.Lead("; to preview its delete, run: "), previewDeleteText("k3k Cluster", "c-host", "vc", "vc1"))
}

// TestFromK3kClusterWarnsWhenTheProvisioningClusterExistsAndTheLabelsDiffer
// asserts that a run of create virtual-cluster with --from-k3k-cluster that
// finds the provisioning cluster warns, with the command that previews the
// delete of the k3k Cluster, when the k3k Cluster has no labels or has a
// different uid.
func TestFromK3kClusterWarnsWhenTheProvisioningClusterExistsAndTheLabelsDiffer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		labels func(*unstructured.Unstructured)
	}{
		{"without labels", withLabels("", "")},
		{"with a different uid", withLabels("c-vc", "uid-old")},
	} {
		t.Run("a k3k Cluster "+row.name, func(t *testing.T) {
			t.Parallel()
			w := newVCWorld()
			existingVirtualCluster(w)
			k3k := build("vc1", "vc", map[string]any{"mode": "shared"})
			row.labels(k3k)
			w.put("c-host", "clusters", "vc", k3k)
			eff, _, err := planVC(t, w, fromK3kInput())
			require.NoError(t, err)
			assert.Equal(t, safety.OutcomeExists, outcomes(eff.Objects)["k3k-cluster vc/vc1"])
			assert.Contains(t, eff.Warnings, importedWithoutLabelsText())
		})
	}
}

// TestFromK3kClusterImportsAK3kClusterWithoutLabelsAndDeleteLeavesIt asserts
// that --from-k3k-cluster does not label the k3k Cluster and warns, with the
// command that previews its delete, and that delete virtual-cluster then
// deletes the import objects that have the labels and leaves the k3k Cluster as
// not deleted.
func TestFromK3kClusterImportsAK3kClusterWithoutLabelsAndDeleteLeavesIt(t *testing.T) {
	t.Parallel()
	w := newVCWorld()
	w.put("c-host", "clusters", "vc", build("vc1", "vc", map[string]any{"mode": "shared"}))
	eff, exec, err := planVC(t, w, fromK3kInput())
	require.NoError(t, err)
	assert.Contains(t, eff.Warnings, importedWithoutLabelsText())
	_, err = exec(t.Context())
	require.NoError(t, err)
	assert.Empty(t, w.get("c-host", "clusters", "vc", "vc1").GetLabels(), "the k3k Cluster is imported as it is")
	assert.Equal(t, []string{"local create clusters fleet-default/vc1", "c-host create configmaps vc/import-vc1", "c-host create secrets vc/import-vc1", "c-host create jobs vc/import-vc1"}, w.realWrites())

	w.calls = nil
	eff, exec, err = deleteVC(t, w)
	require.NoError(t, err)
	assert.Contains(t, eff.Warnings, "1 object on host cluster c-host in namespace vc does not have the labels of provisioning cluster fleet-default/vc1 and stays; its message gives the command that previews its delete")
	assert.Equal(t, map[string]string{
		"provisioning-cluster fleet-default/vc1": safety.OutcomeWillBeDeleted,
		"job vc/import-vc1":                      safety.OutcomeWillBeDeleted,
		"configmap vc/import-vc1":                safety.OutcomeWillBeDeleted,
		"secret vc/import-vc1":                   safety.OutcomeWillBeDeleted,
		"k3k-cluster vc/vc1":                     safety.OutcomeNotDeleted,
	}, outcomes(eff.Objects))
	res, err := exec(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "not deleted", resultObjects(t, res)[4].Outcome)
	assert.Equal(t, leftText("k3k Cluster", "vc", "vc1", "c-host",
		"does not have the labels "+labelsOfVC1+", the Rancher cluster id and the uid of provisioning cluster fleet-default/vc1; the command does not delete it"), resultObjects(t, res)[4].Message)
	assert.NotNil(t, w.get("c-host", "clusters", "vc", "vc1"))
	assert.Empty(t, w.unbound)
}
