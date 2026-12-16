package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/rancher/rancher-cli/internal/clierr"
	yamlv3 "gopkg.in/yaml.v3"
)

// ConfigVersion is the version of config.yaml this build reads and writes.
const ConfigVersion = 2

// FileVersion is the type of Config.Version and of an identity record's
// version. Decoding the body of a file leaves it alone: ParseConfig, and
// parseIdentityRecord for a record, judge the version from its YAML node
// before the body is decoded (ReadDocumentVersion) and set it after, and a
// spelling the body decoder reads otherwise (0o2) changes nothing. The body is
// decoded into Config itself, not a wrapper struct that embeds it: the YAML
// decoder finds the type of each field only on the struct it is given, and
// through an embedded struct it cannot tell which values belong in a text
// field (telemetry: on is the text true).
type FileVersion int

// UnmarshalJSON ignores the value: the version is read before the body.
func (*FileVersion) UnmarshalJSON([]byte) error { return nil }

// DocumentVersion is what the first YAML document of a versioned file holds,
// read before its body: the version decides how the body is read, and a body
// this build cannot decode never changes the answer.
type DocumentVersion struct {
	// Null is a document that decodes to null: no bytes, blanks or comments
	// only, ---, null or ~.
	Null bool
	// NotMapping is a document that is neither a mapping nor null.
	NotMapping bool
	// Present is a mapping with a version key.
	Present bool
	// NotInteger is a present version that is not a YAML integer that fits
	// an int64: null, a string, a float, a boolean, a list, a mapping, an
	// alias, a value supplied by a merge key, or a repeated version key.
	NotInteger bool
	// Version is the value of a present integer version.
	Version int64
	// Keys are the keys of the mapping, in order.
	Keys []string
	// entries are the keys of the mapping with their values, in order, from
	// the same read as Keys: a merge key is left out.
	entries []documentEntry
}

// documentEntry is one top-level key of a document with its value node.
// isString is true when the key is a string scalar and not an alias.
type documentEntry struct {
	keyText  string
	isString bool
	node     *yamlv3.Node
}

// ReadDocumentVersion reads the version key of the first YAML document of b
// as YAML alone, with no decoding of the rest. The value of an integer
// version is what it decodes to as an int64, whatever its spelling (0x2, 02
// and 2 are 2; 010 is 8). The error is a YAML syntax error. Each call reports
// the operation versionread to the operation observer: the node read is a
// parse of the whole document, on top of the body decode, and the hot-path
// budget counts it.
func ReadDocumentVersion(b []byte) (DocumentVersion, error) {
	observeIdentity("versionread")
	var doc yamlv3.Node
	if err := yamlv3.Unmarshal(b, &doc); err != nil {
		return DocumentVersion{}, err
	}
	root := &doc
	if root.Kind == yamlv3.DocumentNode {
		if len(root.Content) == 0 {
			return DocumentVersion{Null: true}, nil
		}
		root = root.Content[0]
	}
	if root.Kind == yamlv3.AliasNode && root.Alias != nil {
		root = root.Alias
	}
	switch {
	case root.Kind == 0:
		return DocumentVersion{Null: true}, nil
	case root.Kind == yamlv3.ScalarNode && root.ShortTag() == "!!null":
		return DocumentVersion{Null: true}, nil
	case root.Kind != yamlv3.MappingNode:
		return DocumentVersion{NotMapping: true}, nil
	}
	var out DocumentVersion
	var value *yamlv3.Node
	count := 0
	for i := 0; i+1 < len(root.Content); i += 2 {
		key, val := root.Content[i], root.Content[i+1]
		if key.Kind == yamlv3.ScalarNode && key.ShortTag() == "!!merge" {
			if mergeSuppliesVersion(val) {
				out.Present, out.NotInteger = true, true
			}
			continue
		}
		name, aliased := keyName(key)
		out.Keys = append(out.Keys, name)
		out.entries = append(out.entries, documentEntry{
			keyText:  name,
			isString: !aliased && key.Kind == yamlv3.ScalarNode && key.ShortTag() == "!!str",
			node:     val,
		})
		if name != "version" {
			continue
		}
		count++
		value = val
		if aliased {
			out.Present, out.NotInteger = true, true
		}
	}
	if count == 0 {
		return out, nil
	}
	out.Present = true
	if count > 1 || out.NotInteger || value.Kind != yamlv3.ScalarNode || value.ShortTag() != "!!int" {
		out.NotInteger = true
		return out, nil
	}
	var v int64
	if err := value.Decode(&v); err != nil {
		out.NotInteger = true
		return out, nil
	}
	out.Version = v
	return out, nil
}

