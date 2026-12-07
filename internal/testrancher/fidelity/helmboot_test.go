package fidelity

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const (
	communityName   = "rancher-cli-e2e-fidelity"
	communitySubnet = "172.30.1.0/24"
)

type helmRowOptions struct {
	// appVersion is the appVersion of the chart archive the test server
	// returns; the default is the version of the published image.
	appVersion string
	// assets is how the chart's values name the assets image: "block", "inline"
	// or empty for not at all.
	assets string
}

// newCommunityHelmScenario sets up one test case of the community profile's
// helm boot before the copy of the script is written: the helm docker stub, a
// published rancher-server image, and the chart archive and manifest that a
// test server returns. The case adjusts pinRewrites or the stub's files, then
// calls slotScript and run.
func newCommunityHelmScenario(t *testing.T, o helmRowOptions) *scenario {
	t.Helper()
	s := newScenarioWithDocker(t, dockerHelm)
	s.minor = ""
	s.installHelmDocker()
	if o.appVersion == "" {
		o.appVersion = "v2.16.0"
	}
	s.serveCharts(o.appVersion, o.assets)
	s.slot = &slotStub{}
	return s
}

func (s *scenario) communityRoot() string {
	return filepath.Join(s.stateHome, communityName)
}

// requireOrder asserts that the log has a line starting with each prefix, in
// the order given.
func requireOrder(t *testing.T, log []string, prefixes ...string) {
	t.Helper()
	from := 0
	for _, prefix := range prefixes {
		i := slices.IndexFunc(log[from:], func(line string) bool { return strings.HasPrefix(line, prefix) })
		require.GreaterOrEqualf(t, i, 0, "no docker call starting with %q after position %d: %v", prefix, from, log)
		from += i + 1
	}
}

func hasCall(log []string, prefix string) bool {
	return slices.ContainsFunc(log, func(line string) bool { return strings.HasPrefix(line, prefix) })
}

func decodeDocuments(t *testing.T, body []byte) []map[string]any {
	t.Helper()
	dec := yaml.NewDecoder(bytes.NewReader(body))
	var docs []map[string]any
	for {
		var doc map[string]any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return docs
		}
		require.NoError(t, err)
		docs = append(docs, doc)
	}
}

func field(t *testing.T, doc map[string]any, path ...string) any {
	t.Helper()
	var cur any = doc
	for _, key := range path {
		m, ok := cur.(map[string]any)
		require.Truef(t, ok, "%v: %v is not an object", path, cur)
		cur, ok = m[key]
		require.Truef(t, ok, "%v: no %s", path, key)
	}
	return cur
}

// TestHelmBootRefusesARegistryHost asserts that a helm pin whose image names
// a registry host is refused before any docker call and before any state is
// created: the registry reads of a helm boot go to Docker Hub only.
func TestHelmBootRefusesARegistryHost(t *testing.T) {
	t.Parallel()
	s := newScenario(t)
	const image = "registry.example.com/rancher/rancher-server:v2.16.0@" + sampleDigest
	s.pinRewrites = map[string]string{"ORACLE_IMAGE": image}
	s.slotScript()
	res := s.run()
	s.requireRefused(res, "error: a helm boot reads images only from Docker Hub; "+image+" includes a registry host")
	assert.Empty(t, s.reg.recorded())
	assert.Empty(t, s.curlLog())
}

// TestCommunityHelmBootRefusesAHeldSlot asserts that a helm boot of the
// community profile names the profile in the refusal of a port or subnet
// another container or network holds, and that another profile's refusal names
// the community pair when it holds the port.
func TestCommunityHelmBootRefusesAHeldSlot(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		stub func(port int) slotStub
		want func(port int) string
	}{
		{"port held by a container", func(port int) slotStub {
			return slotStub{ps: "c1\n", inspect: fmt.Sprintf("/web %d \n", port)}
		}, func(port int) string {
			return fmt.Sprintf("error: port %d for community is held by container web\n", port)
		}},
		{"subnet held by a network", func(int) slotStub {
			return slotStub{netLS: "n1\n", netInspect: "lab-net 172.30.1.128/25 \n"}
		}, func(int) string {
			return "error: subnet 172.30.1.0/24 for community overlaps network lab-net (172.30.1.128/25)\n"
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newCommunityHelmScenario(t, helmRowOptions{})
			port := s.slotScript()
			stub := c.stub(port)
			s.slot = &stub
			res := s.run()
			require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
			assert.Contains(t, res.stderr, c.want(port))
			assert.NotContains(t, res.stderr, "that is the")
			assertNoRemovalOrBoot(t, res)
			s.requireNoStateCreated()
			assert.Empty(t, s.curlLog(), "nothing is downloaded before the slot is checked")
		})
	}

	t.Run("port outside docker", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		port, _ := reserveOpenPort(t)
		s.slotScriptOn(port)
		res := s.run()
		require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stderr, fmt.Sprintf(
			"error: port %d for community is in use on 127.0.0.1 outside Docker (checked twice, 2 s apart); a pair removed in the last minute can leave the port in TIME_WAIT", port))
		assertNoRemovalOrBoot(t, res)
	})

	t.Run("the community pair holds the port of an upcoming minor", func(t *testing.T) {
		t.Parallel()
		s := newScenario(t)
		s.publishDefaults()
		port := s.slotScript()
		s.slot = &slotStub{ps: "c1\n", inspect: fmt.Sprintf("/%s %d \n", communityName, port)}
		s.env = map[string]string{"E2E_FIDELITY_MINOR": "2.16"}
		res := s.run()
		require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stderr, fmt.Sprintf("error: port %d for 2.16 is held by container %s, the community pair\n", port, communityName))
		assertNoRemovalOrBoot(t, res)
	})

	t.Run("the community's own pair is not a holder", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		port := s.slotScript()
		stub := ownPair(communityName, port, communitySubnet)
		s.slot = &stub
		s.helm.setPod("rancher/rancher:v9.9.9", "docker.io/rancher/rancher@"+sampleDigest)
		res := s.run()
		assert.NotContains(t, res.stderr, "is held by")
		assert.NotContains(t, res.stderr, "overlaps network")
		assert.Contains(t, res.stderr, "the Rancher pod runs rancher/rancher:v9.9.9")
	})
}

