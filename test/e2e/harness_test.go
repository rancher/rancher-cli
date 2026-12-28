//go:build e2e

package e2e

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/envtestlog"
	"github.com/rancher/rancher-cli/internal/testfs"
	"github.com/rancher/rancher-cli/internal/testrancher"
	"github.com/rancher/rancher-cli/internal/testtransport"
	"github.com/rancher/rancher-cli/internal/token"
	"github.com/rancher/rancher-cli/internal/token/signintest"
	"github.com/rogpeppe/go-internal/testscript"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sync/errgroup"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

var (
	binPath    string
	shimURL    string
	shimClient *http.Client // trusts the shim's cert; use for Go-side HTTP calls to shimURL
	dynCli     dynamic.Interface
	// proxy rewrites into the envtest apiserver; built once in TestMain
	// (concurrency-safe) and shared by the global router AND every
	// per-script router newRouter builds - only the bearer check varies per
	// instance, never the transport.
	proxy *httputil.ReverseProxy
)

// testToken must satisfy BOTH the shim bearer check AND auth login's
// id:secret format (the auth-login scenario stores and replays it).
const testToken = "e2e:secret"

// firstRunLimit bounds the fake helper's first run, so a hung helper fails
// the package with a message.
const firstRunLimit = 5 * time.Minute

// legacyScripts marks per-script facade instances that must run in legacy
// mode (the ext.cattle.io create route 404s), keyed by txtar base name
// (matched against the testscript WorkDir, "script-<name>").
var legacyScripts = map[string]bool{
	"get-token-legacy": true,
}

// scriptOptions adjusts a script's own facade options before the facade is
// built, keyed the way legacyScripts is.
var scriptOptions = map[string]func(*testrancher.Options){
	"login-recovery": func(o *testrancher.Options) { o.DropDerivedCreateResponseOnce = true },
	// A second local user, whose login over e2e-user's leaves a token of
	// another owner on the entry.
	"exec-token-reuse": func(o *testrancher.Options) {
		o.Users = []testrancher.User{{Name: "e2e-user", Password: "e2e-pass", UserID: "user-e2e"}, {Name: "e2e-other", Password: "pw-other", UserID: "user-other"}}
	},
	"auth-login-providers": func(o *testrancher.Options) { o.ExtraProviders = []string{"githubProvider"} },
	// A SAML sign-in with no terminal is refused before it starts; the
	// provider is listed so that the refusal shows its auth config. A call that
	// starts the sign-in anyway prints its link and polls the authtokens
	// collection, and the facade responds to the first poll with a server error. A
	// missing refusal then ends the call in about ten seconds, and the check
	// finds the request for the sign-in token.
	"get-token-saml-no-terminal": func(o *testrancher.Options) {
		o.ExtraProviders = []string{"oktaProvider"}
		signInRequests = &requestLog{}
		o.RequestHook = signInRequests.add
		o.Fallthrough = authTokenPollFails(o.Fallthrough)
	},
	// A kubeconfig sign-in creates a v3 token, and a standard user's proxy
	// delete of a v3 token answers 403, as Rancher's does.
	"delete-token-v3": func(o *testrancher.Options) {
		o.V3DeleteForbiddenForNonAdmin = true
	},
	// One cluster per page, so the collection reader follows steve's
	// continue token and validates the count across pages.
	"access-clusters": func(o *testrancher.Options) { o.ClustersPageSize = 1 },
	"access-projects": func(o *testrancher.Options) { o.ClustersPageSize = 1 },
	// The scenario creates the management Clusters it inspects.
	"inspect-cluster": func(o *testrancher.Options) { o.ClusterVisibility = withStoredClusters(o.ClusterVisibility) },
	// The scenario seeds the imported clusters its Cluster Owner updates
	// through Norman, and one of them changes between the preview and the
	// request of one run.
	"cluster-imported-owner-norman": func(o *testrancher.Options) {
		o.ClusterVisibility = withStoredClusters(o.ClusterVisibility)
		o.RequestHook = changeClusterOnSecondRead(o.RequestHook, "c-m-race1")
	},
	// The direct-endpoint clusters the scenario asks kubeconfig for by name.
	"kubeconfig": func(o *testrancher.Options) { o.ClusterVisibility = withDirectEndpointClusters(o.ClusterVisibility) },
	// The server's version and install id, answered before the router and
	// with the bearer of each install id request kept for the check.
	"exec-plugin-facts": func(o *testrancher.Options) {
		execPluginFacts = &factsAnswers{}
		o.Fallthrough = execPluginFacts.wrap(o.Fallthrough)
	},
	// The bearer of every request, kept for the check that no call naming
	// neither an entry nor a user sent a login stored with `auth login`.
	"get-token-two-logins": func(o *testrancher.Options) {
		storedLoginRequests = &requestLog{}
		o.RequestHook = storedLoginRequests.add
	},
	// The role template collection of steve, which the envtest apiserver and
	// the facade do not serve: the completion of a role reads it.
	"completion": func(o *testrancher.Options) { o.Fallthrough = roleTemplateRoutes(o.Fallthrough) },
	// The index link of a ClusterRepo, which the envtest apiserver does not
	// serve.
	"charts": func(o *testrancher.Options) { o.Fallthrough = chartIndexRoute(o.Fallthrough) },
	// The version document, responding that the server is not Rancher Prime.
	"extension-add-repository": func(o *testrancher.Options) { o.Fallthrough = rancherVersionRoute(o.Fallthrough, "false") },
	"create-virtual-cluster":   func(o *testrancher.Options) { o.Fallthrough = rancherVersionRoute(o.Fallthrough, "false") },
	"delete-virtual-cluster":   func(o *testrancher.Options) { o.Fallthrough = rancherVersionRoute(o.Fallthrough, "false") },
	// The extension list reads the ClusterRepo collection of steve, the index of
	// a ClusterRepo and the local management Cluster, which the envtest
	// apiserver and the facade do not serve.
	"extension-list": func(o *testrancher.Options) {
		o.ClusterObject = extensionLocalCluster(o.ClusterObject)
		o.Fallthrough = rancherVersionRoute(extensionRepoRoutes(chartIndexRoute(o.Fallthrough), "extension-list-repo"), "false")
	},
	// The extension install reads what the list reads, the Settings and the
	// info link of the chart, and sends the install action to the local
	// cluster, whose Operation is complete at once: the App is created as
	// deployed. Every action body is kept for the script's check.
	"extension-install": func(o *testrancher.Options) {
		extensionActions = &appActionLog{outcome: appDeployed}
		o.ClusterObject = extensionLocalCluster(o.ClusterObject)
		o.Fallthrough = rancherVersionRoute(extensionRepoRoutes(appActionRoutes(extensionActions, chartIndexRoute(appSettingRoutes(o.Fallthrough))), "extension-install-repo"), "false")
	},
	// The extension upgrade reads the same, and the script installs the
	// extension first, so the App it upgrades is the one Rancher recorded.
	"extension-upgrade": func(o *testrancher.Options) {
		extensionUpgradeActions = &appActionLog{outcome: appDeployed}
		o.ClusterObject = extensionLocalCluster(o.ClusterObject)
		o.Fallthrough = rancherVersionRoute(extensionRepoRoutes(appActionRoutes(extensionUpgradeActions, chartIndexRoute(appSettingRoutes(o.Fallthrough))), "extension-upgrade-repo"), "false")
	},
	// The extension uninstall reads the same, and the script installs the
	// extension first, so the App it uninstalls is the one Rancher recorded.
	"extension-uninstall": func(o *testrancher.Options) {
		extensionUninstallActions = &appActionLog{outcome: appDeployed}
		o.ClusterObject = extensionLocalCluster(o.ClusterObject)
		o.Fallthrough = rancherVersionRoute(extensionRepoRoutes(appActionRoutes(extensionUninstallActions, chartIndexRoute(appSettingRoutes(o.Fallthrough))), "extension-uninstall-repo"), "false")
	},
	// The index and info links of a ClusterRepo, the install and uninstall
	// actions and the Settings app install reads, none of which the envtest
	// apiserver serves; every action body is kept for the script's check.
	"app-install": func(o *testrancher.Options) {
		appActions = &appActionLog{}
		o.Fallthrough = appActionRoutes(appActions, chartIndexRoute(appSettingRoutes(o.Fallthrough)))
	},
	// The same routes, with the actions complete at once: the Operation is
	// created done and an install creates its App as deployed (appoutcome
	// changes that to failed), an uninstall deletes the App.
	"app-wait": func(o *testrancher.Options) {
		appWaitActions = &appActionLog{outcome: appDeployed}
		o.Fallthrough = appActionRoutes(appWaitActions, chartIndexRoute(appSettingRoutes(o.Fallthrough)))
	},
	// The same routes, with the actions complete at once, and the release
	// Secrets an upgrade reads: an upgrade writes the App at the next
	// revision with the request id, and the Secret of that revision with
	// the values it sent.
	"app-upgrade": func(o *testrancher.Options) {
		appUpgradeActions = &appActionLog{outcome: appDeployed}
		appUpgradeActions.putSecret("app-upgrade-ns", "upgrade-rel", 3, appDeployed, map[string]any{
			"replicaCount": 3, "image": map[string]any{"tag": "topsecret-tag"},
		})
		appUpgradeActions.denySecret("app-upgrade-ns", appReleaseSecretName("upgrade-denied", 1))
		o.Fallthrough = appActionRoutes(appUpgradeActions, chartIndexRoute(appSettingRoutes(o.Fallthrough)))
	},
}

// chartIndexes are the Helm repository indexes the charts scenario's Rancher
// serves, by ClusterRepo name, each chart's versions newest first as Rancher
// serves them. A ClusterRepo with no entry here has an index with no chart.
// The shape is the one Rancher writes: a repo.IndexFile as JSON, each
// version carrying the chart metadata fields flat beside digest and urls
// (rancher pkg/api/steve/catalog/content.go serveIndex).
var chartIndexes = map[string]string{
	"charts-main": `{"apiVersion":"v1","generated":"2026-01-02T03:04:05Z","entries":{
	  "charts-app":[
	    {"name":"charts-app","version":"3.0.0-rc.1","appVersion":"30","description":"candidate","digest":"d4","urls":["charts-app-3.0.0-rc.1.tgz"]},
	    {"name":"charts-app","version":"2.1.0","appVersion":"21","description":"retired build","deprecated":true,"digest":"d7","urls":["charts-app-2.1.0.tgz"]},
	    {"name":"charts-app","version":"2.0.0","appVersion":"20","description":"the app","digest":"d2","urls":["charts-app-2.0.0.tgz"]},
	    {"name":"charts-app","version":"1.10.0","appVersion":"10","description":"older","digest":"d3","urls":["charts-app-1.10.0.tgz"]},
	    {"name":"charts-app","version":"1.9.0","appVersion":"9","description":"older","digest":"d1","urls":["charts-app-1.9.0.tgz"]}],
	  "charts-hidden":[
	    {"name":"charts-hidden","version":"0.1.0","description":"not for the UI","annotations":{"catalog.cattle.io/hidden":"true"},"digest":"d5","urls":["charts-hidden-0.1.0.tgz"]}],
	  "charts-old":[
	    {"name":"charts-old","version":"1.0.0","description":"no longer maintained","annotations":{"catalog.cattle.io/deprecated":"true"},"digest":"d8","urls":["charts-old-1.0.0.tgz"]}]}}`,
	"charts-second": `{"apiVersion":"v1","entries":{
	  "second-app":[{"name":"second-app","version":"0.1.0","description":"second","digest":"d6","urls":["second-app-0.1.0.tgz"]}]}}`,
	"app-install-repo": `{"apiVersion":"v1","generated":"2026-01-02T03:04:05Z","entries":{
	  "app-install-chart":[
	    {"name":"app-install-chart","version":"1.2.0","appVersion":"12","description":"the chart","digest":"a2","urls":["app-install-chart-1.2.0.tgz"]},
	    {"name":"app-install-chart","version":"1.1.0","appVersion":"11","description":"older","digest":"a1","urls":["app-install-chart-1.1.0.tgz"]}],
	  "app-registry-chart":[
	    {"name":"app-registry-chart","version":"1.0.0","appVersion":"10","description":"declares the registry values","digest":"a3","urls":["app-registry-chart-1.0.0.tgz"]}]}}`,
	"app-upgrade-repo": `{"apiVersion":"v1","generated":"2026-01-02T03:04:05Z","entries":{
	  "app-upgrade-chart":[
	    {"name":"app-upgrade-chart","version":"1.2.0","appVersion":"12","description":"the chart","digest":"u2","urls":["app-upgrade-chart-1.2.0.tgz"]},
	    {"name":"app-upgrade-chart","version":"1.1.0","appVersion":"11","description":"older","digest":"u1","urls":["app-upgrade-chart-1.1.0.tgz"]}]}}`,
	"extension-install-repo": `{"apiVersion":"v1","entries":{
	  "ext-install-chart":[
	    {"name":"ext-install-chart","version":"1.2.0","appVersion":"12","description":"the extension","digest":"x2","urls":["ext-install-chart-1.2.0.tgz"],"annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 9.0.0"}},
	    {"name":"ext-install-chart","version":"1.1.0","appVersion":"11","description":"the extension","digest":"x1","urls":["ext-install-chart-1.1.0.tgz"],"annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 3.0.0"}},
	    {"name":"ext-install-chart","version":"1.0.0","appVersion":"10","description":"older","digest":"x0","urls":["ext-install-chart-1.0.0.tgz"],"annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 3.0.0"}}]}}`,
	"extension-upgrade-repo": `{"apiVersion":"v1","entries":{
	  "ext-upgrade-chart":[
	    {"name":"ext-upgrade-chart","version":"1.2.0","appVersion":"12","description":"the extension","digest":"u2","urls":["ext-upgrade-chart-1.2.0.tgz"],"annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 9.0.0"}},
	    {"name":"ext-upgrade-chart","version":"1.1.0","appVersion":"11","description":"the extension","digest":"u1","urls":["ext-upgrade-chart-1.1.0.tgz"],"annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 3.0.0"}},
	    {"name":"ext-upgrade-chart","version":"1.0.0","appVersion":"10","description":"older","digest":"u0","urls":["ext-upgrade-chart-1.0.0.tgz"],"annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 3.0.0"}}]}}`,
	"extension-uninstall-repo": `{"apiVersion":"v1","entries":{
	  "ext-uninstall-chart":[
	    {"name":"ext-uninstall-chart","version":"1.1.0","appVersion":"11","description":"the extension","digest":"w1","urls":["ext-uninstall-chart-1.1.0.tgz"],"annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 3.0.0"}}]}}`,
	"extension-list-repo": `{"apiVersion":"v1","entries":{
	  "ext-installed":[
	    {"name":"ext-installed","version":"2.0.0","appVersion":"2.0.0","description":"installed","annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 3.0.0"}},
	    {"name":"ext-installed","version":"1.0.0","appVersion":"1.0.0","description":"installed","annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 3.0.0"}}],
	  "ext-available":[
	    {"name":"ext-available","version":"1.0.0","appVersion":"1.0.0","description":"available","annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 3.0.0"}}],
	  "ext-needs-prime":[
	    {"name":"ext-needs-prime","version":"1.0.0","appVersion":"1.0.0","description":"prime","annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/ui-extensions-version":">= 3.0.0","catalog.cattle.io/prime-only":"true"}}],
	  "ext-hidden":[
	    {"name":"ext-hidden","version":"1.0.0","description":"hidden","annotations":{"catalog.cattle.io/ui-component":"plugins","catalog.cattle.io/hidden":"true","catalog.cattle.io/ui-extensions-version":">= 3.0.0"}}],
	  "plain-chart":[
	    {"name":"plain-chart","version":"1.0.0","description":"not an extension"}]}}`,
	"app-wait-repo": `{"apiVersion":"v1","generated":"2026-01-02T03:04:05Z","entries":{
	  "app-install-chart":[
	    {"name":"app-install-chart","version":"1.1.0","appVersion":"11","description":"the chart","digest":"a1","urls":["app-install-chart-1.1.0.tgz"]}]}}`,
}

// extensionLocalCluster responds to the local management Cluster with the
// Kubernetes version the extension list reads, and every other cluster as next
// does.
func extensionLocalCluster(next func(string) (map[string]any, bool)) func(string) (map[string]any, bool) {
	return func(id string) (map[string]any, bool) {
		if id != "local" {
			if next == nil {
				return nil, false
			}
			return next(id)
		}
		return map[string]any{
			"metadata": map[string]any{"name": "local"},
			"spec":     map[string]any{"displayName": "local"},
			"status":   map[string]any{"info": map[string]any{"kubernetesVersion": "v1.36.5+k3s1"}},
		}, true
	}
}

// extensionRepoRoutes responds to GET /v1/catalog.cattle.io.clusterrepos with the
// steve collection of the one ClusterRepo of a scenario, named repo, in the
// state active, and passes every other request on.
func extensionRepoRoutes(next http.Handler, repo string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/catalog.cattle.io.clusterrepos" || r.Method != http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+testToken) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"metadata":{"name":"` + repo + `","state":{"name":"active"}},"spec":{}}],"count":1,"revision":"1"}`))
	})
}

