package config

import (
	"errors"
	"maps"
	"slices"

	"github.com/rancher/rancher-cli/internal/clierr"
	"sigs.k8s.io/yaml"
)

// CredentialsVersion is the version of credentials.yaml this build reads and
// writes.
const CredentialsVersion = 2

// credentialsFile is credentials.yaml: the file store's tokens, a profile's
// under profiles and a plugin login's under pluginLogins, each by its name.
// A name is read only from the section of its kind (a plugin login's name
// starts with ExecLoginPrefix); a file with a name in the section of the
// other kind is refused when it is read (parseCredentialsFile).
type credentialsFile struct {
	Version      FileVersion       `json:"version"`
	Profiles     map[string]string `json:"profiles,omitempty"`
	PluginLogins map[string]string `json:"pluginLogins,omitempty"`
}

// section is the map that holds name's token, by the kind of name.
func (c *credentialsFile) section(name string) *map[string]string {
	if IsExecLoginEntryName(name) {
		return &c.PluginLogins
	}
	return &c.Profiles
}

// get is the token stored for name.
func (c *credentialsFile) get(name string) (string, bool) {
	tok, ok := (*c.section(name))[name]
	return tok, ok
}

// set stores token for name.
func (c *credentialsFile) set(name, token string) {
	m := c.section(name)
	if *m == nil {
		*m = map[string]string{}
	}
	(*m)[name] = token
}

// remove drops the token stored for name.
func (c *credentialsFile) remove(name string) { delete(*c.section(name), name) }

// tokens is every token of the file, by name.
func (c *credentialsFile) tokens() map[string]string {
	out := maps.Clone(c.Profiles)
	if out == nil {
		out = map[string]string{}
	}
	maps.Copy(out, c.PluginLogins)
	return out
}

// errCredentialsVersionNotInteger marks the VALIDATION refusal of a
// credentials.yaml whose version is not an integer, which
// CheckCredentialsFileVersion returns beside CONFIG_VERSION.
var errCredentialsVersionNotInteger = errors.New("the version of credentials.yaml is not an integer")

// errCredentialsMisplacedEntry marks the VALIDATION refusal of a
// credentials.yaml that keeps a name in the section of the other kind, which
// CheckCredentialsFileVersion returns too.
var errCredentialsMisplacedEntry = errors.New("credentials.yaml keeps a name in the section of the other kind")

// parseCredentialsFile reads the bytes of the credentials.yaml at path. The
// version is judged first, as config.yaml's is: no bytes, or a document that
// decodes to null, is the empty file; a version key whose value is not an
// integer is the VALIDATION refusal in the form of a parse error; no version
// key or another integer is CONFIG_VERSION, also when the rest of the file
// does not decode (an earlier version wrote a flat map of names to tokens);
// a file that is not YAML, or not a mapping, keeps the decode error every
// earlier build gave for it. Only version 2 has its body decoded, and a name
// in the section of the other kind is the VALIDATION refusal in the form of
// a parse error, naming the section.
func parseCredentialsFile(path string, b []byte) (*credentialsFile, error) {
	dv, perr := ReadDocumentVersion(b)
	switch {
	case perr != nil, dv.NotMapping:
		var m map[string]string
		err := yaml.Unmarshal(b, &m)
		if err == nil {
			err = perr
		}
		if err == nil {
			err = errors.New("the file is not a mapping")
		}
		return nil, err
	case dv.Null:
		return &credentialsFile{Version: CredentialsVersion}, nil
	case dv.NotInteger:
		return nil, versionNotIntegerError(path, CredentialsVersion).WithCause(errCredentialsVersionNotInteger)
	case !dv.Present:
		return nil, ErrConfigVersion(path, nil, CredentialsVersion).WithCause(ErrCredentialFileVersion)
	case dv.Version != CredentialsVersion:
		found := dv.Version
		return nil, ErrConfigVersion(path, &found, CredentialsVersion).WithCause(ErrCredentialFileVersion)
	}
	var c credentialsFile
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, err
	}
	if text := misplacedEntryText(slices.Collect(maps.Keys(c.Profiles)), slices.Collect(maps.Keys(c.PluginLogins))); text != "" {
		return nil, clierr.New(clierr.CodeValidation, "parsing "+path+": "+text).WithCause(errCredentialsMisplacedEntry)
	}
	c.Version = CredentialsVersion
	return &c, nil
}