// stopsBeforeTheLock asserts what every failure before the lock has in
// common: exit 1, the message, nothing removed, created or booted, and no
// state under the state home.
func stopsBeforeTheLock(t *testing.T, s *scenario, res runResult, message string) {
	t.Helper()
	require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
	assert.Contains(t, res.stderr, message)
	assert.Contains(t, res.stderr, "nothing was removed")
	for _, line := range res.log {
		for _, prefix := range []string{"rm ", "run -d", "network create", "network rm", "exec"} {
			assert.Falsef(t, strings.HasPrefix(line, prefix), "docker call %q must not happen before the lock: %v", line, res.log)
		}
	}
	s.requireNoStateCreated()
	_, err := os.Stat(s.communityRoot())
	assert.True(t, os.IsNotExist(err))
}

// TestHelmBootStopsBeforeTheLock asserts that a chart archive or manifest
// with another sha256, an archive of another appVersion, a node k3s image
// whose tag is not the server image's CATTLE_K3S_VERSION, a failed download
// and a failed pull each end the run before the lock with their own message;
// nothing is removed.
func TestHelmBootStopsBeforeTheLock(t *testing.T) {
	t.Parallel()
	zeros := strings.Repeat("0", 64)

	t.Run("archive with another sha256", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		f := s.helm
		s.pinRewrites["ORACLE_CHART"] = f.chartURL + "@sha256:" + zeros
		s.slotScript()
		res := s.run()
		stopsBeforeTheLock(t, s, res, fmt.Sprintf("error: the chart archive %s has sha256 %s, not the pinned %s;", f.chartURL, f.chartSHA, zeros))
		assert.Equal(t, []string{"real " + f.chartURL}, s.curlLog(), "the manifest is not downloaded after a bad archive")
	})
	t.Run("manifest with another sha256", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		f := s.helm
		s.pinRewrites["CERT_MANAGER_MANIFEST"] = f.manifestURL + "@sha256:" + zeros
		s.slotScript()
		res := s.run()
		stopsBeforeTheLock(t, s, res, fmt.Sprintf("error: the cert-manager manifest %s has sha256 %s, not the pinned %s;", f.manifestURL, f.manifestSHA, zeros))
	})
	t.Run("archive of another appVersion", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{appVersion: "v2.16.1"})
		s.slotScript()
		res := s.run()
		stopsBeforeTheLock(t, s, res, "error: the chart archive's appVersion is v2.16.1, but the CATTLE_SERVER_VERSION of "+s.helm.oracleImage+" is v2.16.0")
	})
	t.Run("archive of the same appVersion passes the check", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		s.helm.setPod("rancher/rancher:v9.9.9", "docker.io/rancher/rancher@"+sampleDigest)
		s.slotScript()
		res := s.run()
		assert.NotContains(t, res.stderr, "appVersion")
		assert.Contains(t, res.stderr, "the Rancher pod runs rancher/rancher:v9.9.9", "the run got past the checks before the lock to the boot")
	})
	t.Run("rancher-server image that names another k3s", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{assets: "block"})
		s.pinRewrites["ORACLE_LOCAL_K3S_IMAGE"] = "rancher/k3s:v1.37.2-k3s1@sha256:" + strings.Repeat("a", 64)
		s.slotScript()
		res := s.run()
		stopsBeforeTheLock(t, s, res, "names CATTLE_K3S_VERSION v1.37.1+k3s1, but the k3s image of the node container is tagged v1.37.2-k3s1;")
		assert.False(t, hasCall(res.log, "run --rm"), "the k3s version of a rancher-server image is read from the registry")
	})
	t.Run("archive that cannot be downloaded", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		f := s.helm
		s.pinRewrites["ORACLE_CHART"] = f.server.URL + "/missing.tgz@sha256:" + f.chartSHA
		s.slotScript()
		res := s.run()
		stopsBeforeTheLock(t, s, res, "error: could not download the chart archive "+f.server.URL+"/missing.tgz;")
	})
	t.Run("image that cannot be pulled", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		k3sPin := s.pinRewrites["ORACLE_LOCAL_K3S_IMAGE"]
		s.helm.files["pull_fail"] = k3sPin + "\n"
		s.slotScript()
		res := s.run()
		stopsBeforeTheLock(t, s, res, "error: could not pull "+k3sPin+"; nothing was removed")
		assert.Empty(t, s.curlLog(), "nothing is downloaded after a failed pull")
	})
}