// roleTemplateRoutes responds to GET /v1/management.cattle.io.roletemplates
// with the steve collection of the RoleTemplates that seedRoleObjects creates,
// each with its context, and passes every other request on.
func roleTemplateRoutes(next http.Handler) http.Handler {
	rtGVR := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "roletemplates"}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/management.cattle.io.roletemplates" || r.Method != http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+testToken) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		list, err := dynCli.Resource(rtGVR).List(r.Context(), metav1.ListOptions{})
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data := make([]any, 0, len(list.Items))
		for _, item := range list.Items {
			obj := item.DeepCopy().Object
			obj["id"] = item.GetName()
			obj["type"] = "management.cattle.io.roletemplate"
			data = append(data, obj)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"type": "collection", "data": data, "count": len(data), "revision": "1"})
	})
}

// rancherVersionRoute responds to GET /rancherversion with the given RancherPrime
// text and passes every other request on.
func rancherVersionRoute(next http.Handler, prime string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rancherversion" {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Version":"v2.15.3","GitCommit":"abc","RancherPrime":"` + prime + `"}`))
	})
}

// authTokenPollFails responds to every request for the authtokens collection,
// which a browser sign-in polls for its token, with a server error, and
// passes every other request on.
func authTokenPollFails(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1-public/authtokens/") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"type":"error","status":"500","message":"the sign-in token is not served in this scenario"}`))
	})
}

// normanTokenRoute answers GET /v3/tokens/e2e for the harness bearer with the
// token as Rancher's Norman token API sends it: the bearer is that token and it is
// not derived, so current is true. Any other bearer on that path gets the 401
// of Rancher's authentication filter. Every other request passes on.
func normanTokenRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v3/tokens/e2e" {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"type":"error","status":"401","message":"Unauthorized 401: must authenticate"}`))
			return
		}
		_, _ = w.Write([]byte(`{"type":"token","id":"e2e","name":"e2e","authProvider":"local","isDerived":false,"current":true,"expiresAt":"","userId":"u-session"}`))
	})
}

// chartIndexRoute answers GET
// <cluster>/v1/catalog.cattle.io.clusterrepos/<name> with link=index on the
// local cluster and on c-test, from the index the test holds for the name. The
// commands that take --repo read the ClusterRepo from the apiserver first and
// refuse a missing or disabled one, so only an enabled ClusterRepo reaches this
// route.
func chartIndexRoute(next http.Handler) http.Handler {
	const typePath = "/v1/catalog.cattle.io.clusterrepos/"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/k8s/clusters/c-test")
		name, ok := strings.CutPrefix(path, typePath)
		if !ok || r.Method != http.MethodGet || r.URL.Query().Get("link") != "index" {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+testToken) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		body, ok := chartIndexes[name]
		if !ok {
			body = `{"apiVersion":"v1","entries":{}}`
		}
		_, _ = w.Write([]byte(body))
	})
}

// appActions keeps the bodies of the actions the app-install scenario's
// Rancher accepted, for the scenario's check.
var appActions *appActionLog

// appWaitActions is the log of the app-wait scenario's Rancher, apart from
// appActions so that the two scenarios run side by side.
var appWaitActions *appActionLog

// appUpgradeActions is the log of the app-upgrade scenario's Rancher.
var appUpgradeActions *appActionLog

// extensionActions is the log of the extension scenarios' Rancher.
var extensionActions *appActionLog

// extensionUpgradeActions is the log of the extension-upgrade scenario's
// Rancher.
var extensionUpgradeActions *appActionLog

// extensionUninstallActions is the log of the extension-uninstall scenario's
// Rancher.
var extensionUninstallActions *appActionLog

// appActionEntry is one accepted action: the action name, the request path,
// the fieldManager query value and the JSON body as sent.
type appActionEntry struct {
	Action       string          `json:"action"`
	Path         string          `json:"path"`
	FieldManager string          `json:"fieldManager"`
	Body         json.RawMessage `json:"body"`
}

// The outcomes of an install the app-wait scenario's Rancher completes with:
// the App is created at the Helm status of the same name.
const (
	appDeployed = "deployed"
	appFailed   = "failed"
)

type appActionLog struct {
	mu      sync.Mutex
	entries []appActionEntry
	// outcome is empty when an action only creates its Operation, as for a
	// Rancher whose Helm run has not ended; otherwise appDeployed or appFailed.
	outcome string
	// secrets are the release Secrets of the app-upgrade scenario's Rancher,
	// by "<namespace>/<name>".
	secrets map[string]appReleaseSecret
}

// appReleaseSecret is the Secret Helm keeps one revision of a release in: the
// decoded release steve returns for it with includeHelmData=true, or a
// refusal of the read.
type appReleaseSecret struct {
	release  string
	revision int64
	status   string
	config   map[string]any
	denied   bool
}

// appReleaseSecretName is the name of the Secret Helm keeps revision n of a
// release in.
func appReleaseSecretName(release string, revision int64) string {
	return fmt.Sprintf("sh.helm.release.v1.%s.v%d", release, revision)
}

// putSecret stores the Secret of a revision of a release.
func (l *appActionLog) putSecret(ns, release string, revision int64, status string, config map[string]any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.secrets == nil {
		l.secrets = map[string]appReleaseSecret{}
	}
	l.secrets[ns+"/"+appReleaseSecretName(release, revision)] = appReleaseSecret{release: release, revision: revision, status: status, config: config}
}

// denySecret makes the read of a Secret answer 403.
func (l *appActionLog) denySecret(ns, name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.secrets == nil {
		l.secrets = map[string]appReleaseSecret{}
	}
	l.secrets[ns+"/"+name] = appReleaseSecret{denied: true}
}

// secret returns the Secret stored at "<namespace>/<name>".
func (l *appActionLog) secret(key string) (appReleaseSecret, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	sec, ok := l.secrets[key]
	return sec, ok
}

func (l *appActionLog) completion() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.outcome
}

func (l *appActionLog) setOutcome(outcome string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.outcome = outcome
}

func (l *appActionLog) add(e appActionEntry) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.entries = append(l.entries, e)
}

func (l *appActionLog) json() ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return json.Marshal(append([]appActionEntry{}, l.entries...))
}

// cmdAppActions writes every action the app-install scenario's Rancher
// accepted so far, in order, as a JSON array to a file: appactions <file>.
func cmdAppActions(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 || appActions == nil {
		ts.Fatalf("usage: appactions <file> (in the app-install scenario)")
	}
	writeAppActions(ts, "appactions", appActions, args[0])
}

// cmdExtensionActions is cmdAppActions for the extension scenarios' Rancher:
// extensionactions <file>.
func cmdExtensionActions(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 || extensionActions == nil {
		ts.Fatalf("usage: extensionactions <file> (in an extension scenario)")
	}
	writeAppActions(ts, "extensionactions", extensionActions, args[0])
}

// cmdExtensionUpgradeActions is cmdAppActions for the extension-upgrade
// scenario's Rancher: extensionupgradeactions <file>.
func cmdExtensionUpgradeActions(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 || extensionUpgradeActions == nil {
		ts.Fatalf("usage: extensionupgradeactions <file> (in the extension-upgrade scenario)")
	}
	writeAppActions(ts, "extensionupgradeactions", extensionUpgradeActions, args[0])
}

// cmdExtensionUninstallActions is cmdAppActions for the extension-uninstall
// scenario's Rancher: extensionuninstallactions <file>.
func cmdExtensionUninstallActions(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 || extensionUninstallActions == nil {
		ts.Fatalf("usage: extensionuninstallactions <file> (in the extension-uninstall scenario)")
	}
	writeAppActions(ts, "extensionuninstallactions", extensionUninstallActions, args[0])
}

// cmdAppUpgradeActions is cmdAppActions for the app-upgrade scenario's
// Rancher: appupgradeactions <file>.
func cmdAppUpgradeActions(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 || appUpgradeActions == nil {
		ts.Fatalf("usage: appupgradeactions <file> (in the app-upgrade scenario)")
	}
	writeAppActions(ts, "appupgradeactions", appUpgradeActions, args[0])
}

func writeAppActions(ts *testscript.TestScript, name string, log *appActionLog, file string) {
	b, err := log.json()
	if err != nil {
		ts.Fatalf("%s: %v", name, err)
	}
	if err := os.WriteFile(ts.MkAbs(file), b, 0o644); err != nil {
		ts.Fatalf("%s: write %s: %v", name, file, err)
	}
}

// cmdAppOutcome sets how the next installs of the app-wait scenario's Rancher
// end: appoutcome deployed|failed.
func cmdAppOutcome(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 || (args[0] != appDeployed && args[0] != appFailed) || appWaitActions == nil {
		ts.Fatalf("usage: appoutcome deployed|failed (in the app-wait scenario)")
	}
	appWaitActions.setOutcome(args[0])
}

// appInfos are the answers of a ClusterRepo's info link by "<chart>/<version>":
// the keys of Rancher's ChartInfo with the files of the chart that matter
// here, values.yaml as values and Chart.yaml as chart (rancher
// pkg/catalogv2/helm/info.go InfoFromTarball, :25-84; the type is
// pkg/api/steve/catalog/types/rest.go:52-58).
var appInfos = map[string]string{
	"app-install-chart/1.2.0":   `{"values":{"replicaCount":1,"image":{"tag":"stable"}},"chart":{"apiVersion":"v2","name":"app-install-chart","version":"1.2.0"}}`,
	"app-install-chart/1.1.0":   `{"values":{"replicaCount":1,"image":{"tag":"stable"}},"chart":{"apiVersion":"v2","name":"app-install-chart","version":"1.1.0"}}`,
	"app-upgrade-chart/1.2.0":   `{"values":{"replicaCount":1,"image":{"tag":"stable"}},"chart":{"apiVersion":"v2","name":"app-upgrade-chart","version":"1.2.0"}}`,
	"app-upgrade-chart/1.1.0":   `{"values":{"replicaCount":1,"image":{"tag":"stable"}},"chart":{"apiVersion":"v2","name":"app-upgrade-chart","version":"1.1.0"}}`,
	"ext-install-chart/1.1.0":   `{"values":{"replicaCount":1,"image":{"repository":"rancher/ext-install-chart","tag":"stable"}},"chart":{"apiVersion":"v2","name":"ext-install-chart","version":"1.1.0"}}`,
	"ext-upgrade-chart/1.1.0":   `{"values":{"replicaCount":1,"image":{"repository":"other/ext-upgrade-chart","tag":"stable"}},"chart":{"apiVersion":"v2","name":"ext-upgrade-chart","version":"1.1.0"}}`,
	"ext-upgrade-chart/1.0.0":   `{"values":{"replicaCount":1,"image":{"repository":"other/ext-upgrade-chart","tag":"stable"}},"chart":{"apiVersion":"v2","name":"ext-upgrade-chart","version":"1.0.0"}}`,
	"ext-uninstall-chart/1.1.0": `{"values":{"replicaCount":1,"image":{"repository":"other/ext-uninstall-chart","tag":"stable"}},"chart":{"apiVersion":"v2","name":"ext-uninstall-chart","version":"1.1.0"}}`,
	appRegistryChart + "/1.0.0": `{"values":{"replicaCount":1,"global":{"systemDefaultRegistry":"","cattle":{"systemDefaultRegistry":""}}},` +
		`"chart":{"apiVersion":"v2","name":"` + appRegistryChart + `","version":"1.0.0"}}`,
}

// appRegistryChart is the chart of app-install-repo whose default values
// declare both global.systemDefaultRegistry and
// global.cattle.systemDefaultRegistry.
const appRegistryChart = "app-registry-chart"

// appSettings are the Settings the app-install scenario's Rancher serves at
// /v1/management.cattle.io.settings/<name>, with the fields app install
// reads: the value and the default. The system-default-registry Setting has
// no value, so the install sends its default.
var appSettings = map[string]string{
	"server-url":              `{"id":"server-url","type":"management.cattle.io.setting","value":"https://rancher.e2e.example.test","default":""}`,
	"system-default-registry": `{"id":"system-default-registry","type":"management.cattle.io.setting","value":"","default":"setting-registry.e2e.example.test"}`,
}

// appSettingRoutes answers GET /v1/management.cattle.io.settings/<name> for
// the names in appSettings; the facade serves no Settings path. Every other
// request goes on.
func appSettingRoutes(next http.Handler) http.Handler {
	const settingsPath = "/v1/management.cattle.io.settings/"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := strings.CutPrefix(r.URL.Path, settingsPath)
		body, known := appSettings[name]
		if !ok || !known || r.Method != http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+testToken) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	})
}

// appActionRoutes responds to, on c-test and on the local cluster at the server
// root, GET
// /v1/catalog.cattle.io.clusterrepos/<name>?link=info, GET
// /v1/secrets/<ns>/<name> for the release Secrets the log holds, and POST
// /v1/catalog.cattle.io.clusterrepos/<name>?action=install,
// /v1/catalog.cattle.io.clusterrepos/<name>?action=upgrade and
// /v1/catalog.cattle.io.apps/<ns>/<name>?action=uninstall. An action keeps
// its body, creates the Operation Rancher creates, and responds with 201 as
// Rancher does. Every other request goes on.
func appActionRoutes(log *appActionLog, next http.Handler) http.Handler {
	const (
		repoPath   = "/v1/catalog.cattle.io.clusterrepos/"
		appPath    = "/v1/catalog.cattle.io.apps/"
		secretPath = "/v1/secrets/"
	)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, ok := strings.CutPrefix(r.URL.Path, "/k8s/clusters/c-test")
		if !ok && strings.HasPrefix(r.URL.Path, "/v1/") {
			// The local cluster is at the server root.
			path, ok = r.URL.Path, true
		}
		q := r.URL.Query()
		var serve func(http.ResponseWriter, *http.Request, string)
		switch {
		case !ok:
		case r.Method == http.MethodGet && q.Get("link") == "info" && strings.HasPrefix(path, repoPath):
			serve = func(w http.ResponseWriter, r *http.Request, name string) { serveAppInfo(w, q, name) }
			path = strings.TrimPrefix(path, repoPath)
		case r.Method == http.MethodPost && q.Get("action") == "install" && strings.HasPrefix(path, repoPath):
			serve = func(w http.ResponseWriter, r *http.Request, name string) { serveAppInstall(w, r, log, name) }
			path = strings.TrimPrefix(path, repoPath)
		case r.Method == http.MethodPost && q.Get("action") == "upgrade" && strings.HasPrefix(path, repoPath):
			serve = func(w http.ResponseWriter, r *http.Request, name string) { serveAppUpgrade(w, r, log, name) }
			path = strings.TrimPrefix(path, repoPath)
		case r.Method == http.MethodGet && strings.HasPrefix(path, secretPath) && log.holdsSecret(strings.TrimPrefix(path, secretPath)):
			serve = func(w http.ResponseWriter, r *http.Request, key string) { serveAppSecret(w, q, log, key) }
			path = strings.TrimPrefix(path, secretPath)
		case r.Method == http.MethodPost && q.Get("action") == "uninstall" && strings.HasPrefix(path, appPath):
			serve = func(w http.ResponseWriter, r *http.Request, name string) { serveAppUninstall(w, r, log, name) }
			path = strings.TrimPrefix(path, appPath)
		}
		if serve == nil {
			next.ServeHTTP(w, r)
			return
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "+testToken) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		serve(w, r, path)
	})
}

// appError writes the error object the apiserver sends: type, status, code and
// message (rancher/apiserver v0.9.10 pkg/handlers/error.go:50-56).
func appError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "status": status, "code": code, "message": message})
}

// appNotFound answers a read of an object by its id that does not exist: 404
// with the code NotFound and the Kubernetes error text, for example
// clusterrepos.catalog.cattle.io "x" not found (rancher/steve v0.9.23
// pkg/stores/proxy/error_wrapper.go:57-64).
func appNotFound(w http.ResponseWriter, what string) {
	appError(w, http.StatusNotFound, "NotFound", what+" not found")
}

// appServerError answers 500 with the code ServerError and the error's text,
// which the apiserver does for every error that is not a validation.ErrorCode
// or an APIError (rancher/apiserver v0.9.10 pkg/handlers/error.go:33-38).
func appServerError(w http.ResponseWriter, message string) {
	appError(w, http.StatusInternalServerError, "ServerError", message)
}

// isAppRepo reports whether a ClusterRepo is one of the app scenarios'
// repositories, whose charts appInfos describes.
func isAppRepo(repo string) bool {
	return repo == "app-install-repo" || repo == "app-wait-repo" || repo == "app-upgrade-repo" || repo == "extension-install-repo" || repo == "extension-upgrade-repo" || repo == "extension-uninstall-repo"
}

