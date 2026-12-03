package token

import (
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
)

// kindName is base as the name of an entry of provenance p: a plugin login's
// name starts with config.ExecLoginPrefix, and a profile's does not.
func kindName(base string, p clierr.Provenance) string {
	if p == clierr.ProvenanceExecLogin {
		return config.ExecLoginPrefix + base
	}
	return base
}

// setEntry writes s as the entry name of cfg, in the map of its kind: the
// plugin logins for a name under config.ExecLoginPrefix or an entry that
// carries the provenance execLogin, the profiles for any other. An entry
// whose kind changed moves. A profile does not keep the provenance
// execLogin across a write (signedInWithSkipVerify neither): a fixture's
// plugin login must never land among the profiles. A config holding a plugin
// login whose name does not start with config.ExecLoginPrefix is refused when
// it is read back (name it with kindName).
func setEntry(cfg *config.Config, name string, s config.Server) {
	cfg.DeleteEntry(name)
	if s.Provenance != clierr.ProvenanceExecLogin || config.IsExecLoginEntryName(name) {
		cfg.SetEntry(name, s)
		return
	}
	if cfg.PluginLogins == nil {
		cfg.PluginLogins = map[string]config.Server{}
	}
	cfg.PluginLogins[name] = s
}

// withEntries writes each of entries into cfg with setEntry and returns cfg.
func withEntries(cfg *config.Config, entries map[string]config.Server) *config.Config {
	for name, s := range entries {
		setEntry(cfg, name, s)
	}
	return cfg
}
