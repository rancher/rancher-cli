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
)

// setStoredConfig stores the config loaded by the root Before hook for use
// by completion callbacks (one config load per TAB invocation).
func setStoredConfig(cfg *config.Config, dir string) {
	storedConfigMu.Lock()
	defer storedConfigMu.Unlock()
	storedConfig = cfg
	storedConfigDir = dir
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

// storedConfigOf returns the config the run loaded for dir, or nil when the
// run has none for dir: the profile check reads no file of its own.
func storedConfigOf(dir string) *config.Config {
	storedConfigMu.RLock()
	defer storedConfigMu.RUnlock()
	if storedConfig == nil || storedConfigDir != dir {
		return nil
	}
	return storedConfig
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
