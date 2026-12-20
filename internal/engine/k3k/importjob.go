package k3k

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The import of a virtual cluster into Rancher: the ConfigMap, the Secret and
// the Job import-<name> in the k3k Cluster's namespace on the host cluster,
// with this CLI's own script. The Job mounts the kubeconfig Secret of the k3k
// Cluster and applies the manifest of the Rancher cluster agent from the
// manifest URL of the new Rancher cluster inside the virtual cluster; the Job
// reads that URL from the Secret import-<name>.
const (
	// ImportScriptAnnotation is the annotation of the import Job that
	// carries the sha256 of the script of the ConfigMap that the Job was created
	// with. When the command runs again, it keeps a Job only when it has the
	// annotation with the hash of the script of this CLI version. The import Secret carries it
	// too: a Secret of the import name without it was not written by this
	// CLI, and the command never replaces or deletes it.
	ImportScriptAnnotation = "cli.rancher.io/import-script"
	// importURLVariable is the environment variable of the Job that carries
	// the manifest URL.
	importURLVariable = "RANCHER_IMPORT_URL"
	// importURLPlaceholder is the value of the import Secret in its
	// server-side dry-run: the manifest URL exists only after the
	// provisioning cluster is created, and no preview shows it.
	importURLPlaceholder = "the-manifest-url-of-the-cluster"
	// urlKey is the key of the import Secret that has the manifest URL,
	// which the Job reads into importURLVariable.
	urlKey = "url"
	// scriptKey and caKey are the keys of the ConfigMap: the script, and
	// the CA certificates of Rancher's cacerts setting when it has a value.
	scriptKey = "import.sh"
	caKey     = "cacerts.pem"
	// defaultShellImage is the image of the Job when the setting shell-image
	// has no value, as the Rancher UI picks it.
	defaultShellImage = "rancher/shell:v0.7.0"
	// importBackoffLimit is the retries of the Job, as the Rancher UI sets
	// them.
	importBackoffLimit = 4
)

// importScriptVerifyingWith is the script of the import Job. It waits for the
// API server of the virtual cluster, downloads the manifest of the Rancher
// cluster agent with curl, which verifies Rancher's certificate (with the CA
// file when one is given), and applies it.
func importScriptVerifyingWith(caFile string) string {
	curl := "curl -sfL"
	if caFile != "" {
		curl += " --cacert " + caFile
	}
	return strings.Join([]string{
		"#!/bin/sh",
		"export KUBECONFIG=/kubeconfig/kubeconfig.yaml",
		"echo 'Waiting for the API server of the virtual cluster'",
		"tries=0",
		"until kubectl get --raw /readyz >/dev/null 2>&1; do",
		"  tries=$((tries + 1))",
		"  if [ \"$tries\" -ge 120 ]; then echo 'The API server of the virtual cluster did not become ready'; exit 1; fi",
		"  sleep 5",
		"done",
		"echo 'Downloading the manifest of the Rancher cluster agent'",
		curl + " -o /tmp/import.yaml \"$" + importURLVariable + "\" || { echo 'The download from Rancher failed'; exit 1; }",
		"echo 'Applying the manifest'",
		"kubectl apply -f /tmp/import.yaml",
		"",
	}, "\n")
}

// importObjects are the ConfigMap, Secret and Job of an import, and the hash
// of the script. The Secret has the manifest URL, which the Job reads
// from it: the Job that the dry-run previews is the Job that the apply
// creates.
type importObjects struct {
	configMap *unstructured.Unstructured
	secret    *unstructured.Unstructured
	job       *unstructured.Unstructured
	hash      string
}

// scriptHash is the hex sha256 of a script.
func scriptHash(script string) string {
	sum := sha256.Sum256([]byte(script))
	return hex.EncodeToString(sum[:])
}

