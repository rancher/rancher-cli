package k3k

import (
	"context"
	"fmt"
	"regexp"
	"strconv"

	"github.com/rancher/rancher-cli/internal/engine"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// hostApps is what the command read of the apps in AppNamespace on the host.
type hostApps struct {
	// listed is true when the list succeeded.
	listed bool
	count  int
	// version is the appVersion of the chart of the app AppName, "" when
	// there is no such app or it has none.
	version string
}

// readHostApps lists the apps in AppNamespace on the host, the
// namespace the Rancher UI counts to decide that k3k is installed. A list
// that fails leaves listed false: the warning and the version gate then do
// nothing.
func readHostApps(ctx context.Context, client engine.ClusterClient) hostApps {
	list, err := client.List(ctx, kindRow("app").GVR, AppNamespace, "")
	if err != nil {
		return hostApps{}
	}
	apps := hostApps{listed: true, count: len(list.Items)}
	for _, item := range list.Items {
		if item.GetName() == AppName {
			apps.version, _, _ = unstructured.NestedString(item.Object, "spec", "chart", "metadata", "appVersion")
		}
	}
	return apps
}

// warning is the preview warning of a host that serves the k3k.io API with no
// app in AppNamespace, "" otherwise. The k3k chart keeps its CRDs
// after an uninstall, which makes the API a weak sign of a running
// controller.
func (a hostApps) warning(cluster string) string {
	if !a.listed || a.count > 0 {
		return ""
	}
	return fmt.Sprintf("cluster %s serves the k3k.io API, but no app is installed in the namespace %s: the k3k chart keeps its CRDs after an uninstall, "+
		"and without the k3k controller the k3k Cluster does not become ready", cluster, AppNamespace)
}

// atLeast reports whether version, a k3k version such as v1.3.0 or
// v1.3.0-rc2, is since or later, read as the Rancher UI reads it: the first
// MAJOR[.MINOR[.PATCH]] in the text, with a missing part 0 and any
// pre-release or build part dropped, which makes v1.3.0-rc2 equal to 1.3.0. A
// version with no such number counts as later: the Rancher UI keeps a field it
// cannot rule out.
func atLeast(version, since string) bool {
	have, ok := coerceVersion(version)
	if !ok {
		return true
	}
	want, _ := coerceVersion(since)
	for i := range have {
		if have[i] != want[i] {
			return have[i] > want[i]
		}
	}
	return true
}

// versionNumber is the first MAJOR[.MINOR[.PATCH]] in a text.
var versionNumber = regexp.MustCompile(`(\d+)(?:\.(\d+))?(?:\.(\d+))?`)

// coerceVersion reads the first MAJOR[.MINOR[.PATCH]] in v, a missing part
// read as 0; it reports false when v has no digit.
func coerceVersion(v string) ([3]int, bool) {
	var out [3]int
	m := versionNumber.FindStringSubmatch(v)
	if m == nil {
		return out, false
	}
	for i, p := range m[1:] {
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			return out, false
		}
		out[i] = n
	}
	return out, true
}
