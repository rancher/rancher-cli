package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The paths and bodies the live-completion parity tables share: every
// management collection a shared flag or a kind positional reads. A row
// added here is added for every table that lists the collection.
const (
	mgmtClustersPath  = "/k8s/clusters/local/apis/management.cattle.io/v3/clusters"
	steveProjectsPath = "/v1/management.cattle.io.projects/c-aaa11"
	mgmtUsersPath     = "/k8s/clusters/local/apis/management.cattle.io/v3/users"
	roleTemplatesPath = "/v1/management.cattle.io.roletemplates"
	globalRolesPath   = "/k8s/clusters/local/apis/management.cattle.io/v3/globalroles"
	steveClustersPath = "/v1/management.cattle.io.clusters"
	// steveClusterNopePath is the GET by id of a --cluster value no listed
	// cluster carries: the request completion never sends.
	steveClusterNopePath = steveClustersPath + "/nope"
	nodeDriversPath      = "/k8s/clusters/local/apis/management.cattle.io/v3/nodedrivers"
	oidcClientsPath      = "/k8s/clusters/local/apis/management.cattle.io/v3/oidcclients"
	oidcClientPath       = "/k8s/clusters/local/apis/management.cattle.io/v3/oidcclients/my-client"
	provDefaultPath      = "/v1/provisioning.cattle.io.clusters/fleet-default"
	provTeamPath         = "/v1/provisioning.cattle.io.clusters/team-a"
	snapDefaultPath      = "/v1/rke.cattle.io.etcdsnapshots/fleet-default"
	snapTeamPath         = "/v1/rke.cattle.io.etcdsnapshots/team-a"
	provProdPath         = "/k8s/clusters/local/apis/provisioning.cattle.io/v1/namespaces/fleet-default/clusters/prod"
	downNamespacesPath   = "/k8s/clusters/c-aaa11/api/v1/namespaces"
	downTeamNamespaces   = "/k8s/clusters/c-ddd44/api/v1/namespaces"
	downNodesPath        = "/k8s/clusters/c-aaa11/api/v1/nodes"
	downPodsPath         = "/k8s/clusters/c-aaa11/api/v1/namespaces/default/pods"
	downDeploysPath      = "/k8s/clusters/c-aaa11/apis/apps/v1/namespaces/default/deployments"
	machineConfigsPath   = "/k8s/clusters/local/apis/rke-machine-config.cattle.io/v1/namespaces/fleet-default/amazonec2configs"
	// cloudCredsPath is the Steve list of the cloud credentials that every
	// credential completion site reads.
	cloudCredsPath     = "/v1/secrets/cattle-global-data"
	discoveryCorePath  = "/k8s/clusters/c-aaa11/api"
	discoveryGroupPath = "/k8s/clusters/c-aaa11/apis"
	localCattlePods    = "/k8s/clusters/local/api/v1/namespaces/cattle-system/pods"
	downCattlePods     = "/k8s/clusters/c-aaa11/api/v1/namespaces/cattle-system/pods"
	provTeamProdPath   = "/k8s/clusters/local/apis/provisioning.cattle.io/v1/namespaces/team-a/clusters/prod"
	localRepos         = "/k8s/clusters/local/apis/catalog.cattle.io/v1/clusterrepos"
	downRepos          = "/k8s/clusters/c-aaa11/apis/catalog.cattle.io/v1/clusterrepos"
)

// usersBody carries one of every user shape the projections must handle:
// a plain user with a display name, a repeated row, a system account, a
// username outside the shell-safe charset, a user without principals, and
// one whose id equals its username and carries a display name.
const usersBody = `{"items":[
	{"metadata":{"name":"u-alice"},"username":"alice","displayName":"Alice Smith","principalIds":["local://u-alice"]},
	{"metadata":{"name":"u-bob"},"username":"bob","principalIds":["local://u-bob"]},
	{"metadata":{"name":"u-bob"},"username":"bob","principalIds":["local://u-bob"]},
	{"metadata":{"name":"u-sys"},"username":"system-svc","principalIds":["system://u-sys"]},
	{"metadata":{"name":"u-badname"},"username":"bad name!","principalIds":["local://u-badname"]},
	{"metadata":{"name":"u-nopids"},"username":"nopids"},
	{"metadata":{"name":"sameid"},"username":"sameid","displayName":"Same Id","principalIds":["local://sameid"]}
]}`