// keyName is the text of a mapping key and whether an alias supplied it.
func keyName(key *yamlv3.Node) (string, bool) {
	if key.Kind == yamlv3.AliasNode && key.Alias != nil {
		return key.Alias.Value, true
	}
	return key.Value, false
}

// mergeSuppliesVersion reports whether the value of a merge key, a mapping
// or a list of mappings, directly or through an alias, has a version key.
func mergeSuppliesVersion(n *yamlv3.Node) bool {
	if n.Kind == yamlv3.AliasNode && n.Alias != nil {
		n = n.Alias
	}
	switch n.Kind {
	case yamlv3.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if name, _ := keyName(n.Content[i]); name == "version" {
				return true
			}
		}
	case yamlv3.SequenceNode:
		return slices.ContainsFunc(n.Content, mergeSuppliesVersion)
	}
	return false
}

// VersionError is ParseConfig's refusal of a config.yaml by its version key.
// It carries no path: Load, and config edit for the file it edits, add the
// path of the file they read with In.
type VersionError struct {
	// Found is the integer version the file holds, nil for a file with no
	// version key.
	Found *int64
	// NotInteger is a version key whose value is not a YAML integer.
	NotInteger bool
	// ListsServers is a file whose top level has the key servers, which
	// only an earlier version writes.
	ListsServers bool
}

// Error names the version the file holds, with no path and no remedy: In
// gives the refusal a caller shows, with the path of the file and the steps
// of its direction.
func (e *VersionError) Error() string {
	switch {
	case e.NotInteger:
		return "config.yaml: version is not an integer"
	case e.Found == nil:
		return "config.yaml has no version"
	}
	return "config.yaml is version " + strconv.FormatInt(*e.Found, 10)
}

// In is the refusal of the config.yaml at path: VALIDATION, in the form of a
// parse error, for a version that is not an integer, and CONFIG_VERSION for
// a file with no version or another integer version.
func (e *VersionError) In(path string) *clierr.Error {
	if e.NotInteger {
		msg := versionNotIntegerText(path, ConfigVersion)
		if e.ListsServers {
			msg += "; if the file still has the key servers, an earlier release wrote it: follow the upgrade steps in the release notes of this release instead"
		}
		return clierr.New(clierr.CodeValidation, msg).WithCause(e)
	}
	if e.Found == nil {
		dir := filepath.Dir(path)
		if credentialsFileIsCurrent(dir) {
			return configOverwrittenError(path)
		}
		if accounts := keychainAccountsOfThisVersion(dir); len(accounts) > 0 {
			return keychainConfigOverwrittenError(path, accounts)
		}
	}
	return ErrConfigVersion(path, e.Found, ConfigVersion)
}