// serveAppInfo answers the info link. An empty chartName is the bare
// validation.NotFound, which answers 404 with an empty message (rancher
// v2.15.2 pkg/api/steve/catalog/content.go:82-84; rancher/apiserver v0.9.10
// pkg/handlers/error.go:18-20, :55). The body is the encoded ChartInfo
// (content.go:92-93). A chart the repository lacks answers 500 ServerError
// with Helm's "no chart name found" (helm v4.2.2 pkg/repo/v1/index.go:51,
// :195-199), and a version it lacks "no chart version found for
// <chart>-<version>" (index.go:239); Rancher returns both errors unchanged
// (content.go:87-90, pkg/catalogv2/content/content.go:225-228).
func serveAppInfo(w http.ResponseWriter, q url.Values, repo string) {
	chart, version := q.Get("chartName"), q.Get("version")
	if chart == "" {
		appError(w, http.StatusNotFound, "NotFound", "")
		return
	}
	body, ok := appInfos[chart+"/"+version]
	if !ok || !isAppRepo(repo) {
		message := "no chart name found"
		for key := range appInfos {
			if isAppRepo(repo) && strings.HasPrefix(key, chart+"/") {
				message = "no chart version found for " + chart + "-" + version
			}
		}
		appServerError(w, message)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

// appActionAnswer writes the 201 of a catalog action: a chartActionOutput
// with the Operation's name and namespace (rancher
// pkg/api/steve/catalog/operation.go:93-99; types/rest.go:101-104). The
// apiserver adds the type and an empty links object to the object's fields
// and no id, so no links and no actions (rancher/apiserver v0.9.10
// pkg/writer/encoding.go:65-79 and :93-96, pkg/types/server_types.go:21-66).
func appActionAnswer(w http.ResponseWriter, op *unstructured.Unstructured) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "chartActionOutput", "links": map[string]any{},
		"operationName": op.GetName(), "operationNamespace": op.GetNamespace(),
	})
}

// decodeAppBody decodes an action body as Rancher does, with a JSON decoder
// on the request body, so the error text is the decoder's, for example EOF for
// an empty body (rancher v2.15.2 pkg/catalogv2/helmop/operation.go:721-724 for
// an install, :357-360 for an uninstall). The action answers that error with
// 500 ServerError (appServerError); Rancher has no 400 answer for it.
func decodeAppBody(raw []byte, into any) error {
	return json.NewDecoder(bytes.NewReader(raw)).Decode(into)
}

// appOperation creates the Operation of an action, named after the pod
// Rancher creates with generateName helm-operation- (rancher
// pkg/catalogv2/helmop/operation.go:1013-1016, :819-826), in the release's
// namespace, with the status the action sets (:815-817, :835-836, and
// :727-729, :763, :768 for an install; :371-377 for an uninstall). The token
// and the command are left out. With an outcome the Operation is done at its
// generation: Reconciling is False, and Stalled is True with Helm's exit
// message when an install failed.
func appOperation(ctx context.Context, action, release, ns, outcome string) (*unstructured.Unstructured, error) {
	gvr := schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "operations"}
	op := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "catalog.cattle.io/v1", "kind": "Operation",
		"metadata": map[string]any{"generateName": "helm-operation-", "namespace": ns},
	}}
	created, err := dynCli.Resource(gvr).Namespace(ns).Create(ctx, op, metav1.CreateOptions{})
	if err != nil {
		return nil, err
	}
	status := map[string]any{
		"action": action, "releaseName": release, "namespace": ns,
		"podName": created.GetName(), "podNamespace": "cattle-system",
	}
	if outcome != "" {
		stalled := map[string]any{"type": "Stalled", "status": "False"}
		if (action == "install" || action == "upgrade") && outcome == appFailed {
			stalled = map[string]any{"type": "Stalled", "status": "True", "message": " exit code: 1"}
		}
		conditions := []any{map[string]any{"type": "Reconciling", "status": "False"}, stalled}
		status["observedGeneration"] = created.GetGeneration()
		status["conditions"] = conditions
	}
	created.Object["status"] = status
	return dynCli.Resource(gvr).Namespace(ns).UpdateStatus(ctx, created, metav1.UpdateOptions{})
}

// createAppForInstall creates the App a finished install leaves: the first
// revision of the release, with the chart's metadata as the install sent it
// (the request id is one of its annotations) and the Helm status and
// description of the outcome.
func createAppForInstall(ctx context.Context, ns, release, outcome, chart, version string, annotations map[string]string) error {
	gvr := schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "apps"}
	annotationValues := map[string]any{}
	for k, v := range annotations {
		annotationValues[k] = v
	}
	info := map[string]any{"status": outcome}
	if outcome == appFailed {
		info["description"] = fmt.Sprintf("Release %q failed: a test failure", release)
	}
	app := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "catalog.cattle.io/v1", "kind": "App",
		"metadata": map[string]any{"name": release, "namespace": ns},
		"spec": map[string]any{
			"name": release, "version": int64(1), "info": info,
			"chart": map[string]any{"metadata": map[string]any{
				"name": chart, "version": version, "annotations": annotationValues,
			}},
		},
	}}
	_, err := dynCli.Resource(gvr).Namespace(ns).Create(ctx, app, metav1.CreateOptions{})
	return err
}

func serveAppInstall(w http.ResponseWriter, r *http.Request, log *appActionLog, repo string) {
	// The apiserver reads the object of an action first and answers its
	// error (rancher/apiserver v0.9.10 pkg/server/server.go:172-179).
	gvr := schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "clusterrepos"}
	if _, err := dynCli.Resource(gvr).Get(r.Context(), repo, metav1.GetOptions{}); err != nil {
		appNotFound(w, "clusterrepos.catalog.cattle.io "+strconv.Quote(repo))
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		appServerError(w, err.Error())
		return
	}
	var body struct {
		Namespace string `json:"namespace"`
		Charts    []struct {
			ReleaseName string            `json:"releaseName"`
			ChartName   string            `json:"chartName"`
			Version     string            `json:"version"`
			Annotations map[string]string `json:"annotations"`
		} `json:"charts"`
	}
	if err := decodeAppBody(raw, &body); err != nil {
		appServerError(w, err.Error())
		return
	}
	// The namespace is "default" when the body has none (rancher
	// pkg/catalogv2/helmop/operation.go:776-782); the release is the last
	// chart's (:763).
	ns, release := cmp.Or(body.Namespace, "default"), ""
	var chartName, chartVersion string
	var annotations map[string]string
	if len(body.Charts) > 0 {
		last := body.Charts[len(body.Charts)-1]
		release, chartName, chartVersion, annotations = last.ReleaseName, last.ChartName, last.Version, last.Annotations
	}
	// A failure to create the Operation is the Kubernetes error, answered 500
	// ServerError with its text (rancher v2.15.2
	// pkg/catalogv2/helmop/operation.go:826-829).
	outcome := log.completion()
	if outcome != "" {
		if err := createAppForInstall(r.Context(), ns, release, outcome, chartName, chartVersion, annotations); err != nil {
			appServerError(w, err.Error())
			return
		}
	}
	op, err := appOperation(r.Context(), "install", release, ns, outcome)
	if err != nil {
		appServerError(w, err.Error())
		return
	}
	log.add(appActionEntry{Action: "install", Path: r.URL.Path, FieldManager: r.URL.Query().Get("fieldManager"), Body: raw})
	appActionAnswer(w, op)
}

// holdsSecret reports whether the log holds the Secret "<namespace>/<name>".
func (l *appActionLog) holdsSecret(key string) bool {
	_, ok := l.secret(key)
	return ok
}

// serveAppSecret answers the read of a release Secret as steve does: with
// includeHelmData=true the release under data.release is decoded, and without
// it the release stays the encoded string of the Secret. A denied Secret
// answers 403.
func serveAppSecret(w http.ResponseWriter, q url.Values, log *appActionLog, key string) {
	sec, _ := log.secret(key)
	ns, name, _ := strings.Cut(key, "/")
	if sec.denied {
		appError(w, http.StatusForbidden, "Forbidden", `secrets "`+name+`" is forbidden: User "e2e" cannot get resource "secrets" in API group "" in the namespace "`+ns+`"`)
		return
	}
	var release any = "H4sIAAAAAAAA/wAAAP//AAAAAAAAAAA="
	if q.Get("includeHelmData") == "true" {
		release = map[string]any{
			"name": sec.release, "namespace": ns, "version": sec.revision,
			"info":     map[string]any{"status": sec.status},
			"config":   sec.config,
			"manifest": "kind: ConfigMap\n",
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": key, "type": "secret",
		"metadata": map[string]any{"name": name, "namespace": ns, "labels": map[string]any{
			"owner": "helm", "name": sec.release, "version": strconv.FormatInt(sec.revision, 10),
		}},
		"data": map[string]any{"release": release},
	})
}

// serveAppUpgrade answers the upgrade action for an App that exists: the
// action reads the ClusterRepo first, as install does; the Operation names the
// release, and with an outcome the App moves to the next revision with the
// chart entry's version and annotations (Rancher copies the chart entry's
// annotations into the App's chart metadata, which carries the request id)
// and the Secret of that revision holds the values the request sent. An
// upgrade of a release the App does not show is Helm's install; this
// Rancher answers it with an error.
func serveAppUpgrade(w http.ResponseWriter, r *http.Request, log *appActionLog, repo string) {
	gvr := schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "clusterrepos"}
	if _, err := dynCli.Resource(gvr).Get(r.Context(), repo, metav1.GetOptions{}); err != nil {
		appNotFound(w, "clusterrepos.catalog.cattle.io "+strconv.Quote(repo))
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		appServerError(w, err.Error())
		return
	}
	var body struct {
		Namespace string `json:"namespace"`
		Charts    []struct {
			ReleaseName string            `json:"releaseName"`
			ChartName   string            `json:"chartName"`
			Version     string            `json:"version"`
			Values      map[string]any    `json:"values"`
			Annotations map[string]string `json:"annotations"`
		} `json:"charts"`
	}
	if err := decodeAppBody(raw, &body); err != nil {
		appServerError(w, err.Error())
		return
	}
	ns, release, chart := cmp.Or(body.Namespace, "default"), "", ""
	var chartVersion string
	var annotations map[string]string
	var values map[string]any
	if len(body.Charts) > 0 {
		last := body.Charts[len(body.Charts)-1]
		release, chart, chartVersion, annotations, values = last.ReleaseName, last.ChartName, last.Version, last.Annotations, last.Values
	}
	apps := schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "apps"}
	app, err := dynCli.Resource(apps).Namespace(ns).Get(r.Context(), release, metav1.GetOptions{})
	if err != nil {
		appServerError(w, "release "+release+" has no App: this Rancher installs nothing on an upgrade")
		return
	}
	outcome := log.completion()
	if outcome != "" {
		if err := moveAppToNextRevision(r.Context(), log, app, ns, release, chart, chartVersion, outcome, annotations, values); err != nil {
			appServerError(w, err.Error())
			return
		}
	}
	op, err := appOperation(r.Context(), "upgrade", release, ns, outcome)
	if err != nil {
		appServerError(w, err.Error())
		return
	}
	log.add(appActionEntry{Action: "upgrade", Path: r.URL.Path, FieldManager: r.URL.Query().Get("fieldManager"), Body: raw})
	appActionAnswer(w, op)
}

// moveAppToNextRevision writes the App an upgrade leaves: the next revision of
// the release, deployed or failed, whose owner reference names the Secret of
// that revision, and stores that Secret with the values the request sent.
func moveAppToNextRevision(ctx context.Context, log *appActionLog, app *unstructured.Unstructured, ns, release, chart, version, outcome string, annotations map[string]string, values map[string]any) error {
	revision, _, _ := unstructured.NestedInt64(app.Object, "spec", "version")
	revision++
	annotationValues := map[string]any{}
	for k, v := range annotations {
		annotationValues[k] = v
	}
	info := map[string]any{"status": outcome}
	if outcome == appFailed {
		info["description"] = fmt.Sprintf("Upgrade %q failed: a test failure", release)
	}
	app.Object["spec"].(map[string]any)["version"] = revision
	app.Object["spec"].(map[string]any)["info"] = info
	app.Object["spec"].(map[string]any)["chart"] = map[string]any{"metadata": map[string]any{
		"name": chart, "version": version, "annotations": annotationValues,
	}}
	app.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "v1", Kind: "Secret", Name: appReleaseSecretName(release, revision), UID: types.UID("00000000-0000-0000-0000-000000000001"),
	}})
	apps := schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "apps"}
	if _, err := dynCli.Resource(apps).Namespace(ns).Update(ctx, app, metav1.UpdateOptions{}); err != nil {
		return err
	}
	log.putSecret(ns, release, revision, outcome, values)
	return nil
}

func serveAppUninstall(w http.ResponseWriter, r *http.Request, log *appActionLog, name string) {
	ns, release, ok := strings.Cut(name, "/")
	if !ok {
		appNotFound(w, "apps.catalog.cattle.io "+strconv.Quote(name))
		return
	}
	// The App is read first by the apiserver (server.go:172-179) and by the
	// action, whose Operation names the App's release and namespace
	// (rancher pkg/catalogv2/helmop/operation.go:351-377).
	gvr := schema.GroupVersionResource{Group: "catalog.cattle.io", Version: "v1", Resource: "apps"}
	app, err := dynCli.Resource(gvr).Namespace(ns).Get(r.Context(), release, metav1.GetOptions{})
	if err != nil {
		appNotFound(w, "apps.catalog.cattle.io "+strconv.Quote(release))
		return
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		appServerError(w, err.Error())
		return
	}
	if err := decodeAppBody(raw, &struct{}{}); err != nil {
		appServerError(w, err.Error())
		return
	}
	specName, _, _ := unstructured.NestedString(app.Object, "spec", "name")
	// A failure to create the Operation answers as for an install (operation.go:826-829).
	outcome := log.completion()
	if outcome != "" {
		if err := dynCli.Resource(gvr).Namespace(ns).Delete(r.Context(), release, metav1.DeleteOptions{}); err != nil {
			appServerError(w, err.Error())
			return
		}
	}
	op, err := appOperation(r.Context(), "uninstall", specName, ns, outcome)
	if err != nil {
		appServerError(w, err.Error())
		return
	}
	log.add(appActionEntry{Action: "uninstall", Path: r.URL.Path, FieldManager: r.URL.Query().Get("fieldManager"), Body: raw})
	appActionAnswer(w, op)
}

// execPluginFactsID is the install id the exec-plugin-facts scenario's
// Rancher answers with.
const execPluginFactsID = "7c9e6679-7425-40de-944b-e07fc1f90ae7"

// execPluginFacts is the answers of the exec-plugin-facts scenario's
// Rancher, for its check.
var execPluginFacts *factsAnswers

// factsAnswers answers GET /rancherversion and the install id setting, and
// keeps the bearer of each install id request.
type factsAnswers struct {
	mu      sync.Mutex
	bearers []string
}

