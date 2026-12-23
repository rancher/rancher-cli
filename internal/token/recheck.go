package token

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// cacheRecheckInterval is how long a cached token counts as checked: the
// exec plugin asks the server about a cached token at most once in this
// time, for each key in one config directory.
const cacheRecheckInterval = 2 * time.Minute

// recheckCall is what one get-token call has resolved that the check of a
// cached token needs: the server, the cluster the token is scoped to and the
// clients of the call. It is built before the first read of the cache and is
// nil where a call resolved nothing, such as a test that reads one record.
type recheckCall struct {
	// base is the Rancher URL of the call and clusterID the cluster of its
	// key, empty for a token of Rancher itself.
	base      string
	clusterID string
	// identity is the canonical form of the server the cache key was built
	// from; the remedy of a refusal uses it to write the key.
	identity string
	clients  *callClients
	// newDirectClient builds the client of an Authorized Cluster Endpoint.
	newDirectClient directClientFactory
}

// client is the client the check of a token at the endpoint kubectl will use
// goes over. A Rancher proxy check uses a client that verifies the server
// with the call's CA, or the system roots when the call has none, whatever
// --skip-verify says: the cached token is never sent over a connection that
// does not verify the server. An error means nothing can be sent.
func (rc *recheckCall) client(direct *execCluster) (*http.Client, error) {
	if direct != nil {
		return rc.newDirectClient(direct.cfg)
	}
	return rc.clients.verified(rc.clients.callRemedy())
}

type recheckVerdict int

const (
	// recheckInconclusive is any response that proves nothing about the
	// token: a transport error, a certificate that does not verify, the
	// time limit, a 5xx, a 404 other than Rancher's for a missing cluster.
	recheckInconclusive recheckVerdict = iota
	recheckAccepted
	recheckRefused
)

// check sends one SelfSubjectReview with token to the endpoint kubectl will
// use, within directRecheckBound: an Authorized Cluster Endpoint when direct
// is set, else the Rancher proxy of the token's cluster. Only a 401, and at
// the proxy Rancher's 404 for a missing cluster, refuse the token.
func (rc *recheckCall) check(ctx context.Context, client *http.Client, direct *execCluster, token string) (recheckVerdict, config.RefusedAnswer) {
	ctx, cancel := context.WithTimeout(ctx, directRecheckBound)
	defer cancel()
	if direct != nil {
		switch probeDirect(ctx, client, direct.server, token) {
		case probeReady:
			return recheckAccepted, ""
		case probeUnauthorized:
			return recheckRefused, config.AnswerUnauthorizedAtEndpoint
		}
		return recheckInconclusive, ""
	}
	cluster := rc.clusterID
	if cluster == "" {
		cluster = "local"
	}
	reviewURL := strings.TrimSuffix(rc.base, "/") + "/k8s/clusters/" + url.PathEscape(cluster) + selfSubjectReviewPath
	switch probeReview(ctx, client, reviewURL, cluster, token) {
	case probeReady:
		return recheckAccepted, ""
	case probeUnauthorized:
		return recheckRefused, config.AnswerUnauthorized
	case probeNoCluster:
		return recheckRefused, config.AnswerNoCluster
	}
	return recheckInconclusive, ""
}

// cacheDirectoryReadOnly reports an error that shows the config directory
// cannot be written: the check of a record is then never made, and no
// notice says so on every hit.
func cacheDirectoryReadOnly(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)
}

// refusedTokenError is the error of a run that finds the server has refused
// the cached token of key and so serves nothing. The response shown is one
// of the fixed list, never text from the server; the one command removes the
// record. For Rancher's 404 for a missing cluster the text says first to check
// the cluster.
func refusedTokenError(anchor *config.CacheAnchor, identity, key, entry string, d config.CachedCredDetail) error {
	shown := key
	if identity != "" {
		cfg := &config.Config{}
		if anchor != nil && anchor.Cfg != nil {
			cfg = anchor.Cfg
		}
		shown = config.MaskedCacheKey(cfg, identity, key)
	}
	msg := "the server refused the cached token"
	if entry != "" {
		msg += " for " + clierr.ShellQuote(clierr.IDText(entry))
	}
	if d.RefusedAnswer.Listed() {
		msg += " (" + string(d.RefusedAnswer) + ")"
	}
	msg += " at " + d.RefusedAt.UTC().Format(time.RFC3339)
	lead := clierr.Lead("; to remove it, run: ")
	if d.RefusedAnswer == config.AnswerNoCluster {
		msg += "; " + checkCluster
		lead = "; to remove the cached token, run: "
	}
	text := clierr.Text(msg, lead, clierr.NewCommand("auth delete-token").Arg(shown))
	return withMarker(clierr.New(clierr.CodeAuth, text), errNoFixInKubeconfig)
}

