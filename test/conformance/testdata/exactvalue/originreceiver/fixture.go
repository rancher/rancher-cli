// Package originreceiver is a fixture of the exact-value scans.
package originreceiver

import (
	clierr "github.com/rancher/rancher-cli/internal/clierr"
)

// builder is an interface with the Build method of holder.
type builder interface{ Build() clierr.Command }

// holder has two fields.
type holder struct{ name, other string }

// Build passes two fields of its receiver to the command builder. A call
// through builder reaches it, and the walk cannot follow such a call; the
// allowlist row of the fixtures names the field name alone.
func (h holder) Build() clierr.Command { // want 3a
	return clierr.NewCommand("get users").Arg(h.name).Arg(h.other)
}

// viaBuilder calls Build through builder.
func viaBuilder(b builder) clierr.Command { return b.Build() }