// TestHelmBoot asserts the boot of the community profile's helm pin from the
// node container to the check of the running pod: the docker run line, the
// order of the steps, the password only on the stdin of the secret manifest,
// the HelmChart object with exactly the chart values, the post-rollout check
// against the pinned image, that a check that passes goes on to the wait for
// Rancher, and that a helm boot waits 60 tries for the webhook.
func TestHelmBoot(t *testing.T) {
	t.Parallel()
	password := regexp.MustCompile(`^[a-zA-Z0-9]{20}$`)

	t.Run("the steps, the password and the HelmChart", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		f := s.helm
		k3sPin := s.pinRewrites["ORACLE_LOCAL_K3S_IMAGE"]
		port := s.slotScript()
		s.canned("/ping", 200, "pong")
		res := s.run()

		require.Equalf(t, 1, res.code, "the run goes on to the wait for the webhook and stops there; stderr: %s", res.stderr)
		assert.Contains(t, res.stderr, "error: rancher-webhook not ready within 10 minutes")
		assert.Contains(t, res.stdout, "==> rancher-webhook wait: 60 tries, 10 s apart")
		image := f.oracleImage
		requireOrder(t, res.log,
			"network create --subnet "+communitySubnet+" "+communityName+"-net",
			fmt.Sprintf("run -d --name %s --privileged --network %s-net --ip 172.30.1.2 -p 127.0.0.1:%d:443 --tmpfs /run --tmpfs /var/run %s server --cluster-init --disable=traefik,servicelb,metrics-server,local-storage --node-name=local-node",
				communityName, communityName, port, k3sPin),
			"exec "+communityName+" kubectl get nodes",
			"exec -i "+communityName+" kubectl apply -f -",
			"exec "+communityName+" kubectl -n cert-manager rollout status deploy/cert-manager --timeout=300s",
			"exec "+communityName+" kubectl -n cert-manager rollout status deploy/cert-manager-cainjector",
			"exec "+communityName+" kubectl -n cert-manager rollout status deploy/cert-manager-webhook",
			"exec "+communityName+" kubectl get validatingwebhookconfiguration cert-manager-webhook",
			"exec "+communityName+" kubectl wait --for=condition=Established crd/issuers.cert-manager.io",
			"exec "+communityName+" kubectl -n cert-manager get pods",
			"exec -i "+communityName+" kubectl create -f -",
			"exec -i "+communityName+" kubectl apply -f -",
			"exec "+communityName+" kubectl -n cattle-system get deploy rancher -o name",
			"exec "+communityName+" kubectl -n cattle-system rollout status deploy/rancher",
			"exec "+communityName+" kubectl -n cattle-system get pods -l app=rancher",
			"exec "+communityName+" kubectl -n cattle-system get deploy rancher-webhook",
		)
		for _, ref := range []string{k3sPin, scriptLiteral(t, "K3S_IMAGE")} {
			assert.Contains(t, res.log, "pull -q "+ref)
		}
		assert.False(t, hasCall(res.log, "pull -q "+image), "the node container pulls the server image, the host does not")
		assert.False(t, hasCall(res.log, "run --rm"), "the k3s version of the server image is read from the registry")
		require.GreaterOrEqual(t, len(s.curlLog()), 2)
		assert.Equal(t, []string{"real " + f.chartURL, "real " + f.manifestURL}, s.curlLog()[:2])
		argv := readLines(t, filepath.Join(s.stubDir, "curl.argv"))
		require.Len(t, argv, 2)
		for i, url := range []string{f.chartURL, f.manifestURL} {
			assert.Regexp(t, "^--fail --location --proto-redir =https --silent --show-error --max-time 60 --output "+regexp.QuoteMeta(s.tmpDir)+"/[^ ]+ "+regexp.QuoteMeta(url)+"$", argv[i])
		}

		records := s.stdins()
		require.Len(t, records, 3)
		assert.Equal(t, f.manifest, records[0].body, "the checked manifest goes to kubectl apply as it was downloaded")

		assert.Equal(t, "create -f -", records[1].args, "the secret is created, not applied: nothing keeps the password in an annotation")
		secret := decodeDocuments(t, records[1].body)
		require.Len(t, secret, 2)
		assert.Equal(t, "Namespace", field(t, secret[0], "kind"))
		assert.Equal(t, "cattle-system", field(t, secret[0], "metadata", "name"))
		assert.Equal(t, "Secret", field(t, secret[1], "kind"))
		assert.Equal(t, "bootstrap-secret", field(t, secret[1], "metadata", "name"))
		assert.Equal(t, "cattle-system", field(t, secret[1], "metadata", "namespace"))
		pw, ok := field(t, secret[1], "stringData", "bootstrapPassword").(string)
		require.True(t, ok)
		assert.Regexp(t, password, pw)
		assert.Equal(t, 1, bytes.Count(records[1].body, []byte(pw)), "the password is in the secret manifest once")

		for _, where := range []struct {
			name string
			text string
		}{
			{"the docker argv log", strings.Join(res.log, "\n")},
			{"the manifest apply", string(records[0].body)},
			{"the HelmChart apply", string(records[2].body)},
			{"the curl log", strings.Join(s.curlLog(), "\n")},
			{"stdout", res.stdout},
			{"stderr", res.stderr},
		} {
			assert.NotContainsf(t, where.text, pw, "the password is not in %s", where.name)
		}

		chart := decodeDocuments(t, records[2].body)
		require.Len(t, chart, 1)
		assert.Equal(t, "helm.cattle.io/v1", field(t, chart[0], "apiVersion"))
		assert.Equal(t, "HelmChart", field(t, chart[0], "kind"))
		assert.Equal(t, "rancher", field(t, chart[0], "metadata", "name"))
		assert.Equal(t, "kube-system", field(t, chart[0], "metadata", "namespace"))
		spec, ok := field(t, chart[0], "spec").(map[string]any)
		require.True(t, ok)
		assert.ElementsMatch(t, []string{"targetNamespace", "failurePolicy", "chartContent", "valuesContent"}, mapKeys(spec), "no spec.chart and no spec.repo")
		assert.Equal(t, "cattle-system", spec["targetNamespace"])
		assert.Equal(t, "abort", spec["failurePolicy"], "a failed install is not uninstalled and installed again, which would delete the bootstrap secret")
		content, err := base64.StdEncoding.DecodeString(spec["chartContent"].(string))
		require.NoError(t, err)
		assert.Equal(t, f.chartSHA, sha256Hex(content), "chartContent is the archive whose sha256 was checked")
		var values map[string]any
		require.NoError(t, yaml.Unmarshal([]byte(spec["valuesContent"].(string)), &values))
		_, tag, _ := strings.Cut(strings.SplitN(image, "@", 2)[0], ":")
		assert.Equal(t, map[string]any{
			"replicas":        1,
			"hostNetwork":     true,
			"networkExposure": map[string]any{"type": "none"},
			"image":           map[string]any{"repository": "rancher/rancher-server", "tag": tag + "@" + strings.SplitN(image, "@", 2)[1]},
			"startupProbe":    map[string]any{"failureThreshold": 30},
		}, values, "exactly the chart values; no rancherImage, rancherImageTag, bootstrapPassword or assetsImage")
	})

	t.Run("a kept pair starts with a restart policy", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		s.helm.setPod("rancher/rancher:v9.9.9", "docker.io/rancher/rancher@"+sampleDigest)
		s.slotScript()
		s.env["E2E_FIDELITY_KEEP"] = "1"
		res := s.run()
		assert.True(t, hasCall(res.log, "run -d --name "+communityName+" --privileged --restart unless-stopped --network"), "log: %v", res.log)
		removals := 0
		for _, line := range res.log {
			if strings.HasPrefix(line, "rm ") {
				removals++
			}
		}
		assert.Equal(t, 1, removals, "the removal before the boot only; a kept pair is not removed on failure")
	})

	for _, c := range []struct {
		name    string
		image   string
		imageID string
		want    string
	}{
		{"a pod that runs another image", "rancher/rancher:v2.14.0", "docker.io/rancher/rancher@IMAGEDIGEST",
			"error: the Rancher pod runs rancher/rancher:v2.14.0, not the pinned IMAGE"},
		{"a pod built with rancherImage set", "example.com/team/rancher:custom", "docker.io/rancher/rancher@IMAGEDIGEST",
			"error: the Rancher pod runs example.com/team/rancher:custom, not the pinned IMAGE"},
		{"a pod whose imageID names another digest", "IMAGE", "docker.io/rancher/rancher@" + sampleDigest,
			"does not end in the pinned digest IMAGEDIGEST"},
		{"a pod with no imageID", "IMAGE", "", "error: the Rancher pod's imageID <empty> does not end in the pinned digest IMAGEDIGEST"},
		{"a pod without a container named rancher", "", "docker.io/rancher/rancher@IMAGEDIGEST", "error: the Rancher pod has no container named rancher"},
		{"no pod", "", "", "error: the cluster in the node container has no Rancher pod"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newCommunityHelmScenario(t, helmRowOptions{})
			f := s.helm
			digest := f.oracleImage[strings.Index(f.oracleImage, "@")+1:]
			expand := func(text string) string {
				return strings.NewReplacer("IMAGEDIGEST", digest, "IMAGE", f.oracleImage).Replace(text)
			}
			switch {
			case c.image == "" && c.imageID != "":
				f.setPod("", expand(c.imageID))
			case c.image == "":
				f.files["pod_lines"] = ""
			default:
				f.setPod(expand(c.image), expand(c.imageID))
			}
			s.slotScript()
			res := s.run()
			require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
			assert.Contains(t, res.stderr, expand(c.want))
			assert.NotContains(t, res.stdout, "waiting for https://", "the run stops before the wait for Rancher")
			for _, line := range s.curlLog() {
				assert.NotContains(t, line, "/ping")
			}
			assert.True(t, hasCall(res.log, "rm -f -v"), "the failed pair is removed")
		})
	}
}