func (a *factsAnswers) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rancherversion":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"Version":"v2.15.2","GitCommit":"abc","RancherPrime":"false"}`))
		case "/v1/management.cattle.io.settings/install-uuid":
			a.mu.Lock()
			a.bearers = append(a.bearers, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
			a.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"value":"` + execPluginFactsID + `"}`))
		default:
			next.ServeHTTP(w, r)
		}
	})
}

// storedLoginRequests is every request the get-token-two-logins scenario's
// Rancher received, for its check.
var storedLoginRequests *requestLog

// signInRequests is every request the get-token-saml-no-terminal scenario's
// server received.
var signInRequests *requestLog

// requestLog keeps the method, path and bearer of each request.
type requestLog struct {
	mu   sync.Mutex
	list []loggedRequest
}

type loggedRequest struct {
	method, path, bearer string
}

func (l *requestLog) add(r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, loggedRequest{r.Method, r.URL.Path, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
}

// shimClusters are the management Clusters the facade's steve collection
// lists: the envtest fixture cluster and the management cluster itself.
var shimClusters = []testrancher.ClusterFixture{
	{ID: "c-test", DisplayName: "testcluster"},
	{ID: "local", DisplayName: "local"},
}

// shimProjects are the management Projects the facade's steve collection of
// every cluster lists: two on the envtest fixture cluster and one on the
// management cluster, whose projects a named user's run leaves not
// applicable. One cluster's collection lists these and the envtest Projects
// on that cluster.
var shimProjects = []testrancher.ProjectFixture{
	{Cluster: "c-test", ID: "p-e2e", DisplayName: "E2E"},
	{Cluster: "c-test", ID: "p-explain", DisplayName: "Explain"},
	{Cluster: "local", ID: "p-local", DisplayName: "Local"},
}

// shimNamespaces are the namespaces the facade's steve collection lists per
// cluster, with the project each carries: team-a and team-b belong to p-e2e,
// team-c to p-explain (the envtest RoleBindings decide who may get each),
// and the rest to no project.
var shimNamespaces = map[string][]testrancher.NamespaceFixture{
	"c-test": {{Name: "team-a", Project: "p-e2e"}, {Name: "team-b", Project: "p-e2e"}, {Name: "team-c", Project: "p-explain"}, {Name: "fleet-default"}},
	"local":  {{Name: "fleet-default"}, {Name: "cattle-system", Project: "p-local"}},
}

// seesProject reports whether the identity's steve view carries a project:
// every project of a reachable cluster for an identity with no project set,
// exactly the listed ones otherwise.
func (id shimIdentity) seesProject(cluster, project string) bool {
	if id.clusters != nil && !slices.Contains(id.clusters, cluster) {
		return false
	}
	return id.projects == nil || slices.Contains(id.projects, cluster+"/"+project)
}

// projectVisibility answers the facade's steve projects collections with the
// projects the identity sees. The collection of every cluster lists
// shimProjects only, so access projects' output does not depend on the
// projects other scripts sharing this apiserver have created. One cluster's
// collection adds the envtest Projects in that cluster's namespace, read per
// request, so a project a script creates resolves by id or display name the
// way it does on Rancher.
func projectVisibility(resolve shimIdentityResolver) func(context.Context, string, string) ([]testrancher.ProjectFixture, bool, error) {
	return func(ctx context.Context, bearer, cluster string) ([]testrancher.ProjectFixture, bool, error) {
		id, ok := resolve(bearer)
		if !ok {
			return nil, false, nil
		}
		all := slices.Clone(shimProjects)
		if cluster != "" {
			created, err := envtestProjects(ctx, cluster)
			if err != nil {
				return nil, true, err
			}
			for _, p := range created {
				if !slices.ContainsFunc(all, func(q testrancher.ProjectFixture) bool { return q.Cluster == p.Cluster && q.ID == p.ID }) {
					all = append(all, p)
				}
			}
		}
		out := []testrancher.ProjectFixture{}
		for _, p := range all {
			if (cluster == "" || p.Cluster == cluster) && id.seesProject(p.Cluster, p.ID) {
				out = append(out, p)
			}
		}
		return out, true, nil
	}
}

// envtestProjects lists the management Projects envtest holds in the
// namespace of cluster.
func envtestProjects(ctx context.Context, cluster string) ([]testrancher.ProjectFixture, error) {
	gvr := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "projects"}
	list, err := dynCli.Resource(gvr).Namespace(cluster).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("listing envtest projects on %s: %w", cluster, err)
	}
	out := make([]testrancher.ProjectFixture, 0, len(list.Items))
	for _, item := range list.Items {
		display, _, _ := unstructured.NestedString(item.Object, "spec", "displayName")
		out = append(out, testrancher.ProjectFixture{Cluster: cluster, ID: item.GetName(), DisplayName: display})
	}
	return out, nil
}

// namespaceVisibility answers a cluster's steve namespace collection: an
// administrator's view sees every namespace of a reachable cluster; a member
// sees the namespaces of its projects and nothing else, as steve partitions
// them; a cluster the identity may not reach answers 401.
func namespaceVisibility(resolve shimIdentityResolver) func(string, string) ([]testrancher.NamespaceFixture, bool) {
	return func(bearer, cluster string) ([]testrancher.NamespaceFixture, bool) {
		id, ok := resolve(bearer)
		if !ok {
			return nil, false
		}
		if id.clusters != nil && !slices.Contains(id.clusters, cluster) {
			return nil, false
		}
		if id.projects == nil {
			return slices.Clone(shimNamespaces[cluster]), true
		}
		// A member's view: the namespaces of its projects, and the
		// unowned namespaces its grants let it see (a real member sees
		// the management namespaces Rancher grants members on local); a
		// namespace of another project never.
		out := []testrancher.NamespaceFixture{}
		for _, ns := range shimNamespaces[cluster] {
			if ns.Project == "" || id.seesProject(cluster, ns.Project) {
				out = append(out, ns)
			}
		}
		return out, true
	}
}

// clusterVisibility answers the facade's steve clusters collection from
// the shim identities: an identity restricted to some clusters sees only
// those, every other identity sees them all, an unknown bearer is refused.
func clusterVisibility(resolve shimIdentityResolver) func(string) ([]testrancher.ClusterFixture, bool) {
	return func(bearer string) ([]testrancher.ClusterFixture, bool) {
		id, ok := resolve(bearer)
		if !ok {
			return nil, false
		}
		var out []testrancher.ClusterFixture
		for _, c := range shimClusters {
			if id.clusters == nil || slices.Contains(id.clusters, c.ID) {
				out = append(out, c)
			}
		}
		if id.twinCluster {
			out = append(out, testrancher.ClusterFixture{ID: "c-twin", DisplayName: "testcluster"})
		}
		return out, true
	}
}

// localManagementGate is Rancher's local-cluster rule for every scenario:
// only the harness administrator (the seed token's owner, and every bearer
// the facade creates) may get cluster local, so every other identity's
// management reads outside Rancher's allow list are refused as Rancher
// refuses them. A bearer no identity holds passes, so the router answers
// its 401: Rancher authenticates a request before it authorizes it.
func localManagementGate(resolve shimIdentityResolver) func(string) bool {
	return func(bearer string) bool {
		id, ok := resolve(bearer)
		return !ok || id.user == testrancher.SeedOwner
	}
}

// userAttributeAccess is the steve permission on userattributes for every
// scenario: the harness administrator may get and list them, every other
// identity has no right, and a bearer no identity holds is refused.
func userAttributeAccess(resolve shimIdentityResolver) func(string) (testrancher.UserAttributeLevel, bool) {
	return func(bearer string) (testrancher.UserAttributeLevel, bool) {
		id, ok := resolve(bearer)
		if !ok {
			return testrancher.UserAttributesNone, false
		}
		if id.user == testrancher.SeedOwner {
			return testrancher.UserAttributesGetList, true
		}
		return testrancher.UserAttributesNone, true
	}
}

// userAttributesGVR is the UserAttribute resource envtest serves.
var userAttributesGVR = schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "userattributes"}

// storedUserAttributes are the UserAttributes envtest holds, which steve's
// routes in the facade serve.
func storedUserAttributes() []map[string]any {
	list, err := dynCli.Resource(userAttributesGVR).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		return nil
	}
	out := make([]map[string]any, 0, len(list.Items))
	for i := range list.Items {
		out = append(out, list.Items[i].Object)
	}
	return out
}

// withStoredClusters adds to visible every other management Cluster
// envtest holds, as Rancher's steve lists a Cluster created moments ago, for
// a scenario whose commands read the Clusters it creates. Other scenarios
// keep shimClusters alone: the direct-endpoint fixtures have no proxy
// behind them, and a command probing every listed cluster would reach
// them.
func withStoredClusters(visible func(string) ([]testrancher.ClusterFixture, bool)) func(string) ([]testrancher.ClusterFixture, bool) {
	return func(bearer string) ([]testrancher.ClusterFixture, bool) {
		rows, ok := visible(bearer)
		if !ok {
			return nil, false
		}
		list, err := dynCli.Resource(mgmtClustersGVR).List(context.Background(), metav1.ListOptions{})
		if err != nil {
			return rows, true
		}
		for i := range list.Items {
			name := list.Items[i].GetName()
			if slices.ContainsFunc(rows, func(c testrancher.ClusterFixture) bool { return c.ID == name }) {
				continue
			}
			display, _, _ := unstructured.NestedString(list.Items[i].Object, "spec", "displayName")
			rows = append(rows, testrancher.ClusterFixture{ID: name, DisplayName: display})
		}
		return rows, true
	}
}

// directEndpointClusters are the clusters seedDirectEndpointFixtures creates,
// as the steve clusters collection lists them.
var directEndpointClusters = []testrancher.ClusterFixture{
	{ID: "c-ace-fqdn", DisplayName: "acefqdn"},
	{ID: "c-ace-nodes", DisplayName: "acenodes"},
	{ID: "c-ace-empty", DisplayName: "aceempty"},
}

// withDirectEndpointClusters adds the direct-endpoint clusters to visible,
// so a command resolves one by display name or id. Only the kubeconfig
// scenario gets them: they have no proxy behind them, and a command that
// probes every listed cluster would reach them.
func withDirectEndpointClusters(visible func(string) ([]testrancher.ClusterFixture, bool)) func(string) ([]testrancher.ClusterFixture, bool) {
	return func(bearer string) ([]testrancher.ClusterFixture, bool) {
		rows, ok := visible(bearer)
		if !ok {
			return nil, false
		}
		return slices.Concat(rows, directEndpointClusters), true
	}
}

// mgmtClustersGVR is the management Cluster resource envtest serves.
var mgmtClustersGVR = schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "clusters"}

// storedCluster is the management Cluster envtest holds as id, the object
// steve's GET by id answers with.
func storedCluster(id string) (map[string]any, bool) {
	obj, err := dynCli.Resource(mgmtClustersGVR).Get(context.Background(), id, metav1.GetOptions{})
	if err != nil {
		return nil, false
	}
	return obj.Object, true
}

// scriptChecks run after their script, with the facade it ran against, for
// the assertions a script cannot make about what the server recorded.
var scriptChecks = map[string]func(t testscript.T, f *testrancher.Facade){
	"login-recovery":                checkLoginRecovery,
	"exec-token-reuse":              checkExecTokenReuse,
	"orphan-helper-erase":           checkOrphanHelperErase,
	"exec-plugin-facts":             checkExecPluginFacts,
	"get-token-two-logins":          checkStoredLoginBearers,
	"get-token-saml-no-terminal":    checkNoSignInTokenRequest,
	"cluster-imported-owner-norman": checkNormanClusterUpdates,
}

// changeClusterOnSecondRead returns a request hook that runs next, then, on
// the second steve read of management Cluster id, changes the Cluster in
// envtest: the read that a command makes before its request then serves
// another resourceVersion than the preview read.
func changeClusterOnSecondRead(next func(*http.Request), id string) func(*http.Request) {
	var reads atomic.Int32
	return func(r *http.Request) {
		if next != nil {
			next(r)
		}
		if r.Method != http.MethodGet || r.URL.Path != "/v1/management.cattle.io.clusters/"+id || reads.Add(1) != 2 {
			return
		}
		obj, err := dynCli.Resource(mgmtClustersGVR).Get(r.Context(), id, metav1.GetOptions{})
		if err != nil {
			return
		}
		_ = unstructured.SetNestedField(obj.Object, "changed", "metadata", "annotations", "example.io/changed")
		_, _ = dynCli.Resource(mgmtClustersGVR).Update(r.Context(), obj, metav1.UpdateOptions{})
	}
}

// checkNormanClusterUpdates asserts the Norman cluster updates of the
// cluster-imported-owner-norman scenario: one for the strategy and one for the
// version of cluster c-m-own1, none for the cluster that changed before its
// request, each sent with the Cluster Owner's bearer and no query, with the
// display name and no annotations. The strategy update carries the stored
// kubernetesVersion, which Rancher requires in every config of a request.
func checkNormanClusterUpdates(t testscript.T, f *testrancher.Facade) {
	records := f.NormanClusterRequests()
	if len(records) != 2 {
		t.Fatal(fmt.Sprintf("the facade saw %d Norman cluster updates, want 2: %+v", len(records), records))
	}
	for _, rec := range records {
		_, annotations := rec.Body["annotations"]
		switch {
		case rec.Path != "/v3/clusters/c-m-own1":
			t.Fatal(fmt.Sprintf("a Norman cluster update of %s, want /v3/clusters/c-m-own1", rec.Path))
		case rec.Query != "":
			t.Fatal(fmt.Sprintf("a Norman cluster update with the query %q", rec.Query))
		case rec.Bearer != "e2e-owner:secret":
			t.Fatal("a Norman cluster update with another bearer than the Cluster Owner's")
		case rec.Body["name"] != "Own One":
			t.Fatal(fmt.Sprintf("a Norman cluster update with the name %v, want Own One", rec.Body["name"]))
		case annotations:
			t.Fatal("a Norman cluster update with annotations, from a command that sets none")
		}
	}
	config, _ := records[0].Body["k3sConfig"].(map[string]any)
	if version := config["kubernetesVersion"]; version != "v1.30.5+k3s1" {
		t.Fatal(fmt.Sprintf("the strategy update has the kubernetesVersion %v, want the stored v1.30.5+k3s1", version))
	}
}

// scriptSkipped reports whether the script ended in a skip (a `[!unix]
// skip` line, for one), in which case the facade saw none of the requests
// a scriptChecks entry asserts on and the check must not run. Deferred
// functions run after a skip too, so this is the only place to tell the
// two teardowns apart. testscript's T is backed by *testing.T, whose
// Skipped carries the answer; a T of another shape reports false and the
// check runs as before.
func scriptSkipped(t testscript.T) bool {
	s, ok := t.(interface{ Skipped() bool })
	return ok && s.Skipped()
}

// checkLoginRecovery asserts what login-recovery.txtar cannot see: the
// delete verb ran a dry run and an execution against the leftover token,
// bound to one resource version, and the token the failed login left
// behind is the one that went away. The revokes a login performs carry
// neither a dry run nor a precondition, so the filter isolates the delete
// verb's two attempts.
func checkLoginRecovery(t testscript.T, f *testrancher.Facade) {
	var attempts []testrancher.DeleteRecord
	for _, r := range f.DeleteRequests() {
		if r.Kind == "ext" && (r.DryRun || r.Precondition != "") {
			attempts = append(attempts, r)
		}
	}
	if len(attempts) != 2 {
		t.Fatal(fmt.Sprintf("expected the delete verb's dry run and execution against the leftover, got %d ext attempts: %+v", len(attempts), attempts))
	}
	if !attempts[0].DryRun || attempts[1].DryRun {
		t.Fatal(fmt.Sprintf("expected dry run then execution, got %+v", attempts))
	}
	if attempts[0].Precondition == "" || attempts[0].Precondition != attempts[1].Precondition {
		t.Fatal(fmt.Sprintf("expected the same non-empty resourceVersion precondition in preview and execution, got %+v", attempts))
	}

	descs := f.LoginDescriptions()
	if len(descs) == 0 {
		t.Fatal("no login description recorded")
	}
	i := strings.Index(descs[0], "[op:")
	if i < 0 {
		t.Fatal(fmt.Sprintf("the first login description carries no operation marker: %q", descs[0]))
	}
	first := descs[0][i:]
	if n := len(f.TokensWithDescriptionContaining("ext", first)); n != 0 {
		t.Fatal(fmt.Sprintf("expected the first login's marked token to be gone, found %d", n))
	}
	if n := len(f.TokensWithDescriptionContaining("ext", "[op:")); n != 1 {
		t.Fatal(fmt.Sprintf("expected exactly the second login's derived token to remain, found %d marked ext tokens", n))
	}
}

// checkOrphanHelperErase asserts what orphan-helper-erase.txtar cannot see:
// the server saw two sign-ins, the first login's and the one a failing
// helper refused after it - none for the login refused before its sign-in -
// and no token is left: the first login's were revoked with its entry, the
// refused login's by the login itself.
func checkOrphanHelperErase(t testscript.T, f *testrancher.Facade) {
	if n := f.LoginCount(); n != 2 {
		t.Fatal(fmt.Sprintf("expected two sign-ins (none for the login refused before its sign-in), got %d", n))
	}
	if n := f.TokenCount(); n != 0 {
		t.Fatal(fmt.Sprintf("expected no token left on the server, got %d", n))
	}
}

// checkExecTokenReuse asserts what exec-token-reuse.txtar cannot see: the
// plugin login made exactly one marked derived create for its stored login
// and one marked cluster create with that derived token as bearer, the
// silent second cluster's create was unmarked and used the same bearer, the
// two sign-ins the script runs with the setting off each made one marked
// cluster create with their own login token as bearer (a v3 session token,
// never an ext bearer). Those sign-ins' logins go
// through /v1-public/login, recorded with the session role, so they are
// outside the create lists.
func checkExecTokenReuse(t testscript.T, f *testrancher.Facade) {
	var derived, marked, unmarked []testrancher.CreateRecord
	for _, c := range f.CreateRequests() {
		switch {
		case c.Role == "derived":
			derived = append(derived, c)
		case c.Role == "cluster" && strings.Contains(c.Description, "[op:"):
			marked = append(marked, c)
		case c.Role == "cluster":
			unmarked = append(unmarked, c)
		}
	}
	// Three derived creates: the plugin login's D and prod's two logins (as
	// e2e-user, then the refused one as e2e-other, which revoked its token).
	if len(derived) != 3 {
		t.Fatal(fmt.Sprintf("expected three derived creates, got %d: %+v", len(derived), derived))
	}
	// Three marked cluster creates, in the script's order: the first
	// sign-in's, the plugin login's, the sign-in after the setting went off.
	if len(marked) != 3 {
		t.Fatal(fmt.Sprintf("expected three marked cluster creates (two sign-ins, one plugin login), got %+v", marked))
	}
	signIns := []testrancher.CreateRecord{marked[0], marked[2]}
	for _, c := range signIns {
		if c.Bearer == "" || strings.HasPrefix(c.Bearer, "ext/") || c.Kind != "ext" {
			t.Fatal(fmt.Sprintf("expected an ext cluster create with the sign-in's login token (a v3 bearer) as bearer, got %+v", c))
		}
	}
	if signIns[0].Bearer == signIns[1].Bearer {
		t.Fatal(fmt.Sprintf("expected each sign-in to use its own login token, got %+v", signIns))
	}
	login := marked[1]
	if !strings.HasPrefix(login.Bearer, "ext/") {
		t.Fatal(fmt.Sprintf("expected the plugin login's cluster create to carry its derived token as bearer, got %+v", login))
	}
	if len(unmarked) != 1 || unmarked[0].Bearer != login.Bearer {
		t.Fatal(fmt.Sprintf("expected one unmarked silent cluster create with the plugin login's bearer, got %+v", unmarked))
	}
}

// shimIdentity is what a bearer maps to and the groups envtest must see for
// it. Groups are server-owned: the shim injects exactly these, never what
// the CLI sent.
type shimIdentity struct {
	user           string
	groups         []string
	canImpersonate bool     // holds impersonate on users/serviceaccounts, a Rancher GlobalRole right
	clusters       []string // cluster ids the identity may reach; nil = all
	// projects are the <cluster>/<project> ids the identity sees on the
	// steve project collection, and whose namespaces it sees on a cluster's
	// steve namespace collection; nil = every project of a reachable
	// cluster (an administrator's view).
	projects []string
	// twinCluster adds a second steve cluster row that shares testcluster's
	// display name, so a --cluster value by name is ambiguous for this
	// identity alone.
	twinCluster bool
}

