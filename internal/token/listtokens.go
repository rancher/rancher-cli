package token

import (
	"context"
	"errors"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// credList renders cached exec-credential entries as a NAME SERVER CLUSTER
// TOKEN EXPIRY STATE table. The composite Key is deliberately not a column -
// it stays in the JSON/YAML payload but never surfaces raw in the table.
// TOKEN is the token the record names, as kind/name, or "-" for a record
// that names none; it is never derived from the cached bearer. STATE is
// "not in use" for a record no kubectl call in this directory is served,
// empty otherwise.
type credList []config.ListedCachedCred

func (credList) Columns() []string {
	return []string{"NAME", "SERVER", "CLUSTER", "TOKEN", "EXPIRY", "STATE"}
}

func (l credList) Rows() [][]string {
	rows := make([][]string, 0, len(l))
	for _, c := range l {
		exp := ""
		if !c.Expiry.IsZero() {
			exp = c.Expiry.Format(time.RFC3339)
		}
		tok := "-"
		if c.TokenRef != nil {
			tok = c.TokenRef.String()
		}
		state := ""
		if !c.InUse {
			state = "not in use"
		}
		rows = append(rows, []string{c.Name, c.Server, c.Cluster, tok, exp, state})
	}
	return rows
}

type listTokensCmd struct {
	dir   string
	store config.CredStore
}

// NewListTokensCommand builds `auth list-tokens` (local): list cached
// exec-credential entries by name and expiry.
func NewListTokensCommand(dir string, store config.CredStore) runtime.Command {
	return &listTokensCmd{dir: dir, store: store}
}

func (listTokensCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:  "auth list-tokens",
		Usage: "List cached exec-credential token entries",
		Desc: "Lists the exec plugin's cached kubectl credentials, from token-cache.yaml and " + config.TokensNotInUseFile + ", one item per token. " +
			"Each item has key (the form `rancher auth delete-token` takes), name, server, cluster and expiry, and tokenRef, tokenUserId and tokenAuthConfig when the record names them. " +
			"inUse is true when the exec plugin serves the record to a kubectl call in this config directory, and also when the CLI cannot tell, for example because config.yaml changed while it was read. " +
			"An item not in use (STATE not in use in the table; empty for a record in use) adds reason and message; reason is one of " + config.NotInUseReasonsText() + ". " +
			"Its token may still work. `rancher auth delete-token` with the item's key deletes the record and tries to revoke the token, and its result says whether it was revoked; a record without tokenRef is only deleted.",
		CommandType: runtime.Local,
		Examples:    []string{"rancher auth list-tokens -o json"},
		Shape:       runtime.ShapeTabular,
	}
}

func (c listTokensCmd) Execute(_ context.Context, _ runtime.Input, _ runtime.Prompter) (runtime.Result, error) {
	// The binding stamp is read before the config load, as the exec
	// plugin's reader reads it, so each record is judged as that reader
	// would judge it.
	anchor := config.NewCacheAnchor(c.dir)
	list, err := c.store.ListCachedCreds()
	var warnings []string
	if unread, ok := errors.AsType[*config.CacheReadError](err); ok && unread.File == config.TokensNotInUseFile {
		// The records in use are still listed: hiding them for a file
		// they are not in would leave nothing to act on.
		warnings, err = append(warnings, notInUseUnreadableWarning(unread)), nil
	}
	if err != nil {
		return runtime.Result{}, err
	}
	cfg, err := config.Load(config.FilePath(c.dir))
	if err != nil {
		return runtime.Result{}, err
	}
	listed := anchor.WithConfig(cfg).ListState(list)
	// A record of an earlier build names the host read from the URL of an
	// entry that holds an @ after the host: its server and key show as unusable.
	// auth delete-token takes the shown key as it takes the stored one.
	for i, rec := range listed {
		if shown, masked := config.MaskedCacheServer(cfg, rec.Server); masked {
			listed[i].Server, listed[i].Key = shown, config.MaskedCacheKey(cfg, rec.Server, rec.Key)
		}
	}
	return runtime.Result{Kind: "TokenList", Data: credList(listed), Warnings: warnings}, nil
}

// notInUseUnreadableWarning says that the records of tokens-not-in-use.yaml
// are not listed and their tokens are not revoked because the file cannot be
// read, and names the command that removes it.
func notInUseUnreadableWarning(err *config.CacheReadError) string {
	return clierr.Text(err.File+" could not be read: "+err.Err.Error()+"; the cached kubectl credentials in it are not listed, and their tokens are not revoked; "+
		"to remove it and delete every cached kubectl credential",
		clierr.Lead(", run: "), clierr.NewCommand("auth delete-token").Flag("--all"))
}