// TestHelmBootWithTheAssetsImage asserts that a chart whose values name the
// assets image gets that image's digest in its values, beside the server
// image, and that the k3s version of the node container's image comes from
// the server image's CATTLE_K3S_VERSION with no run of the image.
func TestHelmBootWithTheAssetsImage(t *testing.T) {
	t.Parallel()
	s := newCommunityHelmScenario(t, helmRowOptions{assets: "block"})
	f := s.helm
	s.helm.setPod("rancher/rancher-server:v9.9.9", "docker.io/rancher/rancher-server@"+sampleDigest)
	s.slotScript()
	res := s.run()
	require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
	assert.False(t, hasCall(res.log, "run --rm"))
	assert.False(t, hasCall(res.log, "pull -q "+f.oracleImage), "the node container pulls the server image, the host does not")
	assert.Contains(t, res.log, "pull -q rancher/k3s:v1.37.1-k3s1@sha256:"+strings.Repeat("a", 64))

	records := s.stdins()
	require.Len(t, records, 3)
	chart := decodeDocuments(t, records[2].body)
	spec := field(t, chart[0], "spec").(map[string]any)
	var values map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(spec["valuesContent"].(string)), &values))
	digest := f.oracleImage[strings.Index(f.oracleImage, "@")+1:]
	assert.Equal(t, map[string]any{"repository": "rancher/rancher-server", "tag": "v2.16.0@" + digest}, values["image"])
	assets := values["assetsImage"].(map[string]any)
	assert.Regexp(t, `^v2\.16-20261027T2136Z-dev@sha256:[0-9a-f]{64}$`, assets["tag"])
	assert.Equal(t, s.reg.tags["rancher/rancher-assets:v2.16-20261027T2136Z-dev"], strings.SplitN(assets["tag"].(string), "@", 2)[1])
	assert.Contains(t, res.stderr, "error: the Rancher pod runs rancher/rancher-server:v9.9.9")
}

// writeState writes a kept pair's state file and CA under the state root, as
// a boot with E2E_FIDELITY_KEEP leaves them.
func (s *scenario) writeState(root string, state map[string]any) {
	s.t.Helper()
	require.NoError(s.t, os.MkdirAll(root, 0o700))
	raw, err := json.Marshal(state)
	require.NoError(s.t, err)
	require.NoError(s.t, os.WriteFile(filepath.Join(root, "state.json"), raw, 0o600))
	require.NoError(s.t, os.WriteFile(filepath.Join(root, "ca.pem"), []byte("-----BEGIN CERTIFICATE-----\nstub\n-----END CERTIFICATE-----\n"), 0o600))
}

// helmState is the state file of a kept community helm pair that names the
// pins of the row's script copy.
func (s *scenario) helmState(t *testing.T) map[string]any {
	t.Helper()
	f := s.helm
	return map[string]any{
		"containerId": "oracle-id", "adminToken": "token", "oracleImage": f.oracleImage,
		"k3sContainerId": "k3s-id", "k3sImage": scriptLiteral(t, "K3S_IMAGE"), "downstream": "c-m-abc",
		"boot": "helm", "chart": s.pinRewrites["ORACLE_CHART"],
		"localK3sImage": s.pinRewrites["ORACLE_LOCAL_K3S_IMAGE"],
		"assetsImage":   "",
		"certManager":   map[string]any{"manifest": s.pinRewrites["CERT_MANAGER_MANIFEST"], "images": []string{}},
	}
}

func (s *scenario) keepIDs(container string) {
	s.t.Helper()
	s.helm.files["ids"] = container + " oracle-id\n" + container + "-k3s k3s-id\n"
}

