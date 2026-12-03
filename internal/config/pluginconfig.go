package config

import "github.com/rancher/rancher-cli/internal/clierr"

// Reading is how a run reads config.yaml. Every command reads it strictly: a
// file of another version is refused (Load). The exec plugin commands read it
// through LoadForPlugin, which gives them the empty config in place of such a
// file. The CLI takes the value from the command's descriptor; a function both
// kinds of command call takes it, or the config its caller loaded, and never
// chooses it.
type Reading int

const (
	// ReadStrict is the reading of every command but the exec plugin's: Load.
	ReadStrict Reading = iota
	// ReadForPlugin is the exec plugin's reading: LoadForPlugin.
	ReadForPlugin
)

// Load loads the config.yaml of dir the way r says. stamp is the binding
// stamp read before this load, which the exec plugin's empty config carries.
func (r Reading) Load(dir, stamp string) (*Config, error) {
	if r == ReadForPlugin {
		return LoadForPlugin(dir, stamp)
	}
	return Load(FilePath(dir))
}

// readingOf is the reading c was made with; a nil config was made by none and
// gets the strict one.
func readingOf(c *Config) Reading {
	if c == nil {
		return ReadStrict
	}
	return c.reading
}

// LoadForPlugin builds the exec plugin's config of dir. A file of version 2, a
// missing file and a file whose document is null load as they do for every
// command. A mapping with no version key, or with an integer version other than
// 2, is ignored: the plugin acts as on a bare install, with the empty config -
// no profiles, no plugin logins, no default, token reuse off - whose binding
// stamp is stamp, the value read before this load: a cache record is judged
// against the bare install, and a later write by either version moves the
// stamp away from it. The empty config has no path: it cannot be written,
// and the ignored file is never changed. Every other refusal stays: a version that is
// not an integer is VALIDATION, and a file that is not YAML, or not a mapping
// or null, keeps its parse error.
func LoadForPlugin(dir, stamp string) (*Config, error) {
	path := FilePath(dir)
	c, ve, err := loadFile(path)
	switch {
	case err != nil:
		return c, err
	case ve == nil:
		c.reading = ReadForPlugin
		return c, nil
	case ve.NotInteger:
		return c, ve.In(path)
	}
	empty := newConfig()
	empty.BindingStamp = stamp
	empty.reading = ReadForPlugin
	empty.ignoredFile = true
	empty.ignored, empty.ignoredPath = ve, path
	return empty, nil
}

// IgnoresFile reports whether c is the exec plugin's empty config in place of
// a config.yaml of another version (LoadForPlugin).
func (c *Config) IgnoresFile() bool { return c != nil && c.ignoredFile }

// IgnoredFileRefusal is the CONFIG_VERSION refusal every command other than
// the exec plugin commands gives the config.yaml c stands in for, with the
// steps of its direction, and whether that file is of a newer version: a
// newer version's file is used by running that version, an earlier
// version's by removing the directory first. It is nil when c does not
// stand in for an ignored file.
func (c *Config) IgnoredFileRefusal() (refusal *clierr.Error, newer bool) {
	if !c.IgnoresFile() || c.ignored == nil {
		return nil, false
	}
	newer = c.ignored.Found != nil && *c.ignored.Found > ConfigVersion
	return c.ignored.In(c.ignoredPath), newer
}
