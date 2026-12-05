package cli

import (
	"sort"
	"sync"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
)

var (
	storedConfigMu  sync.RWMutex
	storedConfig    *config.Config
	storedConfigDir string
	// storedConfigErr is why the root Before hook could not load the config
	// of storedConfigDir; nil when it loaded it or loaded none.
	storedConfigErr error
)

// setStoredConfig stores the config loaded by the root Before hook for use
// by completion callbacks (one config load per TAB invocation).
func setStoredConfig(cfg *config.Config, dir string) {
	storedConfigMu.Lock()
	defer storedConfigMu.Unlock()
	storedConfig = cfg
	storedConfigDir = dir
	storedConfigErr = nil
}

// setStoredConfigError records that the root Before hook could not load the
// config of dir, and why.
func setStoredConfigError(err error, dir string) {
	storedConfigMu.Lock()
	defer storedConfigMu.Unlock()
	storedConfig, storedConfigDir, storedConfigErr = nil, dir, err
}

// runConfigOf is the result of the root Before hook's load of dir's config:
// the config or the error, and ok false when the hook loaded no config of
// dir.
func runConfigOf(dir string) (cfg *config.Config, err error, ok bool) {
	storedConfigMu.RLock()
	defer storedConfigMu.RUnlock()
	if storedConfigDir != dir || storedConfig == nil && storedConfigErr == nil {
		return nil, nil, false
	}
	return storedConfig, storedConfigErr, true
}

// storedConfigSnapshot returns the stored config pointer under the read lock,
// or nil if not yet loaded.
func storedConfigSnapshot() *config.Config {
	storedConfigMu.RLock()
	defer storedConfigMu.RUnlock()
	return storedConfig
}

// storedProfileFlag is --profile as the completion line typed it, set with
// the stored config: the flag's value and whether it was typed. The
// variable is read only when a completion builds its selection.
var storedProfileFlag struct {
	value string
	typed bool
}

// completionSelection is the profile the line being completed names, as the
// run would: --profile, else RANCHER_CLI_PROFILE. ok is false for a line
// the run would refuse (--profile typed empty).
func completionSelection() (sel config.Selection, ok bool) {
	storedConfigMu.RLock()
	value, typed := storedProfileFlag.value, storedProfileFlag.typed
	storedConfigMu.RUnlock()
	sel, empty := config.NewSelection(value, typed)
	return sel, !empty
}

// loadedConfigView returns the stored ConfigView and true when the config has
// been loaded, or a zero view and false when no config is loaded yet.
// Callers that only need a ConfigView regardless of loaded state can ignore the bool.
func loadedConfigView() (runtime.ConfigView, bool) {
	storedConfigMu.RLock()
	defer storedConfigMu.RUnlock()
	if storedConfig == nil {
		return zeroConfigView{}, false
	}
	return newConfigView(storedConfig, storedConfigDir), true
}

// configView wraps a loaded *config.Config as a runtime.ConfigView.
type configView struct {
	srvNames []string
	dir      string
}

func newConfigView(cfg *config.Config, dir string) runtime.ConfigView {
	srvNames := make([]string, 0, cfg.EntryCount())
	for k := range cfg.Entries() {
		srvNames = append(srvNames, k)
	}
	sort.Strings(srvNames)

	return configView{
		srvNames: srvNames,
		dir:      dir,
	}
}

func (v configView) ServerNames() []string { return v.srvNames }
func (v configView) ConfigDir() string     { return v.dir }

// zeroConfigView is returned when no config has been loaded yet.
type zeroConfigView struct{}

func (zeroConfigView) ServerNames() []string { return nil }
func (zeroConfigView) ConfigDir() string     { return "" }