func resolved(t *testing.T, path string) string {
	t.Helper()
	out, err := filepath.EvalSymlinks(path)
	require.NoError(t, err)
	return out
}

// TestHelmKeptPair asserts how a kept pair is reused or rebuilt: a healthy
// kept community helm pair makes no pull, download or removal, waits 60 tries
// for the webhook and runs the test suite; an upcoming pair's drift run is
// unchanged; a Prime pair whose state file has no boot is reused as a
// container boot with 30 tries; a pair of another chart runs the steps before
// the lock; a pair that fails its health check stops the run with exit 4,
// removes nothing and downloads nothing.
func TestHelmKeptPair(t *testing.T) {
	t.Parallel()
	t.Run("a healthy community helm pair", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		port := s.slotScript()
		stub := ownPair(communityName, port, communitySubnet)
		s.slot = &stub
		s.writeState(s.communityRoot(), s.helmState(t))
		s.keepIDs(communityName)
		s.cannedHealthy("c-m-abc")
		s.env["E2E_FIDELITY_KEEP"] = "1"
		res := s.run()

		require.Equalf(t, 0, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stdout, "==> reusing healthy kept container")
		assert.Contains(t, res.stdout, "==> rancher-webhook wait: 60 tries, 10 s apart")
		env, called := s.goEnv()
		require.True(t, called)
		assert.NotContains(t, env, "E2E_FIDELITY_DRIFT_PROFILE")
		assert.Equal(t, s.helm.oracleImage, env["E2E_FIDELITY_ORACLE_IMAGE"])
		for _, prefix := range []string{"rm ", "run ", "pull "} {
			assert.Falsef(t, hasCall(res.log, prefix), "a healthy kept pair makes no %q call: %v", prefix, res.log)
		}
		for _, line := range s.curlLog() {
			assert.NotContains(t, line, "real ", "a healthy kept pair downloads nothing")
		}
	})

	t.Run("a healthy upcoming pair with a drift run", func(t *testing.T) {
		t.Parallel()
		s := newScenarioWithDocker(t, dockerHelm)
		image := s.publishDefaults()
		oracle := "rancher/rancher:head@" + image.ListDigest
		s.present = []string{oracle, s.k3sRef}
		port := s.slotScript()
		s.installHelmDocker()
		const container = "rancher-cli-e2e-fidelity-v2.16"
		stub := ownPair(container, port, "172.30.3.0/24")
		s.slot = &stub
		s.writeState(filepath.Join(s.stateHome, container), map[string]any{
			"containerId": "oracle-id", "adminToken": "token", "oracleImage": oracle,
			"k3sContainerId": "k3s-id", "k3sImage": s.k3sRef, "downstream": "c-m-abc",
		})
		s.keepIDs(container)
		s.cannedHealthy("c-m-abc")
		s.env = map[string]string{"E2E_FIDELITY_MINOR": "2.16", "E2E_FIDELITY_KEEP": "1", "E2E_FIDELITY_DRIFT": "1"}
		res := s.run()

		require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stdout, "==> drift run of 2.16 against the community goldens\n")
		assert.Contains(t, res.stdout, "==> rancher-webhook wait: 60 tries, 10 s apart")
		env, _ := s.goEnv()
		assert.Equal(t, "upcoming", env["E2E_FIDELITY_DRIFT_PROFILE"])
		assert.Equal(t, "2.16", env["E2E_FIDELITY_MINOR"])
		assert.Equal(t, filepath.Join(resolved(t, s.copyRoot), "internal", "testrancher", "fidelity", "testdata", "upcoming", "v2.16.json"), env["E2E_FIDELITY_DRIFT_KNOWN"])
	})

	t.Run("a Prime pair whose state has no boot is reused as a container boot", func(t *testing.T) {
		t.Parallel()
		s := newScenarioWithDocker(t, dockerHelm)
		s.minor = ""
		s.installHelmDocker()
		s.slotScript()
		state := map[string]any{
			"containerId": "oracle-id", "adminToken": "token", "oracleImage": scriptLiteral(t, "PRIME_ORACLE_IMAGE"),
			"k3sContainerId": "k3s-id", "k3sImage": scriptLiteral(t, "K3S_IMAGE"), "downstream": "c-m-abc",
			"chart": "left over from another pin",
		}
		const prime = "rancher-cli-e2e-fidelity-prime"
		root := filepath.Join(s.stateHome, prime)
		s.writeState(root, state)
		s.keepIDs(prime)
		s.cannedHealthy("c-m-abc")
		s.env = map[string]string{"E2E_FIDELITY_KEEP": "1", "E2E_FIDELITY_PRIME": "1"}
		res := s.run()

		require.Equalf(t, 0, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stdout, "==> reusing healthy kept container")
		assert.Contains(t, res.stdout, "==> rancher-webhook wait: 30 tries, 10 s apart")
		assert.Contains(t, res.stdout, "==> prime oracle bootstrap smoke passed")
		for _, prefix := range []string{"rm ", "run ", "pull "} {
			assert.Falsef(t, hasCall(res.log, prefix), "a Prime pair whose state file has no boot is reused: %v", res.log)
		}
		for _, line := range s.curlLog() {
			assert.NotContains(t, line, "real ")
		}
		_, called := s.goEnv()
		assert.False(t, called, "the Prime profile runs the boot smoke, not the test suite")
		raw, err := os.ReadFile(filepath.Join(root, "state.json"))
		require.NoError(t, err)
		var after map[string]any
		require.NoError(t, json.Unmarshal(raw, &after))
		assert.Equal(t, state, after, "a reused pair's state file is not rewritten")
	})

	t.Run("a kept pair of another chart runs the steps before the lock", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		s.helm.setPod("rancher/rancher:v9.9.9", "docker.io/rancher/rancher@"+sampleDigest)
		s.slotScript()
		state := s.helmState(t)
		state["chart"] = "https://example.com/rancher-2.14.0.tgz@sha256:" + strings.Repeat("b", 64)
		s.writeState(s.communityRoot(), state)
		s.keepIDs(communityName)
		s.cannedHealthy("c-m-abc")
		s.env["E2E_FIDELITY_KEEP"] = "1"
		res := s.run()

		require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stdout, "==> kept pair was created from different chart, k3s or cert-manager pins; recreating")
		assert.Equal(t, []string{"real " + s.helm.chartURL, "real " + s.helm.manifestURL}, s.curlLog())
		requireOrder(t, res.log, "pull -q ", "rm -f -v", "run -d --name "+communityName)
	})

	t.Run("a kept pair that fails its health check stops the run and removes nothing", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		s.helm.setPod("rancher/rancher:v9.9.9", "docker.io/rancher/rancher@"+sampleDigest)
		port := s.slotScript()
		s.writeState(s.communityRoot(), s.helmState(t))
		s.keepIDs(communityName)
		s.canned("/ping", 200, "no reply")
		s.env["E2E_FIDELITY_KEEP"] = "1"
		res := s.run()

		require.Equalf(t, 4, res.code, "stderr: %s", res.stderr)
		assert.NotContains(t, res.stdout, "==> reusing healthy kept container")
		assert.Contains(t, res.stderr, "error: E2E_FIDELITY_KEEP=1: the kept pair "+communityName+" on port "+fmt.Sprint(port)+" failed its ping check: ")
		assert.Equal(t, []string{"canned https://127.0.0.1:" + fmt.Sprint(port) + "/ping"}, s.curlLog(), "a kept pair that passed read_kept_state downloads nothing")
		for _, prefix := range []string{"rm ", "run ", "network rm", "network create"} {
			assert.Falsef(t, hasCall(res.log, prefix), "no %q call: %v", prefix, res.log)
		}
	})
}