// buildImport builds the import ConfigMap, Secret and Job of the virtual
// cluster name in namespace: the Secret has url under urlKey, and the Job runs
// image with importURLVariable from the Secret. ca is the value of Rancher's
// cacerts setting, "" when it has none.
func buildImport(name, namespace, image, ca, url string) importObjects {
	data := map[string]any{}
	caFile := ""
	if ca != "" {
		data[caKey] = ca
		// The script runs from the directory where the Job's command
		// copied the files (checkedCommand).
		caFile = caKey
	}
	script := importScriptVerifyingWith(caFile)
	data[scriptKey] = script
	hash := scriptHash(script)
	command := checkedCommand(name, data)
	cm := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": importName(name), "namespace": namespace},
		"data":       data,
		// Kubernetes refuses every change of an immutable ConfigMap's data:
		// when the command runs again and must change it, it deletes it and
		// creates it again.
		"immutable": true,
	}}
	job := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]any{
			"name":        importName(name),
			"namespace":   namespace,
			"annotations": map[string]any{ImportScriptAnnotation: hash},
		},
		"spec": map[string]any{
			"backoffLimit": int64(importBackoffLimit),
			"template": map[string]any{
				"spec": map[string]any{
					"restartPolicy": "Never",
					"securityContext": map[string]any{
						"runAsUser": int64(0),
					},
					"containers": []any{map[string]any{
						"name":    "import",
						"image":   image,
						"command": []any{"sh", "-c", command},
						"env": []any{map[string]any{"name": importURLVariable, "valueFrom": map[string]any{
							"secretKeyRef": map[string]any{"name": importName(name), "key": urlKey},
						}}},
						"securityContext": map[string]any{
							"allowPrivilegeEscalation": false,
						},
						"volumeMounts": []any{
							map[string]any{"mountPath": "/scripts", "name": "scripts", "readOnly": true},
							map[string]any{"mountPath": "/kubeconfig", "name": "kubeconfig", "readOnly": true},
						},
					}},
					"volumes": []any{
						map[string]any{"name": "scripts", "configMap": map[string]any{"name": importName(name)}},
						map[string]any{"name": "kubeconfig", "secret": map[string]any{"secretName": kubeconfigSecretName(name)}},
					},
				},
			},
		},
	}}
	secret := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"type":       "Opaque",
		"metadata": map[string]any{
			"name":        importName(name),
			"namespace":   namespace,
			"annotations": map[string]any{ImportScriptAnnotation: hash},
		},
		"stringData": map[string]any{urlKey: url},
	}}
	return importObjects{configMap: cm, secret: secret, job: job, hash: hash}
}

// checkedCommand is the shell command of the import Job. It copies the files
// of the ConfigMap's data from the volume to a new directory of the pod
// (cp -L follows the links of a ConfigMap volume), checks the sha256 of each
// copy against the hash of the data that the command writes, and runs the
// copied script from that directory, where the script reads the copied CA
// file: the check and the run read the same bytes, which the kubelet cannot
// change. The hashes are in the command, which is part of the Job's pod
// template that cannot change after the create: every pod of the Job, a retry
// included, runs only the script that the preview showed.
func checkedCommand(name string, data map[string]any) string {
	var files, lines []string
	for _, key := range []string{scriptKey, caKey} {
		if v, ok := data[key].(string); ok {
			files = append(files, "/scripts/"+key)
			lines = append(lines, "'"+scriptHash(v)+"' '"+key+"'")
		}
	}
	return `d="$(mktemp -d)" && cp -L ` + strings.Join(files, " ") + ` "$d"/ && cd "$d" && printf '%s  %s\n' ` + strings.Join(lines, " ") +
		" | sha256sum -c - >/dev/null 2>&1 || { echo 'The files of the ConfigMap " + importName(name) +
		" differ from the ones that create virtual-cluster previewed; the script did not run'; exit 1; }; exec sh ./" + scriptKey
}

// withURL is a copy of the import Secret with url under urlKey.
func withURL(secret *unstructured.Unstructured, url string) *unstructured.Unstructured {
	out := secret.DeepCopy()
	_ = unstructured.SetNestedField(out.Object, url, "stringData", urlKey)
	return out
}

// isImmutable reports whether an existing ConfigMap has immutable: true.
func isImmutable(existing *unstructured.Unstructured) bool {
	immutable, _, _ := unstructured.NestedBool(existing.Object, "immutable")
	return immutable
}

// sameData reports whether an existing ConfigMap has exactly the data of the
// ConfigMap that the command writes.
func sameData(existing, want *unstructured.Unstructured) bool {
	have, _, _ := unstructured.NestedMap(existing.Object, "data")
	need, _, _ := unstructured.NestedMap(want.Object, "data")
	return maps.EqualFunc(have, need, func(a, b any) bool { return a == b })
}

// shellImage is the image of the import Job, as the Rancher UI picks it:
// the value of the setting shell-image, else defaultShellImage, with the
// value of the setting system-default-registry in front when the image has
// no registry host.
func shellImage(setting, registry string) string {
	image := setting
	if image == "" {
		image = defaultShellImage
	}
	if registry != "" && !imageHasRegistry(image) {
		image = registry + "/" + image
	}
	return image
}

// imageHasRegistry reports whether the first part of an image reference, up
// to the first slash, is a registry host, as the Rancher UI reads it: it has
// a dot or a colon, or it is localhost.
func imageHasRegistry(image string) bool {
	first, _, _ := strings.Cut(image, "/")
	return strings.ContainsAny(first, ".:") || first == "localhost"
}