// refusedNotice is the notice of a run that finds the server refused the
// cached token and goes on to request a new one.
func refusedNotice(entry string, answer config.RefusedAnswer) string {
	msg := "the server refused the cached token"
	if entry != "" {
		msg += " for " + clierr.ShellQuote(clierr.IDText(entry))
	}
	if answer.Listed() {
		msg += " (" + string(answer) + ")"
	}
	return msg + "; requesting a new one"
}

// recheckOutcome is what recheckRecord decided about a record that is not
// current.
type recheckOutcome int

const (
	// recheckServe: the record is served. Proven is true when the check
	// showed the endpoint accepts it.
	recheckServe recheckOutcome = iota
	// recheckReread: the record changed under the check; the key is read
	// again once.
	recheckReread
	// recheckReplace: the server refused the record, which has a
	// replacement pending; the detail passed in has the refusal.
	recheckReplace
)

// recheckRecord decides, for the record d of key that is due or refused and
// due, whether it is served: it claims the check, sends it and records a
// refusal. A record the server refused is never served: any path out of here
// that does not prove it accepted returns the error. A due record that no
// check proves is served as it was before.
func (t tokenCmd) recheckRecord(ctx context.Context, key string, p runtime.Prompter, direct *execCluster, entry string, anchor *config.CacheAnchor, d *config.CachedCredDetail, state config.CacheRecordState) (outcome recheckOutcome, proven bool, err error) {
	refused := state == config.CacheRecordRefusedDue
	// A due record at an Authorized Cluster Endpoint it has not been seen to
	// accept keeps the readiness wait, which never refuses and so never
	// needs this check.
	if !refused && direct != nil && !slices.Contains(d.ReadyEndpoints, direct.fingerprint) {
		return recheckServe, false, nil
	}
	identity := ""
	if t.recheck != nil {
		identity = t.recheck.identity
	}
	stop := func() (recheckOutcome, bool, error) {
		if refused {
			return recheckServe, false, refusedTokenError(anchor, identity, key, entry, *d)
		}
		return recheckServe, false, nil
	}
	if d.PausedEntry != "" || t.recheck == nil {
		return stop()
	}
	client, cerr := t.recheck.client(direct)
	if cerr != nil || client == nil {
		return stop()
	}
	claimed, cerr := t.store.ClaimCachedCredCheck(key, d.Token, cacheRecheckInterval)
	if cerr != nil && !refused && !cacheDirectoryReadOnly(cerr) {
		p.Notice("cache check skipped: " + cerr.Error())
	}
	if cerr != nil || !claimed {
		return stop()
	}
	verdict, answer := t.recheck.check(ctx, client, direct, d.Token)
	switch verdict {
	case recheckAccepted:
		if !refused {
			return recheckServe, true, nil
		}
		cleared, werr := t.store.ClearCachedCredRefused(key, d.Token)
		if werr == nil && !cleared {
			return recheckReread, false, nil
		}
		if werr != nil {
			p.Notice("cache check write failed: " + werr.Error())
		}
		if direct != nil {
			if _, merr := t.store.MarkCachedCredReady(key, d.Token, direct.fingerprint); merr != nil {
				p.Notice("cache readiness write failed: " + merr.Error())
			}
		}
		return recheckServe, true, nil
	case recheckRefused:
		// The first refusal of a token the server had accepted leaves a
		// replacement pending; a record that is refused again keeps what it had.
		owed := !refused || d.ReplacementOwed
		marked, merr := t.store.MarkCachedCredRefused(key, d.Token, answer, owed)
		if merr != nil {
			return recheckServe, false, flowErrorf("recording that the server refused the cached token: %w", merr)
		}
		if !marked {
			return recheckReread, false, nil
		}
		d.RefusedAt, d.RefusedAnswer, d.ReplacementOwed = config.CacheNow(), answer, owed
		if owed {
			p.Notice(refusedNotice(entry, answer))
			return recheckReplace, false, nil
		}
		return recheckServe, false, refusedTokenError(anchor, identity, key, entry, *d)
	}
	return stop()
}
