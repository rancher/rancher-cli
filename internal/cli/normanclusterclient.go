package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/rancher/rancher-cli/internal/client/httpx"
	"github.com/rancher/rancher-cli/internal/client/tlstrust"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
)

// normanClustersPath is the collection path of Rancher's Norman clusters API.
// Only the update of the Norman cluster client uses it.
const normanClustersPath = "/v3/clusters"

// NormanClusters resolves the memoized engine.NormanClusterClient for this
// invocation: the root client's server, credential and transport (its TLS
// trust included), with actionTimeout in place of the root client's timeout.
func (f *clientFactory) NormanClusters() (engine.NormanClusterClient, error) {
	f.normanClusterOnce.Do(func() {
		root, err := f.Root()
		if err != nil {
			f.normanClusterErr = err
			return
		}
		rc, ok := root.(*rootClient)
		if !ok {
			f.normanClusterErr = clierr.New(clierr.CodeGeneric, "internal error: the Norman cluster client could not be built from the root client")
			return
		}
		hc := *rc.hc
		hc.Timeout = actionTimeout
		f.normanCluster = &normanClusterClient{base: rc.base, token: rc.token, login: rc.login, hc: &hc}
	})
	return f.normanCluster, f.normanClusterErr
}

// normanClusterClient implements engine.NormanClusterClient over httpx: one PUT
// per update, no retry.
type normanClusterClient struct {
	base  string
	token string
	// login is the command a refused token names as the hint of its AUTH
	// error; the zero value names none.
	login clierr.Command
	hc    *http.Client
}

// newNormanClusterRequest builds a request to the Rancher server with the
// bearer token. A request with a body says it is JSON. Norman takes no field
// manager.
func (n *normanClusterClient) newNormanClusterRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, n.base+path, body)
	if err != nil {
		return nil, err
	}
	if n.token != "" {
		req.Header.Set("Authorization", "Bearer "+n.token)
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (n *normanClusterClient) request() *clierr.Request {
	return &clierr.Request{Server: config.DisplayServerURL(n.base), Login: n.login}
}

func (n *normanClusterClient) UpdateCluster(ctx context.Context, id string, body engine.NormanClusterBody) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return clierr.New(clierr.CodeGeneric, fmt.Sprintf("internal error: the update of cluster %s could not be encoded: %v", id, err))
	}
	path := normanClustersPath + "/" + url.PathEscape(id)
	// written reports, from the call's error, whether the server may have the
	// whole request: an error after that may come after the server stored the
	// update, and its result is unknown.
	ctx, written := httpx.TraceWrite(ctx)
	req, err := n.newNormanClusterRequest(ctx, http.MethodPut, path, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	resp, respBody, err := doBounded(n.hc, req)
	if err != nil {
		if written(err) {
			return &engine.ActionOutcomeUnknown{Err: err}
		}
		if ce := tlstrust.TypedError(err); ce != nil {
			return ce
		}
		return clierr.New(clierr.CodeGeneric, fmt.Sprintf("PUT %s on the Rancher server: %v", path, err))
	}
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode == http.StatusInternalServerError || resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusGatewayTimeout:
		return &engine.ActionOutcomeUnknown{Err: clierr.ResponseError(http.MethodPut, resp.StatusCode, respBody), Body: respBody}
	}
	request := n.request()
	return &engine.ActionRefused{
		Err:     clierr.FromResponse("PUT "+path+" on the Rancher server", http.MethodPut, resp.StatusCode, respBody, request),
		Body:    respBody,
		Request: request,
	}
}