// clustersBody carries a cluster with a unique display name and a
// description that differs from it, the local cluster, two clusters
// sharing a display name, and one whose display name carries a space
// (never a candidate; resolves when typed quoted).
const clustersBody = `{"items":[
	{"metadata":{"name":"c-aaa11"},"spec":{"displayName":"prod","description":"production workloads"}},
	{"metadata":{"name":"local"},"spec":{"displayName":"local"}},
	{"metadata":{"name":"c-bbb22"},"spec":{"displayName":"dup"}},
	{"metadata":{"name":"c-ccc33"},"spec":{"displayName":"dup"}},
	{"metadata":{"name":"c-ddd44"},"spec":{"displayName":"prod cluster"}}
]}`

// projectsBody is the steve project collection of c-aaa11: two projects
// with unique display names, the first with a description that differs.
const projectsBody = `{"count":2,"revision":"1","data":[
	{"id":"c-aaa11/p-1","metadata":{"name":"p-1"},"spec":{"clusterName":"c-aaa11","displayName":"Default","description":"the default project"}},
	{"id":"c-aaa11/p-2","metadata":{"name":"p-2"},"spec":{"clusterName":"c-aaa11","displayName":"System"}}
]}`

// steveFixturePage is one page of a steve collection as a fixture serves
// it, keyed by the continue token the previous page announced; a nil
// Count is a page with no count.
type steveFixturePage struct {
	Data     []map[string]any `json:"data"`
	Count    *int             `json:"count,omitempty"`
	Continue string           `json:"continue,omitempty"`
	Revision string           `json:"revision"`
}

// steveClustersPages is clustersBody as steve lists it, in two pages, so
// every shared --cluster read walks the continue token.
var steveClustersPages = map[string]steveFixturePage{
	"": {Data: []map[string]any{steveFixtureItem("c-aaa11", "prod"), steveFixtureItem("local", "local"), steveFixtureItem("c-bbb22", "dup")},
		Count: new(5), Continue: "n", Revision: "9"},
	"n": {Data: []map[string]any{steveFixtureItem("c-ccc33", "dup"), steveFixtureItem("c-ddd44", "prod cluster")}, Count: new(5), Revision: "9"},
}

func steveFixtureItem(id, display string) map[string]any {
	return map[string]any{"id": id, "metadata": map[string]any{"name": id}, "spec": map[string]any{"displayName": display}}
}

// pathCountingServer serves fixed bodies by path and steve pages by
// continue token, and counts the requests per path, so a parity row can
// assert both the candidates and the requests behind them.
type pathCountingServer struct {
	srv  *httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func newPathCountingServer(t *testing.T, bodies map[string]string, pages map[string]steveFixturePage) *pathCountingServer {
	t.Helper()
	s := &pathCountingServer{hits: map[string]int{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.hits[r.URL.Path]++
		s.mu.Unlock()
		if r.URL.Path == steveClustersPath && pages != nil {
			page, ok := pages[r.URL.Query().Get("continue")]
			if !ok {
				http.Error(w, "no such page", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(page)
			return
		}
		body, ok := bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// reset clears the per-path counts and returns them as they were.
func (s *pathCountingServer) reset() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.hits
	s.hits = map[string]int{}
	return old
}

// items wraps object literals into a Kubernetes list body.
func items(rows ...string) string { return `{"items":[` + strings.Join(rows, ",") + `]}` }

// steveItems wraps object literals into a Steve collection body: the objects
// are under data.
func steveItems(rows ...string) string {
	return `{"data":[` + strings.Join(rows, ",") + `],"revision":"1"}`
}

// plain is an object literal with a name alone.
func plain(name string) string { return `{"metadata":{"name":"` + name + `"}}` }

// reposBody is a cluster's ClusterRepos as the ClusterRepo collection lists
// them: one enabled, one with no spec.enabled and one disabled.
var reposBody = items(
	`{"metadata":{"name":"rancher-charts"},"spec":{"enabled":true}}`,
	`{"metadata":{"name":"disabled-charts"},"spec":{"enabled":false}}`,
	`{"metadata":{"name":"no-enabled-field"},"spec":{"url":"https://charts.example.test"}}`)