func mapKeys(m map[string]any) []string {
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

// stateProgram runs the state functions of the script against a docker stub
// that knows two containers.
func stateProgram(t *testing.T, body string) (stateFile string, stdout string) {
	t.Helper()
	testfs.SkipOnWindows(t, "scripts/e2e-fidelity is a bash script")
	dir := t.TempDir()
	stateFile = filepath.Join(dir, "state.json")
	testfs.WriteExecutable(t, filepath.Join(dir, "docker"), []byte(helmDockerStubScript))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ids"), []byte("pair oracle-id\npair-k3s k3s-id\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "log"), nil, 0o600))
	program := "set -euo pipefail\n" +
		"STATE_FILE=" + stateFile + " CONTAINER=pair K3S_CONTAINER=pair-k3s ORACLE_IMAGE=oracle K3S_IMAGE=k3s ADMIN_TOKEN=token DOWNSTREAM_ID=c-1 PAIR_INSTALL_UUID=" + testPairInstallUUID + "\n" +
		"CHART_PIN=chart LOCAL_K3S_PIN=node-k3s CERT_MANAGER_MANIFEST=manifest\n" +
		shellFunction(t, "read_state") + shellFunction(t, "load_helm_state") + shellFunction(t, "write_state") + body + "\n"
	cmd := exec.CommandContext(t.Context(), "bash", "-c", program)
	cmd.Env = []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"), "STUB_LOG=" + filepath.Join(dir, "log"), "STUB_DIR=" + dir}
	out, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "output: %s", out)
	return stateFile, string(out)
}

// TestWriteStateRecordsTheBoot asserts that write_state records the boot, that
// a container pair's state has none of the helm fields, and that a reused helm
// pair's state keeps the assets image and the cert-manager image digests it
// read from the state file, which the run did not compute.
func TestWriteStateRecordsTheBoot(t *testing.T) {
	t.Parallel()
	read := func(t *testing.T, path string) map[string]any {
		t.Helper()
		raw, err := os.ReadFile(path)
		require.NoError(t, err)
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		var state map[string]any
		require.NoError(t, json.Unmarshal(raw, &state))
		return state
	}

	t.Run("container", func(t *testing.T) {
		t.Parallel()
		path, _ := stateProgram(t, `BOOT=container; HELM_ASSETS_IMAGE=""; CERT_MANAGER_IMAGES="[]"; write_state`)
		assert.Equal(t, map[string]any{
			"containerId": "oracle-id", "adminToken": "token", "oracleImage": "oracle",
			"k3sContainerId": "k3s-id", "k3sImage": "k3s", "downstream": "c-1", "boot": "container",
			"installUuid": testPairInstallUUID,
		}, read(t, path))
	})

	t.Run("a computed helm pair", func(t *testing.T) {
		t.Parallel()
		path, _ := stateProgram(t, `BOOT=helm; HELM_ASSETS_IMAGE="tag@sha256:aa"; CERT_MANAGER_IMAGES='["quay.io/x@sha256:bb"]'; write_state`)
		assert.Equal(t, map[string]any{
			"containerId": "oracle-id", "adminToken": "token", "oracleImage": "oracle",
			"k3sContainerId": "k3s-id", "k3sImage": "k3s", "downstream": "c-1", "boot": "helm",
			"installUuid": testPairInstallUUID,
			"chart":       "chart", "localK3sImage": "node-k3s", "assetsImage": "tag@sha256:aa",
			"certManager": map[string]any{"manifest": "manifest", "images": []any{"quay.io/x@sha256:bb"}},
		}, read(t, path))
	})

	t.Run("a reused helm pair keeps the values it did not compute", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		previous := filepath.Join(dir, "previous.json")
		require.NoError(t, os.WriteFile(previous, []byte(`{"assetsImage":"old@sha256:cc","certManager":{"manifest":"manifest","images":["quay.io/y@sha256:dd"]}}`), 0o600))
		path, _ := stateProgram(t, `cp `+previous+` "${STATE_FILE}"; BOOT=helm; HELM_ASSETS_IMAGE=""; CERT_MANAGER_IMAGES="[]"; load_helm_state; write_state`)
		state := read(t, path)
		assert.Equal(t, "old@sha256:cc", state["assetsImage"])
		assert.Equal(t, map[string]any{"manifest": "manifest", "images": []any{"quay.io/y@sha256:dd"}}, state["certManager"])
	})

	t.Run("a state file with the removed localK3sSource key is read and written without it", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		previous := filepath.Join(dir, "previous.json")
		require.NoError(t, os.WriteFile(previous, []byte(`{"assetsImage":"old@sha256:cc","localK3sSource":"CATTLE_K3S_VERSION","certManager":{"manifest":"manifest","images":[]}}`), 0o600))
		path, _ := stateProgram(t, `cp `+previous+` "${STATE_FILE}"; BOOT=helm; HELM_ASSETS_IMAGE=""; CERT_MANAGER_IMAGES="[]"; load_helm_state; write_state`)
		state := read(t, path)
		assert.Equal(t, "old@sha256:cc", state["assetsImage"])
		assert.NotContains(t, state, "localK3sSource")
	})
}

