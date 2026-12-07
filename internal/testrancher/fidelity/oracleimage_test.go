package fidelity

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parseScriptImagePin extracts a NAME="..." assignment from scripts/e2e-fidelity.
// Anchoring on line start and tolerating surrounding whitespace around "="
// keeps the match from drifting onto the prose comments above the two image
// pins, while still catching a reformatted literal.
func parseScriptImagePin(t *testing.T, script, name string) string {
	t.Helper()
	re := regexp.MustCompile(fmt.Sprintf(`(?m)^\s*%s\s*=\s*"([^"]*)"\s*$`, regexp.QuoteMeta(name)))
	m := re.FindStringSubmatch(script)
	require.NotEmptyf(t, m, "scripts/e2e-fidelity: no %s=\"...\" assignment found - the pin literal moved or was removed", name)
	return m[1]
}

// lastV215CommunityImage is the community image the goldens of the probes
// with a MaxMinor of 2.15 were last recorded on.
const lastV215CommunityImage = "rancher/rancher:v2.15.3@sha256:3f3a50c6e49c1cf5b4673bef236e0f260f36055de4d073438e38c441dc97aa9b"

// oracleImageExemptions are the goldens that keep an older oracleImage than
// ORACLE_IMAGE: each probe's MaxMinor is older than the minor of the pin's
// tag; a record on the pinned server skips the probe and leaves its golden
// as it was. image is the oracleImage the golden must have.
var oracleImageExemptions = []struct {
	probe, image, reason string
}{
	{"authproviders/external-providers-enabled", lastV215CommunityImage,
		"a fresh Rancher 2.16 server creates only the local auth config; the probe finds no external auth config to enable"},
	{"catalog/install-uninstall-local", lastV215CommunityImage,
		"the harvester-rbac chart the probe installs declares Rancher versions up to 2.15"},
	{"catalog/failing-install-downstream", lastV215CommunityImage,
		"the harvester-rbac chart the probe installs declares Rancher versions up to 2.15"},
}

// minorOfTag returns the major and minor numbers of an image tag of the form
// v<major>.<minor>.<patch>.
func minorOfTag(t *testing.T, tag string) (int, int) {
	t.Helper()
	m := regexp.MustCompile(`^v(\d+)\.(\d+)\.`).FindStringSubmatch(tag)
	require.NotNilf(t, m, "the tag %s does not start with v<major>.<minor>.", tag)
	major, err := strconv.Atoi(m[1])
	require.NoError(t, err)
	minor, err := strconv.Atoi(m[2])
	require.NoError(t, err)
	return major, minor
}

// TestOracleImagePinsMatchGoldens asserts scripts/e2e-fidelity's community
// ORACLE_IMAGE pin equals the oracleImage recorded in every golden that
// carries one, and that PRIME_ORACLE_IMAGE stays distinct from it and
// pointed at the Prime registry. A community pin bump with no matching
// golden re-record fails this test instead of shipping silently on a PR.
// The goldens of oracleImageExemptions are the exception: each exempt
// probe exists, has a MaxMinor older than the minor of ORACLE_IMAGE's tag,
// and its golden has the row's image.
func TestOracleImagePinsMatchGoldens(t *testing.T) {
	scriptPath := filepath.Join("..", "..", "..", "scripts", "e2e-fidelity")
	raw, err := os.ReadFile(scriptPath)
	require.NoError(t, err)
	script := string(raw)

	oracleImage := parseScriptImagePin(t, script, "ORACLE_IMAGE")
	primeImage := parseScriptImagePin(t, script, "PRIME_ORACLE_IMAGE")

	assert.NotEqual(t, oracleImage, primeImage, "PRIME_ORACLE_IMAGE must differ from ORACLE_IMAGE")
	assert.True(t, strings.HasPrefix(primeImage, "registry.rancher.com/"),
		"PRIME_ORACLE_IMAGE %q must come from registry.rancher.com - no goldens exist yet to pin it against, so this is the whole check", primeImage)
	// The downstream the oracle imports is a second reviewed pin: the
	// access-downstream goldens hold for this k3s image only.
	k3sImage := parseScriptImagePin(t, script, "K3S_IMAGE")
	assert.True(t, strings.HasPrefix(k3sImage, "rancher/k3s:"), "K3S_IMAGE %q must be a rancher/k3s tag", k3sImage)
	assert.Contains(t, k3sImage, "@sha256:", "K3S_IMAGE %q must be digest-pinned like ORACLE_IMAGE", k3sImage)

	pinMajor, pinMinor := minorOfTag(t, imageTag(oracleImage))
	exempt := map[string]string{}
	for _, row := range oracleImageExemptions {
		require.NotEmpty(t, row.reason, row.probe)
		i := slices.IndexFunc(All(), func(p Probe) bool { return p.Name == row.probe })
		if !assert.GreaterOrEqualf(t, i, 0, "the exempt probe %s is not in All()", row.probe) {
			continue
		}
		p := All()[i]
		if !assert.NotEmptyf(t, p.MaxMinor, "the exempt probe %s has no MaxMinor; its golden must be recorded on %s", row.probe, oracleImage) {
			continue
		}
		major, minor := minorOfTag(t, "v"+p.MaxMinor+".0")
		assert.Truef(t, major < pinMajor || major == pinMajor && minor < pinMinor,
			"the exempt probe %s has MaxMinor %s, which is not older than the minor of %s; its golden must be recorded on the pin", row.probe, p.MaxMinor, oracleImage)
		dir := filepath.Join("testdata", "oracle")
		if p.Downstream {
			dir = filepath.Join("testdata", "downstream")
		}
		path := GoldenPath(dir, p.Name)
		g, loadErr := LoadGolden(path)
		if assert.NoError(t, loadErr, path) {
			assert.Equalf(t, row.image, g.OracleImage, "%s: the exempt golden must have the image it was last recorded on", path)
		}
		exempt[filepath.Clean(path)] = row.probe
	}

	checked := 0
	err = filepath.WalkDir("testdata", func(path string, d fs.DirEntry, err error) error {
		require.NoError(t, err)
		if d.IsDir() {
			return nil
		}
		if !strings.HasSuffix(path, ".json") {
			return nil
		}
		g, loadErr := LoadGolden(path)
		require.NoError(t, loadErr, path)
		if g.OracleImage == "" {
			// Goldens recorded against a synthetic target (e.g. the facade)
			// carry no oracle provenance.
			return nil
		}
		if _, ok := exempt[filepath.Clean(path)]; ok {
			return nil
		}
		checked++
		assert.Equal(t, oracleImage, g.OracleImage, "%s: oracleImage does not match scripts/e2e-fidelity's ORACLE_IMAGE pin", path)
		return nil
	})
	require.NoError(t, err)
	require.NotZero(t, checked, "no golden under testdata carried a non-empty oracleImage - the walk or the field name drifted")
}