// shimIdentities are the fixed bearers every router knows: the harness admin
// and the two named callers the access scenarios log in as.
var shimIdentities = map[string]shimIdentity{
	testToken:        {user: "e2e-admin", groups: []string{"system:authenticated", "system:cattle:authenticated"}, canImpersonate: true},
	"e2e-std:secret": {user: "e2e-std", groups: []string{"system:authenticated", "system:cattle:authenticated"}},
	// A user the scenarios give a role that grants get and nothing else.
	"e2e-getter:secret":    {user: "e2e-getter", groups: []string{"system:authenticated", "system:cattle:authenticated"}},
	"e2e-nocluster:secret": {user: "e2e-nocluster", groups: []string{"system:authenticated", "system:cattle:authenticated"}, clusters: []string{"local"}},
	// A project member: steve shows it its one project and that project's
	// namespaces, and the management bindings are refused to it.
	"e2e-member:secret": {user: "e2e-member", groups: []string{"system:authenticated", "system:cattle:authenticated"}, projects: []string{"c-test/p-explain"}},
	// A Cluster Owner of the imported clusters its scenario seeds: the local
	// cluster's proxy refuses it the management.cattle.io resources outside
	// Rancher's allow list.
	"e2e-owner:secret": {user: "e2e-owner", groups: []string{"system:authenticated", "system:cattle:authenticated"}},
	// An administrator whose steve view carries a second cluster named
	// testcluster, for the ambiguous --cluster scenario.
	"e2e-twin:secret": {user: "e2e-admin", groups: []string{"system:authenticated", "system:cattle:authenticated"}, canImpersonate: true, twinCluster: true},
}

// shimSubjectGroups are the subjects an identity holding impersonate may act
// as, with the groups Rancher owns for each. A subject absent here is one the
// cluster does not know.
var shimSubjectGroups = map[string][]string{
	"e2e-std":                         {"system:authenticated", "system:cattle:authenticated"},
	"e2e-nocluster":                   {"system:authenticated", "system:cattle:authenticated"},
	"e2e-member":                      {"system:authenticated", "system:cattle:authenticated"},
	"e2e-compl-u1":                    {"system:authenticated", "system:cattle:authenticated"},
	"system:serviceaccount:team-a:ci": {"system:serviceaccounts", "system:serviceaccounts:team-a", "system:authenticated"},
	"system:anonymous":                {"system:unauthenticated"},
}

// shimClusterAccess restricts a subject to the listed clusters; a subject
// absent here reaches every cluster the shim serves.
var shimClusterAccess = map[string][]string{"e2e-nocluster": {"local"}}

// shimIdentityResolver maps a bearer to the identity the shim acts as. It
// runs per request, so a bearer the facade created moments ago is valid and
// a revoked one is refused without rebuilding the router.
type shimIdentityResolver func(bearer string) (shimIdentity, bool)

// staticIdentityResolver serves tests that need fixed identities only.
func staticIdentityResolver(identities map[string]shimIdentity) shimIdentityResolver {
	return func(bearer string) (shimIdentity, bool) {
		id, ok := identities[bearer]
		return id, ok
	}
}

// facadeIdentityResolver composes the fixed identities with a facade's
// bearer check: a bearer the facade accepts acts as the admin identity
// (every facade bearer was authorized as the testToken principal before),
// and stops being accepted the moment the facade revokes it. validBearer is
// a callback rather than the facade itself because every call site builds
// its router before the facade that wraps it exists.
func facadeIdentityResolver(identities map[string]shimIdentity, validBearer func(string) bool) shimIdentityResolver {
	return func(bearer string) (shimIdentity, bool) {
		if id, ok := identities[bearer]; ok {
			return id, true
		}
		if validBearer(bearer) {
			return identities[testToken], true
		}
		return shimIdentity{}, false
	}
}

// shimInjection is one proxied request as the downstream apiserver saw it:
// the identity the shim injected and the path it was injected on.
type shimInjection struct {
	identity shimIdentity
	path     string
}

// shimRecorder collects the identities the shim injected, for the assertions
// the CLI's own output cannot make (which user and which server-owned groups
// reached the downstream authorizer).
type shimRecorder struct {
	mu       sync.Mutex
	injected []shimInjection
}

func (r *shimRecorder) record(id shimIdentity, path string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.injected = append(r.injected, shimInjection{identity: id, path: path})
}

// Injected returns a copy of what the shim has injected so far.
func (r *shimRecorder) Injected() []shimInjection {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.injected)
}

// Reset drops the recording so one server can serve several runs.
func (r *shimRecorder) Reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.injected = nil
}