// TestHelmKeptPairFields asserts that a kept pair is recreated, and the
// checks and downloads of helm_prepare run before the lock, when any one of
// the state file fields it is compared by differs: the boot, the image, the
// chart, the k3s image of the node container and the cert-manager manifest.
// The pair would otherwise pass every health check, so a comparison that is
// missing shows as a reused pair or as work done after the lock. A container
// id that differs from the state file's stops the run instead; the tests of
// keepreuse_test.go assert that.
func TestHelmKeptPairFields(t *testing.T) {
	t.Parallel()
	zeros := strings.Repeat("0", 64)
	rows := []struct {
		name   string
		change func(s *scenario, state map[string]any)
	}{
		{"boot", func(_ *scenario, state map[string]any) { state["boot"] = "container" }},
		{"oracleImage", func(_ *scenario, state map[string]any) {
			state["oracleImage"] = "rancher/rancher-server:v2.15.1@sha256:" + zeros
		}},
		{"chart", func(_ *scenario, state map[string]any) {
			state["chart"] = "https://example.com/rancher-2.14.0.tgz@sha256:" + zeros
		}},
		{"localK3sImage", func(_ *scenario, state map[string]any) {
			state["localK3sImage"] = "rancher/k3s:v1.36.1-k3s1@sha256:" + zeros
		}},
		{"certManager.manifest", func(_ *scenario, state map[string]any) {
			state["certManager"] = map[string]any{"manifest": "https://example.com/cert-manager.yaml@sha256:" + zeros, "images": []string{}}
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newCommunityHelmScenario(t, helmRowOptions{})
			s.helm.setPod("rancher/rancher:v9.9.9", "docker.io/rancher/rancher@"+sampleDigest)
			s.slotScript()
			state := s.helmState(t)
			s.keepIDs(communityName)
			row.change(s, state)
			s.writeState(s.communityRoot(), state)
			s.cannedHealthy("c-m-abc")
			s.env["E2E_FIDELITY_KEEP"] = "1"
			res := s.run()

			require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
			assert.NotContains(t, res.stdout, "==> reusing healthy kept container")
			assert.Equal(t, []string{"real " + s.helm.chartURL, "real " + s.helm.manifestURL}, s.curlLog(), "the work runs before the lock, and the pair does not pass the health check")
			requireOrder(t, res.log, "pull -q ", "rm -f -v", "run -d --name "+communityName)
		})
	}
}

// TestHelmKeepStopsBeforeTheLockWithoutState asserts that a failure
// before the lock in a run with E2E_FIDELITY_KEEP=1 and no state file creates
// no state root and removes nothing.
func TestHelmKeepStopsBeforeTheLockWithoutState(t *testing.T) {
	t.Parallel()
	s := newCommunityHelmScenario(t, helmRowOptions{})
	zeros := strings.Repeat("0", 64)
	s.pinRewrites["ORACLE_CHART"] = s.helm.chartURL + "@sha256:" + zeros
	s.slotScript()
	s.env["E2E_FIDELITY_KEEP"] = "1"
	res := s.run()
	stopsBeforeTheLock(t, s, res, "error: the chart archive "+s.helm.chartURL+" has sha256 ")
}

// reuseProgram runs reuse_state against a state file and a docker stub that
// knows the pair's container, and prints its status and the values it loaded.
func reuseProgram(t *testing.T, state map[string]any, computed bool) string {
	t.Helper()
	testfs.SkipOnWindows(t, "scripts/e2e-fidelity is a bash script")
	dir := t.TempDir()
	stateFile := filepath.Join(dir, "state.json")
	raw, err := json.Marshal(state)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(stateFile, raw, 0o600))
	testfs.WriteExecutable(t, filepath.Join(dir, "docker"), []byte(helmDockerStubScript))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ids"), []byte("pair oracle-id\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "log"), nil, 0o600))
	program := "set -uo pipefail\n" +
		"STATE_FILE=" + stateFile + " CONTAINER=pair ORACLE_IMAGE=oracle BIND_ADDR=127.0.0.1 BOOT=helm\n" +
		"CHART_PIN=chart LOCAL_K3S_PIN=node-k3s CERT_MANAGER_MANIFEST=manifest\n"
	if computed {
		program += "HELM_COMPUTED=1 HELM_ASSETS_IMAGE=computed@sha256:aa\n"
	} else {
		program += "HELM_COMPUTED='' HELM_ASSETS_IMAGE=''\n"
	}
	program += shellFunction(t, "read_state") + shellFunction(t, "load_helm_state") + shellFunction(t, "reuse_state") +
		"reuse_state\necho \"status=$? assets=${HELM_ASSETS_IMAGE} recreate=${REUSE_RECREATE:-} failed=${REUSE_FAILED_CHECK:-}\"\n"
	cmd := exec.CommandContext(t.Context(), "bash", "-c", program)
	cmd.Env = []string{"PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH"), "STUB_LOG=" + filepath.Join(dir, "log"), "STUB_DIR=" + dir}
	out, err := cmd.CombinedOutput()
	require.NoErrorf(t, err, "output: %s", out)
	return string(out)
}

