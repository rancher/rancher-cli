// Every spelling of a call that loads config.yaml, and calls the scan of the
// loads leaves alone.
package spellings

import (
	"github.com/rancher/rancher-cli/internal/config"
)

func viaLoad() { _, _ = config.Load("") }

func viaLoadAndStore() { _, _, _ = config.LoadAndStore("", false) }

func viaLoadAndStoreWith() { _, _, _ = config.LoadAndStoreWith(config.ReadStrict, "", "", false) }

func viaLoadForPlugin() { _, _ = config.LoadForPlugin("", "") }

func viaReading(r config.Reading) { _, _ = r.Load("", "") }

func viaConstantReading() { _, _ = config.ReadForPlugin.Load("", "") }

func viaClosure() {
	go func() { _, _ = config.Load("") }()
}

// A local type with a Load of two arguments, a variable named config and a
// function named Load of another package are not loads of config.yaml.
type reader struct{}

func (reader) Load(string, string) (int, error) { return 0, nil }

func notALoad(r reader) {
	_, _ = r.Load("", "")
	config := struct{ Load func(string) }{Load: func(string) {}}
	config.Load("")
}
