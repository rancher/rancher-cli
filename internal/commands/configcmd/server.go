package configcmd

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// serverEntry is one server in the ServerList payload. Fields are exported so the
// -o json / -o yaml envelope carries real data; the ServerList also implements
// output.Tabular for -o table / -o name.
type serverEntry struct {
	Current bool   `json:"current"`
	Name    string `json:"name"`
	URL     string `json:"url"`
}

type serverList []serverEntry

func (serverList) Columns() []string { return []string{"CURRENT", "NAME", "URL"} }
func (s serverList) Rows() [][]string {
	rows := make([][]string, 0, len(s))
	for _, e := range s {
		mark := ""
		if e.Current {
			mark = "*"
		}
		rows = append(rows, []string{mark, e.Name, e.URL})
	}
	return rows
}

type serverLsCmd struct{ dir string }

// NewServerLs builds `config list-servers` (local).
func NewServerLs(dir string) runtime.Command { return &serverLsCmd{dir: dir} }

func (serverLsCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{Name: "config list-servers", Usage: "List configured servers", CommandType: runtime.Local, Shape: runtime.ShapeTabular}
}
func (s serverLsCmd) Execute(_ context.Context, _ runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	cfg, err := config.Load(config.FilePath(s.dir))
	if err != nil {
		return runtime.Result{}, err
	}
	names := slices.Sorted(maps.Keys(cfg.Servers))
	list := make(serverList, 0, len(names))
	for _, n := range names {
		list = append(list, serverEntry{Current: n == cfg.CurrentServer, Name: n, URL: config.DisplayServerURL(cfg.Servers[n].URL)})
	}
	return runtime.Result{Kind: "ServerList", Data: list}, nil
}

// cachedCredsRemovedLine renders the "<n> cached kubectl credentials
// removed" summary line delete-server and update-server both print - the
// two commands report the same local delete's output and must read alike.
func cachedCredsRemovedLine(n int) string {
	return fmt.Sprintf("%d cached kubectl credentials removed", n)
}