// TestReuseStateComparesWhatARunComputed asserts that reuse_state compares the
// assets image in the state file with the value the run computed, and that a
// run which computed nothing reads it from the state file.
func TestReuseStateComparesWhatARunComputed(t *testing.T) {
	t.Parallel()
	const mismatch = "==> kept pair has a different assets image; recreating"
	base := func() map[string]any {
		return map[string]any{
			"containerId": "oracle-id", "oracleImage": "oracle", "boot": "helm", "chart": "chart",
			"localK3sImage": "node-k3s", "assetsImage": "computed@sha256:aa",
			"certManager": map[string]any{"manifest": "manifest", "images": []string{}},
		}
	}
	t.Run("a run that computed another assets image than the state file's", func(t *testing.T) {
		t.Parallel()
		state := base()
		state["assetsImage"] = "other@sha256:bb"
		out := reuseProgram(t, state, true)
		assert.Contains(t, out, mismatch)
		assert.Contains(t, out, "status=1")
		assert.Contains(t, out, "recreate=a different assets image failed=\n")
	})
	t.Run("a run whose values equal the state file's goes on to the next check", func(t *testing.T) {
		t.Parallel()
		out := reuseProgram(t, base(), true)
		assert.NotContains(t, out, mismatch)
		assert.Contains(t, out, "recreate= failed=bind-address\n", "the stub reports no bind address, which is the next check; it stops the run and recreates nothing")
		assert.NotContains(t, out, "recreating")
	})
	t.Run("a run that computed nothing reads the values from the state file", func(t *testing.T) {
		t.Parallel()
		state := base()
		state["assetsImage"] = "recorded@sha256:cc"
		out := reuseProgram(t, state, false)
		assert.NotContains(t, out, mismatch)
		assert.Contains(t, out, "assets=recorded@sha256:cc recreate=")
	})
}

// TestFetchPinnedChecksCertificates asserts that the download functions of the
// helm boot never turn off certificate checks: no -k, -sk or --insecure.
func TestFetchPinnedChecksCertificates(t *testing.T) {
	insecure := curlInsecure
	assert.False(t, insecure.MatchString(shellFunction(t, "fetch_pinned")))
	assert.False(t, insecure.MatchString(shellFunction(t, "resolve_upcoming_chart")))
	for _, bad := range []string{"curl -sk http://x", "curl -k http://x", "curl --insecure http://x", "curl -fsSk http://x"} {
		assert.Truef(t, insecure.MatchString(bad), "%s", bad)
	}
	for _, good := range []string{"curl --fail --location --silent --max-time 60 --output f http://x", "curl --show-error http://x"} {
		assert.Falsef(t, insecure.MatchString(good), "%s", good)
	}
}

// TestHelmBootFailures asserts the failures of the boot after the lock:
// a node container that stopped or that Docker is restarting is reported at
// once with its exit code and log and ends the run with exit 5, a
// cert-manager webhook with no CA bundle or an Issuer CRD that is not
// established stops the run before the secret and the chart, and a chart
// install that creates no deploy/rancher is named as that.
func TestHelmBootFailures(t *testing.T) {
	t.Parallel()
	t.Run("a node container that stopped", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		s.helm.files["not_ready"] = "1"
		s.helm.files["node_state"] = "exited"
		s.slotScript()
		res := s.run()
		require.Equalf(t, 5, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stderr, "error: the node container stopped (exit code 3); its last log lines:")
		assert.Contains(t, res.stderr, "stub node container log line")
		assert.Empty(t, s.stdins(), "nothing is applied to a node container that stopped")
	})
	t.Run("a node container that Docker is restarting", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		s.helm.files["not_ready"] = "1"
		s.helm.files["node_state"] = "restarting"
		s.slotScript()
		res := s.run()
		require.Equalf(t, 5, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stderr, "error: the node container stopped (exit code 3); its last log lines:")
		assert.Contains(t, res.stderr, "stub node container log line")
		assert.Empty(t, s.stdins(), "nothing is applied to a node container that is restarting")
	})
	t.Run("a cert-manager webhook with no CA bundle", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		s.helm.files["ca_bundle"] = ""
		s.slotScript()
		res := s.run()
		require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stderr, "error: the cert-manager webhook configuration still had no CA bundle after 2 minutes")
		assert.Len(t, s.stdins(), 1, "only the cert-manager manifest was applied")
		assert.False(t, hasCall(res.log, "exec -i "+communityName+" kubectl create"))
		assert.False(t, hasCall(res.log, "exec "+communityName+" kubectl wait"), "the CRD is waited for after the CA bundle")
	})
	t.Run("a cert-manager Issuer CRD that is not established", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		s.helm.files["crd_not_established"] = "1"
		s.slotScript()
		res := s.run()
		require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stderr, "error: the cert-manager Issuer CRD was not established within 1 minute")
		assert.Len(t, s.stdins(), 1, "only the cert-manager manifest was applied")
		assert.False(t, hasCall(res.log, "exec -i "+communityName+" kubectl create"), "no secret is created")
		assert.False(t, hasCall(res.log, "exec "+communityName+" kubectl -n cattle-system get deploy"), "no wait for the chart's deployment")
		assert.False(t, hasCall(res.log, "exec "+communityName+" kubectl -n cattle-system rollout"), "no wait for the chart's rollout")
	})
	t.Run("a chart install that creates no deploy/rancher", func(t *testing.T) {
		t.Parallel()
		s := newCommunityHelmScenario(t, helmRowOptions{})
		s.helm.files["deploy_missing"] = "1"
		s.slotScript()
		res := s.run()
		require.Equalf(t, 1, res.code, "stderr: %s", res.stderr)
		assert.Contains(t, res.stderr, "error: the chart install created no deploy/rancher within 10 minutes")
		assert.NotContains(t, res.stderr, "did not roll out")
		assert.False(t, hasCall(res.log, "exec "+communityName+" kubectl -n cattle-system rollout status deploy/rancher"))
	})
}

// TestHelmBootReadsTheAssetsImageForm asserts that a chart whose values name
// assetsImage in a form the script cannot read stops the run before the lock
// instead of booting with the chart's default assets image.
func TestHelmBootReadsTheAssetsImageForm(t *testing.T) {
	t.Parallel()
	s := newCommunityHelmScenario(t, helmRowOptions{assets: "inline"})
	s.slotScript()
	res := s.run()
	stopsBeforeTheLock(t, s, res, "error: the chart's values.yaml names assetsImage in a form this script cannot read")
}