// shimClusterAccessRefusal writes Rancher's answer for an identity without
// access to a cluster: 403 carrying its error object, served as text/plain -
// it is not a Kubernetes Status.
func shimClusterAccessRefusal(w http.ResponseWriter, cluster, user string) {
	// Marshalled rather than formatted: the message quotes the cluster id
	// and the user, and a hand-written JSON literal would emit those quotes
	// unescaped and make the body unparseable.
	body, err := json.Marshal(map[string]any{
		"Code":      map[string]any{"Code": "Forbidden", "Status": 403},
		"Message":   fmt.Sprintf(`clusters.management.cattle.io %q is forbidden: User %q cannot get resource "clusters" in API group "management.cattle.io" at the cluster scope`, cluster, user),
		"Cause":     nil,
		"FieldName": "",
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_, _ = w.Write(body)
}

// newRouter builds the shim's cluster-proxy handler: a bearer resolved to an
// identity, then the /k8s/clusters/<id> prefix rewrite into the shared
// envtest reverse proxy, with the resolved identity injected as impersonation
// headers. It is a constructor, not a single shared instance, because auth
// scenarios need their own facade's ValidBearer composed in without a union
// of issued-token sets across scripts: deterministic
// per-instance token names/secrets mean two scripts can hold the literal
// same bearer, and a shared validity set would keep one script's revoked
// bearer alive via another script's set.
func newRouter(resolve shimIdentityResolver) http.Handler {
	return newRecordingRouter(resolve, nil)
}

// newRecordingRouter is newRouter with a recorder of the identities it
// injected. Every impersonation decision lives here so the recording cannot
// drift from what the downstream apiserver actually saw.
func newRecordingRouter(resolve shimIdentityResolver, rec *shimRecorder) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "Bearer "
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, prefix) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		id, ok := resolve(strings.TrimPrefix(auth, prefix))
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var cluster, trimmed string
		switch {
		case strings.HasPrefix(r.URL.Path, "/k8s/clusters/local/"):
			cluster, trimmed = "local", strings.TrimPrefix(r.URL.Path, "/k8s/clusters/local")
		case strings.HasPrefix(r.URL.Path, "/k8s/clusters/c-test/"):
			cluster, trimmed = "c-test", strings.TrimPrefix(r.URL.Path, "/k8s/clusters/c-test")
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		// Capture the requested subject, then strip every impersonation
		// header the CLI sent: only the shim injects identity.
		requested := r.Header.Get("Impersonate-User")
		for k := range r.Header {
			if strings.HasPrefix(http.CanonicalHeaderKey(k), "Impersonate-") {
				r.Header.Del(k)
			}
		}
		acting := id
		// Rancher's local route drops the header silently: no impersonation
		// on local, whatever was requested.
		if requested != "" && requested != id.user && cluster != "local" {
			if !id.canImpersonate {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"message":"not allowed to impersonate user"}`)
				return
			}
			groups, known := shimSubjectGroups[requested]
			if !known && strings.HasPrefix(requested, "system:serviceaccount:") {
				// Rancher cannot create the impersonated service account's
				// token: plain-text 500, the shape observed live.
				name := requested[strings.LastIndexByte(requested, ':')+1:]
				w.Header().Set("Content-Type", "text/plain; charset=utf-8")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = fmt.Fprintf(w, "unable to create token for impersonated ServiceAccount: can't create token: serviceaccounts %q not found", name)
				return
			}
			if !known {
				// A nonexistent user has no cluster access: the same refusal
				// an existing user without access gets.
				shimClusterAccessRefusal(w, cluster, requested)
				return
			}
			acting = shimIdentity{user: requested, groups: groups, clusters: shimClusterAccess[requested]}
		}
		if acting.clusters != nil && !slices.Contains(acting.clusters, cluster) {
			shimClusterAccessRefusal(w, cluster, acting.user)
			return
		}
		r.URL.Path = trimmed
		r.Header.Del("Authorization") // transport injects envtest creds
		r.Header.Set("Impersonate-User", acting.user)
		for _, g := range acting.groups {
			r.Header.Add("Impersonate-Group", g)
		}
		rec.record(acting, trimmed)
		if kind, name, ok := waitRequestOf(r); ok {
			w = &statusRecorder{ResponseWriter: w, rec: recordWaitRequest(kind, name)}
		}
		if rule := waitRequestViolation(r); rule != "" {
			recordWaitViolation(rule + ": " + r.Method + " " + r.URL.String())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "BadRequest", "code": http.StatusBadRequest,
				"message": "the shim refuses a wait request that breaks a rule: " + rule,
			})
			return
		}
		proxy.ServeHTTP(w, r)
	})
}

// waitRequestRecord is one wait request that reached the shim: a List by
// name or a watch open for one object, with the status the shim answered
// (0 until it answered).
type waitRequestRecord struct {
	kind   string // "list" or "watch"
	name   string
	status int
}

var (
	waitRequestsMu sync.Mutex
	waitRequests   []*waitRequestRecord
)

// waitRequestOf returns the kind and the object name of a wait request: a
// request that carries fieldSelector=metadata.name=<name>, a watch when it
// has watch=true and a List otherwise.
func waitRequestOf(r *http.Request) (kind, name string, ok bool) {
	q := r.URL.Query()
	name, named := strings.CutPrefix(q.Get("fieldSelector"), waitNameSelector)
	if !named || name == "" {
		return "", "", false
	}
	if q.Get("watch") == "true" {
		return "watch", name, true
	}
	return "list", name, true
}

// recordWaitRequest keeps a wait request when it arrives, so a script can
// wait for a watch before it changes the object, and returns its record.
func recordWaitRequest(kind, name string) *waitRequestRecord {
	rec := &waitRequestRecord{kind: kind, name: name}
	waitRequestsMu.Lock()
	defer waitRequestsMu.Unlock()
	waitRequests = append(waitRequests, rec)
	return rec
}

// waitRequestCounts returns how many Lists and watch opens of the object the
// shim has seen, and the status of each, in the order they came.
func waitRequestCounts(name string) (lists, watches int, listStatuses, watchStatuses []int) {
	waitRequestsMu.Lock()
	defer waitRequestsMu.Unlock()
	for _, rec := range waitRequests {
		switch {
		case rec.name != name:
		case rec.kind == "watch":
			watches++
			watchStatuses = append(watchStatuses, rec.status)
		default:
			lists++
			listStatuses = append(listStatuses, rec.status)
		}
	}
	return lists, watches, listStatuses, watchStatuses
}

// resetWaitRequests forgets the wait requests seen so far, so a second run in
// one process counts from zero.
func resetWaitRequests() {
	waitRequestsMu.Lock()
	defer waitRequestsMu.Unlock()
	waitRequests = nil
}

// statusRecorder keeps the status a response was written with. It passes
// flushes through, so a stream still reaches the client at once.
type statusRecorder struct {
	http.ResponseWriter
	rec *waitRequestRecord
}

func (s *statusRecorder) setStatus(code int) {
	waitRequestsMu.Lock()
	defer waitRequestsMu.Unlock()
	if s.rec.status == 0 {
		s.rec.status = code
	}
}

func (s *statusRecorder) WriteHeader(code int) {
	s.setStatus(code)
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	s.setStatus(http.StatusOK)
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Flush() {
	s.setStatus(http.StatusOK)
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

var (
	waitViolationsMu sync.Mutex
	waitViolations   []string
)

// recordWaitViolation keeps a wait request that broke a rule of the request
// hook. The record is package level: the per-script routers and the global
// router are built with no recorder, and a scenario's request reaches any of
// them.
func recordWaitViolation(text string) {
	waitViolationsMu.Lock()
	defer waitViolationsMu.Unlock()
	waitViolations = append(waitViolations, text)
}

// recordedWaitViolations returns a copy of the record.
func recordedWaitViolations() []string {
	waitViolationsMu.Lock()
	defer waitViolationsMu.Unlock()
	return slices.Clone(waitViolations)
}

// waitNameSelector is the field selector prefix of a request that names one
// object.
const waitNameSelector = "metadata.name="

// waitRequestViolation returns the rule a wait request breaks, or "" when it
// breaks none or is not a wait request. A request with watch=true carries
// timeoutSeconds from 1 to 60, a non-empty resourceVersion,
// fieldSelector=metadata.name=<name> and allowWatchBookmarks=true. A request
// with fieldSelector=metadata.name=<name> and no watch is the List of a wait
// and carries no resourceVersion.
func waitRequestViolation(r *http.Request) string {
	q := r.URL.Query()
	selector := q.Get("fieldSelector")
	named := strings.HasPrefix(selector, waitNameSelector) && len(selector) > len(waitNameSelector)
	if q.Get("watch") == "true" {
		secs, err := strconv.Atoi(q.Get("timeoutSeconds"))
		switch {
		case err != nil || secs < 1 || secs > 60:
			return "a watch carries timeoutSeconds from 1 to 60"
		case q.Get("resourceVersion") == "":
			return "a watch carries a resourceVersion"
		case !named:
			return "a watch carries fieldSelector=metadata.name=<name>"
		case q.Get("allowWatchBookmarks") != "true":
			return "a watch carries allowWatchBookmarks=true"
		}
		return ""
	}
	if named && q.Get("resourceVersion") != "" {
		return "a List by name carries no resourceVersion"
	}
	return ""
}

func TestMain(m *testing.M) {
	// legacyScripts keys must resolve to real txtars, loudly, for the same
	// reason Setup's own scriptName derivation fails loudly: a typo'd key or
	// a renamed txtar must be an obvious harness-drift error, never a
	// confusing scenario failure (e.g. get-token-legacy.txtar's stderr
	// assertion failing because its facade silently ran non-legacy).
	for name := range legacyScripts {
		if _, err := os.Stat(filepath.Join("scripts", name+".txtar")); err != nil {
			panic(fmt.Sprintf("legacyScripts references missing scripts/%s.txtar: %v", name, err))
		}
	}
	for name := range scriptOptions {
		if _, err := os.Stat(filepath.Join("scripts", name+".txtar")); err != nil {
			panic(fmt.Sprintf("scriptOptions references missing scripts/%s.txtar: %v", name, err))
		}
	}
	for name := range scriptChecks {
		if _, err := os.Stat(filepath.Join("scripts", name+".txtar")); err != nil {
			panic(fmt.Sprintf("scriptChecks references missing scripts/%s.txtar: %v", name, err))
		}
	}

	tmp, err := os.MkdirTemp("", "rancher-e2e-*")
	if err != nil {
		panic("creating temp dir: " + err.Error())
	}
	// Scripts invoke "rancher" through PATH; on Windows the built binary
	// must carry the .exe suffix or exec never resolves it.
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	binPath = filepath.Join(tmp, "rancher"+ext)

	// Building the binary and starting envtest have no data dependency on
	// each other - run them concurrently so `make e2e` pays max(build,
	// envtest-start) instead of their sum.
	var env *envtest.Environment
	var cfg *rest.Config
	stopEnv := func() {
		if env != nil {
			_ = envtestlog.Stop(env)
		}
	}
	build := func() error {
		buildCLI := exec.Command("go", "build", "-o", binPath, "github.com/rancher/rancher-cli/cmd/rancher")
		buildCLI.Env = testfs.EnvWithoutGit()
		if out, err := buildCLI.CombinedOutput(); err != nil {
			return fmt.Errorf("building rancher: %s", out)
		}
		fakeBin := filepath.Join(tmp, "rancher-credential-fake"+ext)
		buildHelper := exec.Command("go", "build", "-o", fakeBin,
			"github.com/rancher/rancher-cli/internal/config/testdata/fakehelper")
		buildHelper.Env = testfs.EnvWithoutGit()
		if out, err := buildHelper.CombinedOutput(); err != nil {
			return fmt.Errorf("building fake credential helper: %v\n%s", err, out)
		}
		// A new binary's first run can take many seconds under load; run it
		// here, outside any helper time limit.
		ctx, cancel := context.WithTimeout(context.Background(), firstRunLimit)
		defer cancel()
		firstRun := exec.CommandContext(ctx, fakeBin, "noop")
		firstRun.Env = testfs.EnvWithoutGit()
		if out, err := firstRun.CombinedOutput(); err != nil {
			if ctx.Err() != nil {
				return errors.New("first run of the fake credential helper did not finish within " + firstRunLimit.String())
			}
			return fmt.Errorf("first run of the fake credential helper: %v\n%s", err, out)
		}
		return nil
	}
	startEnv := func() error {
		var err error
		// A failed start is printed with what etcd and kube-apiserver wrote,
		// then started once more with a fresh environment.
		env, cfg, err = envtestlog.Start(func() *envtest.Environment {
			return &envtest.Environment{CRDDirectoryPaths: []string{filepath.Join("testdata", "crds")}}
		}, os.Stdout, os.Stderr)
		if err != nil {
			// The hint mirrors scripts/e2e's exact invocation - keep the two
			// in lockstep so a direct `go test` resolves the same binaries.
			return fmt.Errorf("envtest (run via `make e2e`, which sets KUBEBUILDER_ASSETS; otherwise run "+
				"`go run sigs.k8s.io/controller-runtime/tools/setup-envtest@v0.25.3 use 1.37.0 -p path` and export it): %w", err)
		}
		return nil
	}
	if err := buildAndStartEnv(build, startEnv, stopEnv); err != nil {
		panic(err.Error())
	}

	transport, err := rest.TransportFor(cfg)
	if err != nil {
		panic("building envtest transport: " + err.Error())
	}
	target, err := url.Parse(cfg.Host)
	if err != nil {
		panic("parsing envtest host: " + err.Error())
	}
	proxy = &httputil.ReverseProxy{
		Rewrite:   func(r *httputil.ProxyRequest) { r.SetURL(target) },
		Transport: transport,
	}

	// The global TLS server stays alive for its own narrow job - flipstatus
	// mutates shared envtest state through it (commands_test.go) - but no
	// script's TEST_RANCHER_URL points at it anymore; TestScenarios' Setup
	// gives every script its own facade-wrapped router instead.
	mux := http.NewServeMux()
	mux.Handle("/", newRouter(staticIdentityResolver(shimIdentities)))
	mux.HandleFunc("PUT /_test/status/", handleStatusLever)
	srv := httptest.NewTLSServer(mux)
	shimURL = srv.URL
	shimClient = srv.Client()

	dynCli, err = dynamic.NewForConfig(cfg)
	if err != nil {
		panic("building dynamic client: " + err.Error())
	}
	seedManagementCluster()
	seedNamespaces()
	seedDirectEndpointFixtures()
	seedExtensionFixtures()
	seedAccessRBAC()
	seedCloudCredential()
	seedRoleObjects()
	seedUserObjects()
	seedUserAttributeObjects()
	seedManagementToken()

	restore := testtransport.GuardDefaultTransport()
	finishBrowserOpenCheck := signintest.FailOnBrowserOpen(token.SetDefaultPageOpenerForTest)
	code := m.Run()
	code = testrancher.FailOnWritesWithoutFieldManager(code, os.Stderr)
	code = finishBrowserOpenCheck(code, os.Stderr)
	if err := restore(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		code = 1
	}
	srv.Close()
	stopEnv()
	_ = os.RemoveAll(tmp)
	os.Exit(code)
}

// buildAndStartEnv runs build and startEnv concurrently - they have no data
// dependency on each other, so `make e2e` pays max(build, envtest-start)
// instead of their sum. If either fails, stopEnv runs first when startEnv
// actually succeeded: errgroup.Wait blocks until BOTH goroutines return, so
// envStarted is settled by the time it's read here regardless of which
// goroutine failed. A build failure after envtest already started must
// still stop it - otherwise the etcd/kube-apiserver child processes outlive
// this function.
func buildAndStartEnv(build, startEnv func() error, stopEnv func()) error {
	var envStarted bool
	g := new(errgroup.Group)
	g.Go(build)
	g.Go(func() error {
		if err := startEnv(); err != nil {
			return err
		}
		envStarted = true
		return nil
	})
	if err := g.Wait(); err != nil {
		if envStarted {
			stopEnv()
		}
		return err
	}
	return nil
}

// A build failure racing a slower, successful envtest start
// must still stop envtest, or the goroutine leaks etcd/kube-apiserver
// processes, since env.Stop() is only reachable via the
// sequential path after m.Run(), never on this early-panic path.
func TestBuildAndStartEnvStopsEnvOnBuildFailureAfterEnvStarted(t *testing.T) {
	t.Parallel()
	var stopped bool
	buildErr := errors.New("build failed")

	envRunning := make(chan struct{})
	err := buildAndStartEnv(
		func() error {
			<-envRunning // deterministic: the build fails only after envtest started
			return buildErr
		},
		func() error {
			close(envRunning) // envtest starts successfully, before the failing build
			return nil
		},
		func() { stopped = true },
	)

	require.ErrorIs(t, err, buildErr)
	assert.True(t, stopped, "envtest must be stopped when the build fails after envtest already started")
}

func TestBuildAndStartEnvSkipsStopWhenEnvNeverStarted(t *testing.T) {
	t.Parallel()
	var stopped bool
	envErr := errors.New("envtest failed to start")

	err := buildAndStartEnv(
		func() error { return nil },
		func() error { return envErr },
		func() { stopped = true },
	)

	require.ErrorIs(t, err, envErr)
	assert.False(t, stopped, "there is nothing to stop when envtest itself never started")
}

func TestBuildAndStartEnvNoErrorDoesNotStop(t *testing.T) {
	t.Parallel()
	var stopped bool

	err := buildAndStartEnv(
		func() error { return nil },
		func() error { return nil },
		func() { stopped = true },
	)

	require.NoError(t, err)
	assert.False(t, stopped)
}

// TestRouterValidatesSeedAndFacadeBearersAcrossRevocation proves the
// per-script wiring TestScenarios' Setup builds: a router composed from
// "seed OR this instance's facade.ValidBearer" authorizes both the static
// seed token and a facade-created bearer through the cluster proxy, and stops
// authorizing the created bearer the moment it is revoked.
func TestRouterValidatesSeedAndFacadeBearersAcrossRevocation(t *testing.T) {
	var facade *testrancher.Facade
	router := newRouter(facadeIdentityResolver(shimIdentities, func(tok string) bool {
		return facade != nil && facade.ValidBearer(tok)
	}))
	facade = testrancher.New(testrancher.Options{Fallthrough: router, SeedToken: testToken})
	srv := httptest.NewTLSServer(facade)
	defer srv.Close()
	client := srv.Client()

	const clustersPath = "/k8s/clusters/local/apis/management.cattle.io/v3/clusters"
	getClusters := func(bearer string) int {
		req, err := http.NewRequest(http.MethodGet, srv.URL+clustersPath, nil)
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+bearer)
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}

	assert.Equal(t, http.StatusOK, getClusters(testToken), "the seed token must still authorize through a per-script instance")

	createReq, err := http.NewRequest(http.MethodPost, testrancher.WithFieldManager(http.MethodPost, srv.URL+"/k8s/clusters/local/apis/ext.cattle.io/v1/tokens"),
		strings.NewReader(`{"spec":{}}`))
	require.NoError(t, err)
	createReq.Header.Set("Authorization", "Bearer "+testToken)
	createResp, err := client.Do(createReq)
	require.NoError(t, err)
	defer func() { _ = createResp.Body.Close() }()
	require.Equal(t, http.StatusCreated, createResp.StatusCode)
	var created struct {
		Status struct {
			BearerToken string `json:"bearerToken"`
		}
	}
	require.NoError(t, json.NewDecoder(createResp.Body).Decode(&created))
	require.NotEmpty(t, created.Status.BearerToken)

	assert.Equal(t, http.StatusOK, getClusters(created.Status.BearerToken), "a facade-created bearer must authorize")

	delReq, err := http.NewRequest(http.MethodDelete, srv.URL+"/k8s/clusters/local/apis/ext.cattle.io/v1/tokens/fac-token-1", nil)
	require.NoError(t, err)
	delReq.Header.Set("Authorization", "Bearer "+testToken)
	delResp, err := client.Do(delReq)
	require.NoError(t, err)
	defer func() { _ = delResp.Body.Close() }()
	require.Equal(t, http.StatusOK, delResp.StatusCode)

	assert.Equal(t, http.StatusUnauthorized, getClusters(created.Status.BearerToken), "the same bearer must 401 at the proxy after revocation")
}

// TestSeedBearerHasOneOwner asserts the facade and the cluster proxy behind
// it name one owner for the seed bearer, as Rancher names one for every
// token: a SelfSubjectReview through the proxy answers the user the token
// creates name as owner, so a login that records the review's answer and
// the exec plugin's check of a create agree. The seed bearer also keeps
// the right to revoke another owner's token.
func TestSeedBearerHasOneOwner(t *testing.T) {
	var facade *testrancher.Facade
	router := newRouter(facadeIdentityResolver(shimIdentities, func(tok string) bool {
		return facade != nil && facade.ValidBearer(tok)
	}))
	facade = testrancher.New(testrancher.Options{Fallthrough: router, SeedToken: testToken,
		Users: []testrancher.User{{Name: "carol", Password: "pw-carol", UserID: "user-carol"}}})
	srv := httptest.NewTLSServer(facade)
	defer srv.Close()
	client := srv.Client()

	post := func(path, bearer, body string) (int, []byte) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, testrancher.WithFieldManager(http.MethodPost, srv.URL+path), strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, b
	}

	status, body := post("/k8s/clusters/local"+selfSubjectReviewPath, testToken, `{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	var review struct {
		Status struct {
			UserInfo struct {
				Username string `json:"username"`
			} `json:"userInfo"`
		} `json:"status"`
	}
	require.NoError(t, json.Unmarshal(body, &review))
	owner, ok := facade.BearerOwner(testToken)
	require.True(t, ok)
	assert.Equal(t, review.Status.UserInfo.Username, owner, "the review and the facade name one owner for the seed bearer")

	status, body = post("/k8s/clusters/local/apis/ext.cattle.io/v1/tokens", testToken, `{"spec":{}}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	var created struct {
		Spec struct {
			UserID string `json:"userID"`
		} `json:"spec"`
	}
	require.NoError(t, json.Unmarshal(body, &created))
	assert.Equal(t, owner, created.Spec.UserID, "a create with the seed bearer names that owner")

	// carol's own token, revoked with the seed bearer.
	status, body = post("/v1-public/login", "", `{"type":"localProvider","username":"carol","password":"pw-carol","responseType":"json"}`)
	require.Equal(t, http.StatusCreated, status, string(body))
	var login struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(body, &login))
	require.NotEmpty(t, login.ID)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, srv.URL+"/k8s/clusters/local/apis/management.cattle.io/v3/tokens/"+login.ID, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusOK, resp.StatusCode, "the seed bearer revokes another owner's token")
}

// stubBrowserLaunchers puts stub open and xdg-open programs, the launchers
// the binary starts to open a sign-in page on macOS and Linux, in a directory
// of the scenario, first on its PATH. Each appends its arguments to a file
// and exits 1, and the end of the scenario fails when the file is not empty:
// a scenario that opens a page in a browser fails and never starts one. The
// in-process commands of this package are covered by the TestMain check of
// the default opener. Windows opens a page through ShellExecute, which needs
// no program on the PATH. The stubs would not see it there, and none are
// written.
func stubBrowserLaunchers(e *testscript.Env) error {
	if testfs.OnWindows() {
		return nil
	}
	dir := filepath.Join(e.WorkDir, ".browser-launchers")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	const stub = "#!/bin/sh\nprintf '%s\\n' \"${0##*/} $*\" >> \"$(dirname \"$0\")/calls\"\nexit 1\n"
	for _, name := range []string{"open", "xdg-open"} {
		if err := testfs.WriteExecutableFile(filepath.Join(dir, name), []byte(stub)); err != nil {
			return err
		}
	}
	e.Setenv("PATH", dir+string(os.PathListSeparator)+e.Getenv("PATH"))
	e.Defer(func() {
		calls, err := os.ReadFile(filepath.Join(dir, "calls"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			e.T().Fatal(err)
		}
		if len(bytes.TrimSpace(calls)) > 0 {
			e.T().Fatal("the scenario started a browser launcher:\n" + string(calls))
		}
	})
	return nil
}

func TestScenarios(t *testing.T) {
	resetWaitRequests()
	// Registered before testscript.Run: a cleanup runs after the parallel
	// subtests end, so every wait request of the scripts has been checked.
	t.Cleanup(func() {
		assert.Empty(t, recordedWaitViolations(), "a wait request broke a rule of the shim's request hook")
	})
	testscript.Run(t, testscript.Params{
		Dir: "scripts",
		Setup: func(e *testscript.Env) error {
			e.Setenv("PATH", filepath.Dir(binPath)+string(os.PathListSeparator)+e.Getenv("PATH"))
			if err := stubBrowserLaunchers(e); err != nil {
				return err
			}

			// go-internal v1.14.1 names workdirs "script-<name>"
			// (testscript.go:453); "<name>" is the txtar base name. Failing
			// loudly on a mismatch (rather than silently defaulting to
			// non-legacy) means a future testscript upgrade that changes
			// this naming breaks Setup immediately instead of quietly
			// running every script non-legacy.
			scriptName := strings.TrimPrefix(filepath.Base(e.WorkDir), "script-")
			if _, err := os.Stat(filepath.Join("scripts", scriptName+".txtar")); err != nil {
				return fmt.Errorf("deriving script name from WorkDir %q: no scripts/%s.txtar: %w", e.WorkDir, scriptName, err)
			}

			// facade is assigned below, after router is built: validBearer
			// only runs once real requests arrive, well after Setup returns,
			// so the forward reference is safe.
			var facade *testrancher.Facade
			resolve := facadeIdentityResolver(shimIdentities, func(t string) bool {
				return facade != nil && facade.ValidBearer(t)
			})
			router := newRouter(resolve)
			// The identity-provider stub lives on its own TLS origin so the
			// binary must reach it with the operating system trust store, not
			// the Rancher CA it was given: the same split a self-signed
			// Rancher and a public provider present.
			idpSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				facade.IdPHandler().ServeHTTP(w, r)
			}))
			// A distinct certificate: every httptest TLS server otherwise
			// presents the same built-in one, and RANCHER_CLI_CACERT would
			// trust the IdP by accident, hiding a pin leak.
			idpCert, idpCertPEM, err := testrancher.LoopbackTLSCertificate()
			if err != nil {
				return err
			}
			idpSrv.TLS = &tls.Config{Certificates: []tls.Certificate{idpCert}}
			idpSrv.StartTLS()
			e.Defer(idpSrv.Close)
			opts := testrancher.Options{
				Fallthrough:         normanTokenRoute(router),
				Legacy:              legacyScripts[scriptName],
				SeedToken:           testToken,
				EnableIdP:           true,
				IdPURL:              idpSrv.URL,
				ClusterVisibility:   clusterVisibility(resolve),
				LocalManagementGate: localManagementGate(resolve),
				UserAttributeAccess: userAttributeAccess(resolve), UserAttributeObjects: storedUserAttributes,
				ClusterObject:       storedCluster,
				ProjectVisibility:   projectVisibility(resolve),
				NamespaceVisibility: namespaceVisibility(resolve),
			}
			if adjust := scriptOptions[scriptName]; adjust != nil {
				adjust(&opts)
			}
			facade = testrancher.New(opts)
			if check := scriptChecks[scriptName]; check != nil {
				e.Defer(func() {
					if scriptSkipped(e.T()) {
						return
					}
					check(e.T(), facade)
				})
			}
			facadeSrv := httptest.NewTLSServer(facade)
			e.Defer(facadeSrv.Close)
			// client-go's exec-credential plugin (kubectl, `rancher auth
			// get-token`) refuses to wire in exec auth over a plaintext
			// http:// server (the same credential-hygiene rule that keeps
			// bearer tokens off http), so the facade must be TLS and scripts
			// must be able to trust it. Scripts get this as INLINE PEM, not
			// a file path: config.Effective's CA and kube.RESTConfig
			// consume eff.CA as raw PEM bytes directly (only auth
			// get-token's and kubeconfig's own --cacert handling resolve a
			// path via ResolveCA), so a path here would break every other
			// command.
			facadeCACertPEM := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: facadeSrv.Certificate().Raw}))

			e.Setenv("TEST_RANCHER_URL", facadeSrv.URL)
			e.Setenv("TEST_RANCHER_TOKEN", testToken)
			e.Setenv("TEST_RANCHER_CACERT", facadeCACertPEM)
			// Global CA trust for every script (env-only and config-flow alike):
			// RANCHER_CLI_CACERT is env-effective everywhere Effective() is consulted,
			// and it connects auth login, auth get-token and the legacy token shim
			// and is the CA `rancher kubeconfig` embeds. A script that tests the
			// CA saved on a server entry clears it with `env RANCHER_CLI_CACERT=`.
			e.Setenv("RANCHER_CLI_CACERT", facadeCACertPEM)
			e.Setenv("RANCHER_CLI_CONFIG_DIR", filepath.Join(e.WorkDir, "rancher-config"))
			// credstore-pin.txtar clears this itself as its first
			// line (`env RANCHER_CLI_CREDENTIAL_STORE=`) - testscript.Env carries
			// no script name, so the exemption lives in the script.
			e.Setenv("RANCHER_CLI_CREDENTIAL_STORE", "file")
			// Recording is off for every script; a script that tests it sets
			// the variable itself.
			e.Setenv("RANCHER_CLI_TELEMETRY", "false")
			// Go reads SSL_CERT_FILE into the system pool on every platform
			// (darwin and windows since Go 1.27). Written per script so
			// concurrent scripts never share a file.
			idpCAFile := filepath.Join(e.WorkDir, "idp-ca.pem")
			if err := os.WriteFile(idpCAFile, []byte(idpCertPEM), 0o600); err != nil {
				return err
			}
			e.Setenv("SSL_CERT_FILE", idpCAFile)
			return nil
		},
		Condition: func(cond string) (bool, error) {
			if cond == "kubectl" {
				_, err := exec.LookPath("kubectl")
				return err == nil, nil
			}
			return false, fmt.Errorf("unknown condition %q", cond)
		},
		Cmds: map[string]func(ts *testscript.TestScript, neg bool, args []string){
			"jsonquery":                 cmdJSONQuery,
			"jsonvalue":                 cmdJSONValue,
			"waitwatchopen":             cmdWaitWatchOpen,
			"shimwaits":                 cmdShimWaits,
			"pathmatch":                 cmdPathmatch,
			"flipstatus":                cmdFlipStatus,
			"rawget":                    cmdRawGet,
			"seedexeccache":             cmdSeedExecCache,
			"seedkubectllogin":          cmdSeedKubectlLogin,
			"seedprofilelogin":          cmdSeedProfileLogin,
			"seedlegacytoken":           cmdSeedLegacyToken,
			"seedobj":                   cmdSeedObj,
			"jsonget":                   cmdJSONGet,
			"jsonsame":                  cmdJSONSame,
			"setenvfrom":                cmdSetenvFrom,
			"waitobj":                   cmdWaitObj,
			"appactions":                cmdAppActions,
			"appoutcome":                cmdAppOutcome,
			"appupgradeactions":         cmdAppUpgradeActions,
			"extensionactions":          cmdExtensionActions,
			"extensionupgradeactions":   cmdExtensionUpgradeActions,
			"extensionuninstallactions": cmdExtensionUninstallActions,
		},
	})
}