// keychainAccountsOfThisVersion is the keychain accounts, sorted, that dir's
// identity records of this version name: the account of each profile and
// plugin login record, and the account a pending record reverts to. It is
// empty when the directory has no identity records, or only those of an
// earlier version. It reads the records for a message alone, with no lock,
// and skips a record it cannot read as one of this version: every command
// loads config.yaml through this refusal, the recording controls of
// telemetry included, which take no lock, and a command that uses a record
// reads it again through the contained reader. It trusts what the contained
// reader trusts: a directory that openIdentityRoot would refuse (a symlink,
// not a directory, another owner, permissions others can use) names no
// account, every read goes through the opened root, and an entry that is not
// a regular file is skipped, so a link to another directory's record is
// never named. A record's id must be hex and its key must name its own file,
// as the reader requires.
func keychainAccountsOfThisVersion(dir string) []string {
	path := identityDirPath(dir)
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir() || checkIdentityDirOwnership(fi) != nil {
		return nil
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	d, err := root.Open(".")
	if err != nil {
		return nil
	}
	entries, err := d.ReadDir(-1)
	_ = d.Close()
	if err != nil {
		return nil
	}
	var accounts []string
	for _, e := range entries {
		name := e.Name()
		if !isLowerHex(name, identityNameLen) || !e.Type().IsRegular() {
			continue
		}
		data, err := root.ReadFile(name)
		if err != nil {
			continue
		}
		if dv, err := ReadDocumentVersion(data); err != nil || dv.NotInteger || !dv.Present || dv.Version != identityVersion {
			continue
		}
		var rec struct {
			Entry string `yaml:"entry"`
			ID    string `yaml:"id"`
			Prior *struct {
				ID string `yaml:"id"`
			} `yaml:"prior"`
		}
		if yamlv3.Unmarshal(data, &rec) != nil || keyFileName(rec.Entry) != name {
			continue
		}
		entry, ok := entryOfCredentialKey(rec.Entry)
		if !ok || !isLowerHex(rec.ID, identityIDLen) {
			continue
		}
		accounts = append(accounts, keychainAccount(rec.ID, entry))
		if rec.Prior != nil && isLowerHex(rec.Prior.ID, identityIDLen) {
			accounts = append(accounts, keychainAccount(rec.Prior.ID, entry))
		}
	}
	slices.Sort(accounts)
	return slices.Compact(accounts)
}

// keychainConfigOverwrittenError is the CONFIG_VERSION refusal of a
// config.yaml with no version in a directory whose identity records are of
// this version: an earlier version rewrote the config file of a keychain
// directory this version wrote, and dropped its profiles and kubectl logins.
// Their tokens stay valid on the server until they expire, if they have an
// expiry: Rancher's token lifetime settings can give a token none. The
// earlier version's logout removes neither them nor their keychain entries,
// which only the records name: the message names each entry while the
// records are there. The revoke is left to the Rancher UI, for a token
// nothing uses: kubectl, on this machine or another, may still use some of
// them, and neither a token's description, its user nor config status tells
// a token kubectl uses from one nothing uses.
func keychainConfigOverwrittenError(path string, accounts []string) *clierr.Error {
	dir := filepath.Dir(path)
	details := clierr.ConfigVersionDetails{File: path, ExpectedVersion: ConfigVersion}
	msg := clierr.Text(fmt.Sprintf("%s has no version: an earlier release of the CLI wrote over this release's config file. This release reads only version %d. "+
		"The identity records in %s are still this release's. The tokens of the profiles and kubectl logins that the earlier release dropped stay valid on the server "+
		"until they expire, if they expire, and the earlier release's logout does not remove them or their keychain entries. "+
		"Revoke such a token in the Rancher UI only when nothing uses it (kubectl, on this machine or another, may still use some of them), "+
		"and delete the %s keychain entries whose account names are %s",
		path, ConfigVersion, identityDirPath(dir), keyringService, strings.Join(accounts, ", ")),
		clierr.Lead("; to use this release, run with the earlier release first: "), clierr.NewCommand("auth logout").Flag("--all"),
		"; then remove the directory "+clierr.ShellQuote(dir)+", log in again, and set the settings the old file had again: readOnly, telemetry, completion, the credential store and token reuse")
	return clierr.New(clierr.CodeConfigVersion, msg).WithDetails(details)
}

// versionNotIntegerText is the refusal of the versioned file at path whose
// version key holds a value that is not an integer, in the form of a parse
// error.
func versionNotIntegerText(path string, expected int64) string {
	return fmt.Sprintf("parsing %s: version must be the integer %d for this release of the CLI, and the file has another value there; "+
		"if a newer release wrote the file, run that release; if the value was typed by hand, set version: %d",
		path, expected, expected)
}

// versionNotIntegerError is VALIDATION with versionNotIntegerText, for a
// versioned file of the directory other than config.yaml.
func versionNotIntegerError(path string, expected int64) *clierr.Error {
	return clierr.New(clierr.CodeValidation, versionNotIntegerText(path, expected))
}

// ErrCredentialFileVersion marks the CONFIG_VERSION refusal of a file that
// holds or names stored credentials: credentials.yaml, the credential store
// change record and an identity record.
var ErrCredentialFileVersion = errors.New("another release of the CLI wrote a credential file of this directory")

// IsCredentialFileVersionError reports whether err is the CONFIG_VERSION
// refusal of credentials.yaml, the credential store change record or an
// identity record.
func IsCredentialFileVersionError(err error) bool { return errors.Is(err, ErrCredentialFileVersion) }

// credentialsFileIsCurrent reports whether dir's credentials.yaml is of the
// version this build writes. Only the version key is read: the answer picks
// the message of a config.yaml with no version, and no token is read.
func credentialsFileIsCurrent(dir string) bool {
	b, err := readFile(CredentialsFilePath(dir))
	if err != nil {
		return false
	}
	dv, err := ReadDocumentVersion(b)
	return err == nil && dv.Present && !dv.NotInteger && dv.Version == CredentialsVersion
}

// configOverwrittenError is the CONFIG_VERSION refusal of a config.yaml with
// no version beside a credentials.yaml of this version: an earlier version
// rewrote the config file of a directory this version wrote, and dropped its
// profiles. Their tokens stay valid on the server until they expire, if they
// have an expiry: Rancher's token lifetime settings can give a token none.
// The earlier version's logout does not know them. The revoke is left to the
// Rancher UI, for a token nothing uses: kubectl, on this machine or
// another, may still use some of them, and neither a token's description,
// its user nor config status tells a token kubectl uses from one nothing
// uses.
func configOverwrittenError(path string) *clierr.Error {
	dir := filepath.Dir(path)
	details := clierr.ConfigVersionDetails{File: path, ExpectedVersion: ConfigVersion}
	msg := clierr.Text(fmt.Sprintf("%s has no version: an earlier release of the CLI wrote over this release's config file. %s is still version %d. "+
		"This release reads only version %d. The tokens of the profiles that the earlier release dropped stay valid on the server until they expire, if they expire, "+
		"and the earlier release's logout does not know them. Revoke such a token in the Rancher UI only when nothing uses it (kubectl, on this machine or another, may still use some of them)",
		path, CredentialsFilePath(dir), CredentialsVersion, ConfigVersion),
		clierr.Lead("; to use this release, run with the earlier release first: "), clierr.NewCommand("auth logout").Flag("--all"),
		"; then remove the directory "+clierr.ShellQuote(dir)+", log in again, and set the settings the old file had again: readOnly, telemetry, completion, the credential store and token reuse")
	return clierr.New(clierr.CodeConfigVersion, msg).WithDetails(details)
}

// IsVersionNotInteger reports whether err is the VALIDATION refusal of a
// config.yaml whose version is present and not an integer. The exec plugin
// returns that refusal unchanged wherever its load meets it.
func IsVersionNotInteger(err error) bool {
	ve, ok := errors.AsType[*VersionError](err)
	return ok && ve.NotInteger
}

// IsConfigValidationRefusal reports whether err is a VALIDATION refusal of a
// config.yaml the exec plugin returns unchanged wherever its load meets it: a
// version that is not an integer (IsVersionNotInteger), or a body no build of
// this version writes (BodyError).
func IsConfigValidationRefusal(err error) bool {
	if IsVersionNotInteger(err) {
		return true
	}
	_, ok := errors.AsType[*BodyError](err)
	return ok
}

// ErrConfigVersion is the CONFIG_VERSION refusal of the versioned file at
// path, which holds the version found (nil for none) where this build
// writes expected. An earlier version's file gets the steps that start the
// directory again with this version; a newer version's file gets the newer
// build, never a removal or a logout: that build still works with the
// directory.
func ErrConfigVersion(path string, found *int64, expected int64) *clierr.Error {
	return configVersionError(path, path, filepath.Dir(path), found, expected)
}

// configVersionError is the CONFIG_VERSION refusal of the versioned file at
// path, named in the message by subject, in the config directory dir: the
// directory the steps for an earlier version's file remove.
func configVersionError(subject, path, dir string, found *int64, expected int64) *clierr.Error {
	details := clierr.ConfigVersionDetails{File: path, FoundVersion: found, ExpectedVersion: expected}
	reads := fmt.Sprintf("this release of the CLI reads only version %d", expected)
	if found != nil && *found > expected {
		msg := fmt.Sprintf("%s is version %d: a newer release of the CLI wrote it, and %s; run the newer release that wrote it, or install it",
			subject, *found, reads)
		return clierr.New(clierr.CodeConfigVersion, msg).WithDetails(details)
	}
	has := "has no version"
	if found != nil {
		has = "is version " + strconv.FormatInt(*found, 10)
	}
	msg := clierr.Text(fmt.Sprintf("%s %s: an earlier release of the CLI wrote it, and %s", subject, has, reads),
		clierr.Lead("; to use this release, run with the earlier release first: "), clierr.NewCommand("auth logout").Flag("--all"),
		"; then remove the directory "+clierr.ShellQuote(dir)+", log in again, and set the settings the old file had again: readOnly, telemetry, completion, the credential store and token reuse")
	return clierr.New(clierr.CodeConfigVersion, msg).WithDetails(details)
}