// seedManagementCluster creates the management cluster c-test so
// ResolveCluster's name-or-id paths work with the display name "testcluster".
func seedManagementCluster() {
	gvr := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "clusters"}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3",
		"kind":       "Cluster",
		"metadata":   map[string]any{"name": "c-test"},
		"spec":       map[string]any{"displayName": "testcluster"},
	}}
	if _, err := dynCli.Resource(gvr).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
		panic("seeding management cluster c-test: " + err.Error())
	}
}

// seedExtensionFixtures creates the namespace cattle-ui-plugin-system and the
// uiextension Feature turned on, which every extension script reads. Global
// and one-time: no script turns the Feature off or deletes the namespace, as
// the scripts run in parallel against one apiserver.
func seedExtensionFixtures() {
	create := func(gvr schema.GroupVersionResource, obj map[string]any) {
		_, err := dynCli.Resource(gvr).Create(context.Background(), &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{})
		if err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
			panic(fmt.Sprintf("seeding %s: %v", gvr.Resource, err))
		}
	}
	create(schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}, map[string]any{
		"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "cattle-ui-plugin-system"},
	})
	create(schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "features"}, map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "Feature",
		"metadata": map[string]any{"name": "uiextension"}, "spec": map[string]any{"value": true},
	})
}

// seedDirectEndpointFixtures creates the management objects the kubeconfig
// scenario reads for the Authorized Cluster Endpoint: three clusters with
// the endpoint enabled (one with an fqdn, one with control-plane nodes in
// its namespace, one with neither), the management Nodes of the second, and
// the multi-cluster-management Feature switched on. c-test stays without
// the endpoint: logs-target.txtar asserts that. Global and one-time, like
// every fixture shared across the parallel scripts.
func seedDirectEndpointFixtures() {
	clusters := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "clusters"}
	nodes := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "nodes"}
	features := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "features"}
	create := func(gvr schema.GroupVersionResource, ns string, obj map[string]any, status map[string]any) {
		u := &unstructured.Unstructured{Object: obj}
		created, err := dynCli.Resource(gvr).Namespace(ns).Create(context.Background(), u, metav1.CreateOptions{})
		if err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
			panic(fmt.Sprintf("seeding %s %s: %v", gvr.Resource, u.GetName(), err))
		}
		if status == nil {
			return
		}
		created.Object["status"] = status
		if _, err := dynCli.Resource(gvr).Namespace(ns).UpdateStatus(context.Background(), created, metav1.UpdateOptions{}); err != nil {
			panic(fmt.Sprintf("seeding %s %s status: %v", gvr.Resource, u.GetName(), err))
		}
	}
	cluster := func(id, display string, endpoint map[string]any) map[string]any {
		return map[string]any{
			"apiVersion": "management.cattle.io/v3", "kind": "Cluster",
			"metadata": map[string]any{"name": id},
			"spec":     map[string]any{"displayName": display, "localClusterAuthEndpoint": endpoint},
		}
	}
	create(clusters, "", cluster("c-ace-fqdn", "acefqdn", map[string]any{"enabled": true, "fqdn": "ace.example.test", "caCerts": directEndpointCAPEM}), nil)
	create(clusters, "", cluster("c-ace-nodes", "acenodes", map[string]any{"enabled": true}), map[string]any{"caCert": base64.StdEncoding.EncodeToString([]byte(directEndpointCAPEM))})
	create(clusters, "", cluster("c-ace-empty", "aceempty", map[string]any{"enabled": true}), nil)
	node := func(name, hostname string, controlPlane, ready bool, ip string) {
		readyStatus := "False"
		if ready {
			readyStatus = "True"
		}
		create(nodes, "c-ace-nodes", map[string]any{
			"apiVersion": "management.cattle.io/v3", "kind": "Node",
			"metadata": map[string]any{"name": name, "namespace": "c-ace-nodes"},
			"spec":     map[string]any{"controlPlane": controlPlane, "worker": !controlPlane, "requestedHostname": hostname},
		}, map[string]any{"internalNodeStatus": map[string]any{
			"addresses":  []any{map[string]any{"type": "InternalIP", "address": ip}},
			"conditions": []any{map[string]any{"type": "Ready", "status": readyStatus}},
		}})
	}
	node("m-cp1", "c-ace-nodes-cp1", true, false, "10.0.0.1")
	node("m-cp2", "c-ace-nodes-cp2", true, true, "10.0.0.2")
	node("m-w1", "c-ace-nodes-w1", false, true, "10.0.0.9")
	create(features, "", map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "Feature",
		"metadata": map[string]any{"name": "multi-cluster-management"},
		"spec":     map[string]any{"value": true},
	}, nil)
}

// directEndpointCAPEM is the certificate the fixture endpoints trust; the
// scenario asserts it is carried, never that it verifies anything.
const directEndpointCAPEM = `-----BEGIN CERTIFICATE-----
MIIBdzCCAR2gAwIBAgIUKr65J82c+1SqibViZ5cGxxIfrcgwCgYIKoZIzj0EAwIw
ETEPMA0GA1UEAwwGYWNlLWNhMB4XDTI2MDkwODA0NTYzNVoXDTM2MDkwNTA0NTYz
NVowETEPMA0GA1UEAwwGYWNlLWNhMFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAE
jn3wmG0sXQW1AkCIn0qaQK0seOW4x/7wEt3bf1SFXzII6bhfwbX5oHLSVww/SR/D
93zvzJfwMwhlixB6Tyc8y6NTMFEwHQYDVR0OBBYEFM5WVeOdyCfPT3tUqdpHB2RS
rcWMMB8GA1UdIwQYMBaAFM5WVeOdyCfPT3tUqdpHB2RSrcWMMA8GA1UdEwEB/wQF
MAMBAf8wCgYIKoZIzj0EAwIDSAAwRQIgRxKTqdpB9fbVb/NudK7izP+EeBcR/Ala
xTcaSBkjD+QCIQCer+Qsv1FU0Wm7T/W+ZaAIOos95Ps3Kt62v9A1srSvgQ==
-----END CERTIFICATE-----
`

// seedNamespaces creates the namespaces scripts rely on beyond envtest's
// auto-created "default". "c-test" is required too: management.cattle.io
// kinds namespaced by cluster id (project, clusterroletemplatebinding) need
// the namespace object to exist before a namespaced create succeeds.
// "team-b" is the access suite's second project member, where a different
// subject holds a different rule, so a --project rollup mixes decisions.
// "cattle-system" is seeded here (not per-script) because the logs and
// support-bundle target tables both hardcode it, and per-script creation
// races across scripts sharing this one apiserver. "cattle-global-data" is
// the cloud-credential namespace (seedCloudCredential's Secret lives
// there) - seeded here for the same reason. "cattle-local-user-passwords" is
// where `create user` writes the backing password Secret.
func seedNamespaces() {
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	for _, name := range []string{"fleet-default", "team-a", "team-b", "team-c", "c-test", "c-test-p-explain", "c-test-p-explain2", "c-ace-fqdn", "c-ace-nodes", "c-ace-empty", "cattle-system", "cattle-global-data", "cattle-local-user-passwords"} {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Namespace",
			"metadata":   map[string]any{"name": name},
		}}
		if _, err := dynCli.Resource(gvr).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
			panic("seeding namespace " + name + ": " + err.Error())
		}
	}
}

// seedCloudCredential creates the fixture cloud-credential Secrets in
// cattle-global-data - global and one-time: `create cluster`'s node-driver e2e
// scenarios select --cloud-credential by id, and a per-script Setup
// creating these same fixtures would race AlreadyExists across every script
// sharing this one envtest apiserver. cc-e2etest ("e2e-cred") carries the
// amazonec2 driver key; cc-e2edo ("e2e-do-cred") the digitalocean one, so the
// machine-config two-step flow pairs a DO config with a DO credential. The data
// key/value mirror cloudcred.go's driver-detection contract
// (<driver>credentialConfig-<key>); "ZHVtbXk=" is the base64 encoding of
// "dummy" - ResolveCloudCredential never reads a data VALUE, so the content is
// an arbitrary placeholder.
func seedCloudCredential() {
	gvr := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
	for _, cred := range []struct {
		name    string
		display string
		dataKey string
	}{
		{"cc-e2etest", "e2e-cred", "amazonec2credentialConfig-accessKey"},
		{"cc-e2edo", "e2e-do-cred", "digitaloceancredentialConfig-accessToken"},
	} {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Secret",
			"metadata": map[string]any{
				"name":        cred.name,
				"namespace":   "cattle-global-data",
				"annotations": map[string]any{"field.cattle.io/name": cred.display},
			},
			"data": map[string]any{cred.dataKey: "ZHVtbXk="},
		}}
		if _, err := dynCli.Resource(gvr).Namespace("cattle-global-data").Create(context.Background(), obj, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
			panic("seeding cloud credential secret " + cred.name + ": " + err.Error())
		}
	}
}

// seedRoleObjects creates deterministic RoleTemplate and GlobalRole fixtures
// for role completion e2e rows. RoleTemplates carry a top-level "context"
// field (cluster-scoped CRD with x-kubernetes-preserve-unknown-fields: true
// at root, so the field is retained). GlobalRole is cluster-scoped with no
// context field - the role source lists them by name alone.
func seedRoleObjects() {
	rtGVR := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "roletemplates"}
	for _, rt := range []struct {
		name    string
		context string
	}{
		{"e2e-project-role", "project"},
		{"e2e-cluster-role", "cluster"},
		// project-member and cluster-member are the canonical role names used
		// by project-members.txtar; seeded so grant's role pre-flight passes.
		{"project-member", "project"},
		{"cluster-member", "cluster"},
	} {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "management.cattle.io/v3",
			"kind":       "RoleTemplate",
			"metadata":   map[string]any{"name": rt.name},
			"context":    rt.context,
		}}
		if _, err := dynCli.Resource(rtGVR).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
			panic("seeding roletemplate " + rt.name + ": " + err.Error())
		}
	}

	grGVR := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "globalroles"}
	grObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3",
		"kind":       "GlobalRole",
		"metadata":   map[string]any{"name": "e2e-global-role"},
		// explain follows a GlobalRole's inheritedClusterRoles to the
		// RoleTemplates behind a GlobalRoleBinding's downstream access.
		"inheritedClusterRoles": []any{"cluster-member"},
	}}
	if _, err := dynCli.Resource(grGVR).Create(context.Background(), grObj, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
		panic("seeding globalrole e2e-global-role: " + err.Error())
	}
	// The one role the server marks as a default for new users: create user
	// binds it when --global-role is not given. Its rules allow creating
	// tokens, as the built-in user role's do.
	defaultGR := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion":     "management.cattle.io/v3",
		"kind":           "GlobalRole",
		"metadata":       map[string]any{"name": "e2e-default-global-role"},
		"newUserDefault": true,
		"rules": []any{map[string]any{
			"apiGroups": []any{"ext.cattle.io"},
			"resources": []any{"tokens"},
			"verbs":     []any{"create"},
		}},
	}}
	if _, err := dynCli.Resource(grGVR).Create(context.Background(), defaultGR, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
		panic("seeding globalrole e2e-default-global-role: " + err.Error())
	}
	grbGVR := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "globalrolebindings"}
	grbObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion":     "management.cattle.io/v3",
		"kind":           "GlobalRoleBinding",
		"metadata":       map[string]any{"name": "e2e-grb-admin"},
		"userName":       "e2e-admin",
		"globalRoleName": "e2e-global-role",
	}}
	if _, err := dynCli.Resource(grbGVR).Create(context.Background(), grbObj, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
		panic("seeding globalrolebinding e2e-grb-admin: " + err.Error())
	}
}

// seedUserObjects creates deterministic User fixtures for subject completion
// e2e rows. Usernames are prefixed with "e2e-compl-" to avoid collisions with
// the per-script u-alice fixture in project-members.txtar (displayName: alice).
// principalIds use the local:// prefix so they are not treated as system users.
func seedUserObjects() {
	userGVR := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "users"}
	for _, u := range []struct {
		id       string
		username string
	}{
		{"e2e-compl-u1", "e2e-compl-user1"},
		{"e2e-compl-u2", "e2e-compl-user2"},
	} {
		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion":   "management.cattle.io/v3",
			"kind":         "User",
			"metadata":     map[string]any{"name": u.id},
			"username":     u.username,
			"principalIds": []any{"local://" + u.id},
		}}
		if _, err := dynCli.Resource(userGVR).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
			panic("seeding user " + u.id + ": " + err.Error())
		}
	}
}

// seedUserAttributeObjects creates a UserAttribute fixture for
// inspect-user.txtar: UserAttribute carries no kind-table row (it is an
// enrichment source, not an operator-facing resource - `create resource -f`
// cannot address it), so it is seeded here directly like the role and user
// fixtures above. One group principal under one provider is enough for the
// composite's groups section and its held-bindings group matching to have
// something to read.
func seedUserAttributeObjects() {
	gvr := userAttributesGVR
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "management.cattle.io/v3",
		"kind":       "UserAttribute",
		"metadata":   map[string]any{"name": "u-bob"},
		"GroupPrincipals": map[string]any{
			"okta": map[string]any{
				"Items": []any{
					map[string]any{
						"metadata":    map[string]any{"name": "okta_group://eng"},
						"displayName": "Engineering",
					},
				},
			},
		},
	}}
	if _, err := dynCli.Resource(gvr).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
		panic("seeding userattribute u-bob: " + err.Error())
	}
}

// seedManagementToken creates the management.cattle.io/v3 Token whose name
// matches the harness credential id ("e2e" - the id portion of
// testToken "e2e:secret"). auth status does not read it: normanTokenRoute
// answers its read through Rancher's Norman token API. Seeding it globally (rather than per-script) lets
// management-token.txtar's session-guard test rely on it without its own
// seedobj call racing other scripts on the shared apiserver.
func seedManagementToken() {
	gvr := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "tokens"}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion":   "management.cattle.io/v3",
		"kind":         "Token",
		"metadata":     map[string]any{"name": "e2e"},
		"userId":       "u-session",
		"authProvider": "local",
	}}
	if _, err := dynCli.Resource(gvr).Create(context.Background(), obj, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
		panic("seeding management token e2e: " + err.Error())
	}
}

// seedAccessRBAC creates what the access scenarios ask the real authorizer
// about. The shim impersonates every caller now, so the harness admin is a
// named user rather than envtest's certificate identity and needs its
// cluster-admin binding here; the rest are the narrow grants the scenarios
// turn into allowed and denied answers, deliberately scoped so no identity
// is credited with more than the one rule under test. It also labels team-a
// and team-b into project p-e2e and creates the management-plane User and
// Project objects `--as` and `--project` resolve against.
func seedAccessRBAC() {
	rbacGVR := func(resource string) schema.GroupVersionResource {
		return schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: resource}
	}
	create := func(gvr schema.GroupVersionResource, namespace string, obj map[string]any) {
		u := &unstructured.Unstructured{Object: obj}
		if _, err := dynCli.Resource(gvr).Namespace(namespace).Create(context.Background(), u, metav1.CreateOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
			panic("seeding access rbac " + gvr.Resource + " " + u.GetName() + ": " + err.Error())
		}
	}
	rule := func(apiGroup string, resources []string, verbs []string) map[string]any {
		return map[string]any{
			"apiGroups": []any{apiGroup},
			"resources": toAny(resources),
			"verbs":     toAny(verbs),
		}
	}
	rules := func(apiGroup string, resources []string, verbs []string) []any {
		return []any{rule(apiGroup, resources, verbs)}
	}
	roleRef := func(kind, name string) map[string]any {
		return map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": kind, "name": name}
	}
	subject := func(kind, name string) []any {
		return []any{map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": kind, "name": name}}
	}

	// The impersonated harness admin: every existing scenario runs as this
	// identity, so it must hold what envtest's certificate identity did.
	create(rbacGVR("clusterrolebindings"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding",
		"metadata": map[string]any{"name": "e2e-admin", "annotations": map[string]any{
			"authz.cluster.cattle.io/globalrolebinding": "e2e-grb-admin",
			"authz.cluster.cattle.io/globalrole":        "e2e-global-role",
		}},
		"roleRef":  roleRef("ClusterRole", "cluster-admin"),
		"subjects": subject("User", "e2e-admin"),
	})
	// Every Rancher user may list clusters on the management plane - the
	// proxy, not RBAC, decides which of them it will route to. `--cluster
	// testcluster` resolves a display name through that list before any
	// access question is asked, so a non-admin caller reaching the proxy's
	// refusal at all depends on this grant.
	create(rbacGVR("clusterroles"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
		"metadata": map[string]any{"name": "e2e-cluster-lister"},
		"rules":    rules("management.cattle.io", []string{"clusters"}, []string{"get", "list"}),
	})
	create(rbacGVR("clusterrolebindings"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding",
		"metadata": map[string]any{"name": "e2e-cluster-lister"},
		"roleRef":  roleRef("ClusterRole", "e2e-cluster-lister"),
		"subjects": []any{
			map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "User", "name": "e2e-std"},
			map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "User", "name": "e2e-nocluster"},
		},
	})
	// The namespaces rule is bound only through the team-a RoleBinding
	// below, so it authorizes a read of team-a and no other namespace: the
	// scope resolver reads the namespace before it asks anything about it.
	create(rbacGVR("clusterroles"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
		"metadata": map[string]any{"name": "e2e-pod-reader"},
		"rules": []any{
			rule("", []string{"pods"}, []string{"get", "list"}),
			rule("", []string{"namespaces"}, []string{"get"}),
		},
	})
	create(rbacGVR("rolebindings"), "team-a", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": "e2e-std-pods", "namespace": "team-a"},
		"roleRef":  roleRef("ClusterRole", "e2e-pod-reader"),
		"subjects": subject("User", "e2e-std"),
	})
	// One resource in one namespace for system:authenticated: a cluster-wide
	// view grant would credit every authenticated identity with pods
	// everywhere and erase both the team-b denial and the mixed rollup.
	create(rbacGVR("roles"), "team-a", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role",
		"metadata": map[string]any{"name": "e2e-authenticated-deployments", "namespace": "team-a"},
		"rules":    rules("apps", []string{"deployments"}, []string{"get"}),
	})
	create(rbacGVR("rolebindings"), "team-a", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": "e2e-authenticated-deployments", "namespace": "team-a"},
		"roleRef":  roleRef("Role", "e2e-authenticated-deployments"),
		"subjects": subject("Group", "system:authenticated"),
	})
	create(rbacGVR("roles"), "team-a", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role",
		"metadata": map[string]any{"name": "e2e-ci-configmaps", "namespace": "team-a"},
		"rules":    rules("", []string{"configmaps"}, []string{"get"}),
	})
	create(rbacGVR("rolebindings"), "team-a", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": "e2e-ci-configmaps", "namespace": "team-a"},
		"roleRef":  roleRef("Role", "e2e-ci-configmaps"),
		"subjects": subject("Group", "system:serviceaccounts:team-a"),
	})
	create(rbacGVR("roles"), "team-b", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role",
		"metadata": map[string]any{"name": "e2e-team-b-secrets", "namespace": "team-b"},
		"rules":    rules("", []string{"secrets"}, []string{"get"}),
	})
	create(rbacGVR("rolebindings"), "team-b", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": "e2e-team-b-secrets", "namespace": "team-b"},
		"roleRef":  roleRef("Role", "e2e-team-b-secrets"),
		"subjects": subject("User", "e2e-compl-u1"),
	})

	// who-can's two remaining candidate shapes, both in team-b: a group
	// principal (Rancher's UserAttribute cache names u-bob as a member of
	// okta_group://eng, so the group row lists a known member) and a
	// username with no Rancher User (asked with system:authenticated only:
	// an allowed answer is definite, a denied one is unknown).
	create(rbacGVR("roles"), "team-b", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "Role",
		"metadata": map[string]any{"name": "e2e-eng-configmaps", "namespace": "team-b"},
		"rules":    rules("", []string{"configmaps"}, []string{"get"}),
	})
	create(rbacGVR("rolebindings"), "team-b", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": "e2e-eng-configmaps", "namespace": "team-b"},
		"roleRef":  roleRef("Role", "e2e-eng-configmaps"),
		"subjects": subject("Group", "okta_group://eng"),
	})
	create(rbacGVR("rolebindings"), "team-b", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": "e2e-external-secrets", "namespace": "team-b"},
		"roleRef":  roleRef("Role", "e2e-team-b-secrets"),
		"subjects": subject("User", "oidc-external@corp"),
	})
	// explain's fixtures live in team-c and two PRTB namespaces of their
	// own so no other scenario's rules or member lists change: e2e-std
	// holds delete on pods in team-c through a
	// RoleBinding Rancher would have written for a ProjectRoleTemplateBinding
	// (classic label grammar), get on nodes through a ClusterRoleBinding of
	// the aggregation grammar owned by a ClusterRoleTemplateBinding, and get
	// on namespaces through a ClusterRoleBinding whose aggregation key is the
	// one every project's creator binding shares; the role names the
	// project, which is how the shared key is narrowed.
	mgmt := func(resource string) schema.GroupVersionResource {
		return schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: resource}
	}
	create(rbacGVR("clusterroles"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
		"metadata": map[string]any{"name": "e2e-explain-promoted"},
		"rules":    rules("", []string{"pods"}, []string{"get", "list", "delete"}),
	})
	create(rbacGVR("rolebindings"), "team-c", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": "e2e-explain-rb", "namespace": "team-c",
			"labels": map[string]any{"authz.cluster.cattle.io/rtb-owner-updated": "c-test-p-explain_e2e-explain-prtb"}},
		"roleRef":  roleRef("ClusterRole", "e2e-explain-promoted"),
		"subjects": subject("User", "e2e-std"),
	})
	create(mgmt("projectroletemplatebindings"), "c-test-p-explain", map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "ProjectRoleTemplateBinding",
		"metadata":         map[string]any{"name": "e2e-explain-prtb", "namespace": "c-test-p-explain"},
		"userName":         "e2e-std",
		"roleTemplateName": "project-member",
		"projectName":      "c-test:p-explain",
	})
	// The project member the access projects scenario logs in as: it may
	// get its project's one namespace (what Rancher grants members) and
	// nothing else, so its own run answers visibility and no membership.
	create(rbacGVR("rolebindings"), "team-c", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "RoleBinding",
		"metadata": map[string]any{"name": "e2e-member-namespace", "namespace": "team-c"},
		"roleRef":  roleRef("ClusterRole", "e2e-pod-reader"),
		"subjects": subject("User", "e2e-member"),
	})
	create(mgmt("projectroletemplatebindings"), "c-test-p-explain", map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "ProjectRoleTemplateBinding",
		"metadata":         map[string]any{"name": "e2e-member-prtb", "namespace": "c-test-p-explain"},
		"userName":         "e2e-member",
		"roleTemplateName": "project-member",
		"projectName":      "c-test:p-explain",
	})
	// The aggregator carries the recorded structure: the clusterrole-owner
	// and aggregation labels, and an aggregationRule selecting the roles
	// labelled aggregates: cluster-member. envtest runs no aggregation
	// controller, so the aggregator also carries the rule it would
	// aggregate (as Rancher's own aggregator does on a real server).
	create(rbacGVR("clusterroles"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
		"metadata": map[string]any{"name": "e2e-explain-cluster-member", "labels": map[string]any{
			"authz.cluster.cattle.io/clusterrole-owner":     "cluster-member",
			"management.cattle.io/aggregates":               "cluster-member",
			"management.cattle.io/roletemplate-aggregation": "true",
		}},
		"rules": rules("", []string{"nodes"}, []string{"get"}),
	})
	create(rbacGVR("clusterroles"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
		"metadata": map[string]any{"name": "e2e-explain-nodes-aggregator", "labels": map[string]any{
			"authz.cluster.cattle.io/clusterrole-owner":     "cluster-member",
			"management.cattle.io/aggregates":               "e2e-explain-nodes-aggregator",
			"management.cattle.io/roletemplate-aggregation": "true",
		}},
		"aggregationRule": map[string]any{"clusterRoleSelectors": []any{
			map[string]any{"matchLabels": map[string]any{"management.cattle.io/aggregates": "cluster-member"}},
		}},
		"rules": rules("", []string{"nodes"}, []string{"get"}),
	})
	create(rbacGVR("clusterrolebindings"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding",
		"metadata": map[string]any{"name": "e2e-explain-agg-crb", "labels": map[string]any{
			"management.cattle.io/roletemplate-aggregation":       "true",
			"authz.cluster.cattle.io/crtb-owner-e2e-explain-crtb": "true",
		}},
		"roleRef":  roleRef("ClusterRole", "e2e-explain-nodes-aggregator"),
		"subjects": subject("User", "e2e-std"),
	})
	create(mgmt("clusterroletemplatebindings"), "c-test", map[string]any{
		"apiVersion": "management.cattle.io/v3", "kind": "ClusterRoleTemplateBinding",
		"metadata":         map[string]any{"name": "e2e-explain-crtb", "namespace": "c-test"},
		"userName":         "e2e-std",
		"roleTemplateName": "cluster-member",
		"clusterName":      "c-test",
	})
	create(rbacGVR("clusterroles"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
		"metadata": map[string]any{"name": "p-explain-namespaces-edit"},
		"rules":    rules("", []string{"namespaces"}, []string{"get"}),
	})
	create(rbacGVR("clusterrolebindings"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding",
		"metadata": map[string]any{"name": "e2e-explain-shared-crb", "labels": map[string]any{
			"management.cattle.io/roletemplate-aggregation":            "true",
			"authz.cluster.cattle.io/prtb-owner-creator-project-owner": "true",
		}},
		"roleRef":  roleRef("ClusterRole", "p-explain-namespaces-edit"),
		"subjects": subject("User", "e2e-std"),
	})
	for _, project := range []string{"p-explain", "p-explain2"} {
		create(mgmt("projectroletemplatebindings"), "c-test-"+project, map[string]any{
			"apiVersion": "management.cattle.io/v3", "kind": "ProjectRoleTemplateBinding",
			"metadata":         map[string]any{"name": "creator-project-owner", "namespace": "c-test-" + project},
			"userName":         "e2e-std",
			"roleTemplateName": "project-member",
			"projectName":      "c-test:" + project,
		})
	}
	// A Rancher user may read the management bindings that name it; the
	// shim grants e2e-std what Rancher grants every user, so the
	// held-bindings fallback has something to show when the downstream
	// refuses its RBAC objects.
	create(rbacGVR("clusterroles"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
		"metadata": map[string]any{"name": "e2e-explain-mgmt-reader"},
		"rules":    rules("management.cattle.io", []string{"clusterroletemplatebindings", "projectroletemplatebindings", "roletemplates"}, []string{"get", "list"}),
	})
	create(rbacGVR("clusterrolebindings"), "", map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRoleBinding",
		"metadata": map[string]any{"name": "e2e-explain-mgmt-reader"},
		"roleRef":  roleRef("ClusterRole", "e2e-explain-mgmt-reader"),
		"subjects": subject("User", "e2e-std"),
	})

	nsGVR := schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	for _, ns := range []string{"team-a", "team-b"} {
		patch := []byte(`{"metadata":{"labels":{"field.cattle.io/projectId":"p-e2e"},"annotations":{"field.cattle.io/projectId":"c-test:p-e2e"}}}`)
		if _, err := dynCli.Resource(nsGVR).Patch(context.Background(), ns, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil { // survives the test body: runs from TestMain, no *testing.T in scope
			panic("adding namespace " + ns + " to project p-e2e: " + err.Error())
		}
	}

	// The caller identities as Rancher users: `--as` resolves a name
	// against these, and the caller's own row enriches its subject.
	userGVR := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "users"}
	for _, u := range []struct {
		id, username, display string
	}{
		{"e2e-admin", "admin", "E2E Admin"},
		{"e2e-std", "std", "Std User"},
		{"e2e-nocluster", "nocluster", "No Cluster"},
		{"e2e-member", "member", "Project Member"},
	} {
		create(userGVR, "", map[string]any{
			"apiVersion":   "management.cattle.io/v3",
			"kind":         "User",
			"metadata":     map[string]any{"name": u.id},
			"username":     u.username,
			"displayName":  u.display,
			"principalIds": []any{"local://" + u.id},
		})
	}

	projectGVR := schema.GroupVersionResource{Group: "management.cattle.io", Version: "v3", Resource: "projects"}
	for _, p := range []struct{ id, display string }{{"p-e2e", "E2E"}, {"p-empty", "Empty"}} {
		create(projectGVR, "c-test", map[string]any{
			"apiVersion": "management.cattle.io/v3",
			"kind":       "Project",
			"metadata":   map[string]any{"name": p.id, "namespace": "c-test"},
			"spec":       map[string]any{"displayName": p.display, "clusterName": "c-test"},
		})
	}
}

// toAny converts a string slice to the []any an unstructured object needs.
func toAny(in []string) []any {
	out := make([]any, 0, len(in))
	for _, s := range in {
		out = append(out, s)
	}
	return out
}

// handleStatusLever is the --wait lever: PUT /_test/status/<cluster>/<group>/<version>/<resource>/<ns>/<name>
// merge-patches the object's status subresource directly, standing in for a
// controller the shim does not emulate.
func handleStatusLever(w http.ResponseWriter, r *http.Request) {
	trimmed := strings.TrimPrefix(r.URL.Path, "/_test/status/")
	parts := strings.SplitN(trimmed, "/", 6)
	if len(parts) != 6 {
		http.Error(w, "malformed status path: want /_test/status/<cluster>/<group>/<version>/<resource>/<ns>/<name>", http.StatusBadRequest)
		return
	}
	group, version, resource, ns, name := parts[1], parts[2], parts[3], parts[4], parts[5]
	// "core" is a sentinel for the empty API group (a bare group segment can't
	// round-trip through the URL path unambiguously): flipstatus local
	// core/v1/pods ... targets the core/v1 pods resource.
	if group == "core" {
		group = ""
	}
	// clusterScopedNSSegment (cmdFlipStatus) is the round-trip of "." for a
	// cluster-scoped resource: a literal "." or an empty segment are both
	// dot-segment/redundant-slash forms path normalization strips before
	// this handler ever sees them.
	if ns == clusterScopedNSSegment {
		ns = ""
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	patch := append([]byte(`{"status":`), append(body, '}')...)

	gvr := schema.GroupVersionResource{Group: group, Version: version, Resource: resource}
	if _, err := dynCli.Resource(gvr).Namespace(ns).Patch(r.Context(), name, types.MergePatchType, patch, metav1.PatchOptions{}, "status"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// checkExecPluginFacts asserts the Rancher saw one install id request for
// each of the scenario's two sign-ins, and that each carried a login token:
// not a live cluster token, and a token the sign-in had deleted by the end.
func checkExecPluginFacts(t testscript.T, f *testrancher.Facade) {
	execPluginFacts.mu.Lock()
	bearers := slices.Clone(execPluginFacts.bearers)
	execPluginFacts.mu.Unlock()
	if len(bearers) != 2 {
		t.Fatal(fmt.Sprintf("expected two install id requests, one for each sign-in, got %d", len(bearers)))
	}
	cluster := f.BearersOfKind("ext")
	for _, b := range bearers {
		if b == "" || slices.Contains(cluster, b) {
			t.Fatal("an install id request carried a cluster token or no token")
		}
		if f.ValidBearer(b) {
			t.Fatal("an install id request carried a token that is still valid: the sign-in did not delete its login token")
		}
	}
}

// checkNoSignInTokenRequest asserts that the refused browser sign-in made no
// request for the sign-in token: it never reached the authtokens collection.
func checkNoSignInTokenRequest(t testscript.T, f *testrancher.Facade) {
	signInRequests.mu.Lock()
	seen := slices.Clone(signInRequests.list)
	signInRequests.mu.Unlock()
	for _, r := range seen {
		if strings.HasPrefix(r.path, "/v1-public/authtokens/") {
			t.Fatal(fmt.Sprintf("a refused browser sign-in made a request for the sign-in token: %+v", r))
		}
	}
}

// checkStoredLoginBearers asserts that the only requests carrying the token
// stored by the scenario's logins are the logins' own: one read of the user
// the token belongs to for each of the script's three logins. A call that
// used a stored login would add a request with it, for a token create or any
// other path.
func checkStoredLoginBearers(t testscript.T, f *testrancher.Facade) {
	storedLoginRequests.mu.Lock()
	seen := slices.Clone(storedLoginRequests.list)
	storedLoginRequests.mu.Unlock()
	const loginPath = "/k8s/clusters/local/apis/authentication.k8s.io/v1/selfsubjectreviews"
	const logins = 3
	var withLogin []loggedRequest
	for _, r := range seen {
		if r.bearer == testToken {
			withLogin = append(withLogin, r)
		}
	}
	if len(withLogin) != logins {
		t.Fatal(fmt.Sprintf("expected %d requests with the stored login's token, one for each login, got %d: %+v", logins, len(withLogin), withLogin))
	}
	for _, r := range withLogin {
		if r.method != http.MethodPost || r.path != loginPath {
			t.Fatal(fmt.Sprintf("a request other than a login's own carried the stored login's token: %+v", r))
		}
	}
}
