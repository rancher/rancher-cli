package config

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	yamlv3 "gopkg.in/yaml.v3"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/yamlwrite"
)

const (
	identityDirName  = "credstore-id"
	identityLockName = "credstore-id.lock"
	identityVersion  = 1
	identityDirPerm  = 0o700
	identityFilePerm = 0o600
	// identityIDLen is a keychain account id in lower-case hex: 128 random
	// bits, wide enough that two directories that never shared a file never
	// share an account.
	identityIDLen = 32
	// identityFingerprintLen is a hex HMAC-SHA256.
	identityFingerprintLen = 64
	// identityNameLen is a hex SHA-256 file name.
	identityNameLen = 64
)

// identityState is what a record says about the credential write it
// describes: pending means a write was started and its outcome is not yet
// known, active means the keychain slot holds what this record fingerprints.
type identityState string

const (
	identityActive  identityState = "active"
	identityPending identityState = "pending"
)

// identityObserverFn counts the filesystem operations the identity records
// cost, so a test can assert the credential read path's operation count
// rather than its wall time. Nil in production; set via
// SetIdentityObserverForTest. Operations: "dirstat", "diropen",
// "recordstat", "recordread", "recordwrite", "recordremove", "list",
// "stampread", "manifeststat", "configload", the store's reads of the two
// cache files, "tokencacheread" and "notinuseread", and "cachedirstat", a
// stat of a directory a cache record is judged by.
var identityObserverFn func(op string)

// SetIdentityObserverForTest installs the identity-operation observer for
// the current test run. The calling test must not use t.Parallel(): the
// observer is a package-level seam.
func SetIdentityObserverForTest(fn func(op string)) (restore func()) {
	prev := identityObserverFn
	identityObserverFn = fn
	return func() { identityObserverFn = prev }
}

// identityWriteHook lets a test fail one record write in the middle of a
// login, which is the only way to reach the paths that settle or revert a
// record after the credential write has already been decided. Nil in
// production; set via SetIdentityWriteHookForTest.
var identityWriteHook func() error

// SetIdentityWriteHookForTest installs the record-write failure hook for
// the current test run. The calling test must not use t.Parallel(): the
// hook is a package-level seam.
func SetIdentityWriteHookForTest(fn func() error) (restore func()) {
	prev := identityWriteHook
	identityWriteHook = fn
	return func() { identityWriteHook = prev }
}

// WriteIdentityRecordFileForTest writes data as the file name in dir's
// identity record directory, created the way every record write creates
// both: on Windows the directory gets its owner-only access list on each
// write, and the file one of its own, which a file written with
// os.WriteFile into that directory would lose to the directory's
// hardening. It returns the file's path. For tests that place a record no
// write of this build makes.
func WriteIdentityRecordFileForTest(dir, name string, data []byte) (string, error) {
	root, err := createIdentityRoot(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	f, err := createFileHook(root, name, identityFilePerm)
	if err != nil {
		return "", err
	}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Close()); err != nil {
		return "", err
	}
	return filepath.Join(identityDirPath(dir), name), nil
}

func observeIdentity(op string) {
	if identityObserverFn != nil {
		identityObserverFn(op)
	}
}

// identityRecord is the keychain identity of one profile or kubectl login,
// written ahead of the credential it describes. It is the only thing that names
// the keychain account of that profile or kubectl login: an absent record means
// nothing was ever stored for it under this directory's identity, and a record
// that does not parse is an error before any keychain access rather than a
// reason to create a new one.
type identityRecord struct {
	Version     FileVersion    `json:"version"`
	Entry       string         `json:"entry"`
	State       identityState  `json:"state"`
	ID          string         `json:"id"`
	Fingerprint string         `json:"fingerprint"`
	Prior       *identityPrior `json:"prior,omitempty"`
}

// identityPrior is the identity a pending write reverts to when the write
// turns out not to have landed: the account that held the entry's
// credential before, and the fingerprint of what it held.
type identityPrior struct {
	ID          string `json:"id"`
	Fingerprint string `json:"fingerprint"`
}

// Account is the keychain account this record's credential lives under.
func (r identityRecord) Account() string { return keychainAccount(r.ID, r.Entry) }

// PriorAccount is the keychain account the entry's credential lived under
// before a pending write, empty when the write had nothing to revert to.
func (r identityRecord) PriorAccount() string {
	if r.Prior == nil {
		return ""
	}
	return keychainAccount(r.Prior.ID, r.Entry)
}

// identityDirPath is the directory of per-entry identity records. It sits
// beside credstore-pin and is machine-local for the same reason: it binds
// this copy of the directory to accounts in this machine's keychain.
func identityDirPath(dir string) string { return filepath.Join(dir, identityDirName) }

// The kind prefixes of the names a credential is stored under in the
// keychain and in its identity record: a profile's, and a plugin login's
// (whose name starts with ExecLoginPrefix). An earlier version stored a
// credential under the name alone; this build never computes such a name.
const (
	profileKeyPrefix     = "profile:"
	pluginLoginKeyPrefix = "plugin-login:"
)

// keyPrefix is the kind prefix of entry's credential.
func keyPrefix(entry string) string {
	if IsExecLoginEntryName(entry) {
		return pluginLoginKeyPrefix
	}
	return profileKeyPrefix
}

// credentialKey is the name entry's identity record carries and is filed
// under: the kind prefix, then the name.
func credentialKey(entry string) string { return keyPrefix(entry) + entry }

// entryOfCredentialKey is the profile or plugin login a record's key names,
// and false for a key with no kind prefix of this build or whose prefix is
// not the kind of the name after it.
func entryOfCredentialKey(key string) (string, bool) {
	for _, prefix := range []string{profileKeyPrefix, pluginLoginKeyPrefix} {
		if name, ok := strings.CutPrefix(key, prefix); ok && name != "" && keyPrefix(name) == prefix {
			return name, true
		}
	}
	return "", false
}

// identityFileName is the record file name for an entry: the lower-case hex
// SHA-256 of its credential key. Entry names are free positionals, so a
// name-derived file name would collide on a case-insensitive filesystem,
// could nest or traverse, and could name an alternate data stream.
func identityFileName(entry string) string { return keyFileName(credentialKey(entry)) }

// IdentityRecordPath is the path of the identity record of the profile or
// plugin login entry in dir.
func IdentityRecordPath(dir, entry string) string {
	return filepath.Join(identityDirPath(dir), identityFileName(entry))
}

// keyFileName is the record file name of a credential key.
func keyFileName(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

// maxKeychainAccount is the longest keychain account the CLI writes. It
// stays under the 513 characters Windows allows a credential's user name
// and leaves room in the 4096-byte command macOS's security tool takes.
const maxKeychainAccount = 500

// MaxEntryNameLength is the longest profile or plugin login name whose
// credential can be stored under every operating system: the account is the
// longer kind prefix, the entry's identity, a colon and the name.
const MaxEntryNameLength = maxKeychainAccount - len(pluginLoginKeyPrefix) - identityIDLen - len(":")

// MaxProfileNameLength is the longest profile name whose credential can be
// stored under every operating system: the account is the profile prefix,
// the profile's identity, a colon and the name.
const MaxProfileNameLength = maxKeychainAccount - len(profileKeyPrefix) - identityIDLen - len(":")

// keychainAccount is the keychain user field for an entry's credential:
// the kind prefix, the entry's identity, a colon and the entry name. It is
// the one constructor: every raw keyring call in this package spells the
// account the same way.
func keychainAccount(id, entry string) string { return keyPrefix(entry) + id + ":" + entry }

// randomHex returns n random bytes in lower-case hex.
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// newKeychainAccountID generates a keychain account id: 128 random bits in
// lower-case hex.
func newKeychainAccountID() (string, error) { return randomHex(identityIDLen / 2) }

// credentialFingerprint is HMAC-SHA256 of the token under the entry's
// account id, in hex. A keyed hash of a high-entropy bearer token in an
// owner-only machine-local file discloses nothing usable, and it is what
// lets a directory tell a credential it stored from one another directory
// sharing the same account stored since.
func credentialFingerprint(id, token string) string {
	mac := hmac.New(sha256.New, []byte(id))
	mac.Write([]byte(token))
	return hex.EncodeToString(mac.Sum(nil))
}

// isLowerHex reports whether s is exactly n lower-case hex characters.
func isLowerHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		switch {
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f':
		default:
			return false
		}
	}
	return true
}

// ErrCredentialIdentity marks every error the identity layer raises for
// an entry: the record could not be read, parsed or trusted, or the
// directory holding it could not be. It rides as the cause of the typed
// error a caller renders, so a reader can tell "this directory cannot say
// who this entry is" from "the store could not be reached". The two are
// opposite verdicts at a credential read: the second may be retried
// against another candidate, the first must not be, because the next
// candidate is a different user.
var ErrCredentialIdentity = errors.New("the identity record for this profile or kubectl login cannot be read")

// IsCredentialIdentityError reports whether err came from the identity
// layer. Callers outside this package branch on it rather than on an
// error code: the code these errors carry is VALIDATION, which unrelated
// failures use too.
func IsCredentialIdentityError(err error) bool { return errors.Is(err, ErrCredentialIdentity) }

// identityError renders a broken identity state. The remedy names the
// keychain step before the file step because the file is the only place
// the id is written: once it is gone, no command can address the accounts
// it named. It spells the account as keychainAccount builds it, with the id
// left for the operator to fill in from the file.
func identityError(dir, entry, problem string) error {
	path := filepath.Join(identityDirPath(dir), identityFileName(entry))
	err := clierr.New(clierr.CodeValidation, fmt.Sprintf(
		"the identity record for %s is %s: %s; note the id in it, delete the %s keychain entry whose account name is %s, then delete the file and log in again",
		clierr.ShellQuote(entry), problem, path, keyringService, keychainAccount(identityIDPlaceholder, entry)))
	return withLoginHint(err, entry).WithCause(ErrCredentialIdentity)
}

// identityIDPlaceholder stands for the id of a record in the account name an
// identity record refusal names.
const identityIDPlaceholder = "<that id>"

// identityListError renders a file in credstore-id/ that is named like a
// record and cannot be read as one. The enumerator is what `logout --all`
// reaches every entry through, so one such file stops it for the whole
// directory rather than leaving a credential nothing else names.
func identityListError(dir, name, problem string) error {
	return clierr.New(clierr.CodeValidation, fmt.Sprintf(
		"the identity record %s %s; move it aside and log in again - until then no profile or kubectl login in this directory can be logged out",
		filepath.Join(identityDirPath(dir), name), problem)).
		WithHintCommand(clierr.NewCommand(LoginWords)).
		WithCause(ErrCredentialIdentity)
}

// identityDirError renders a credstore-id directory that cannot be trusted.
// It is refused before any keychain access: the records inside name the
// accounts this directory's credentials live under.
func identityDirError(dir, problem string) error {
	return clierr.New(clierr.CodeValidation, fmt.Sprintf(
		"the credential identity directory %s is %s; move it aside and log in again",
		identityDirPath(dir), problem)).
		WithHintCommand(clierr.NewCommand(LoginWords)).
		WithCause(ErrCredentialIdentity)
}

// openIdentityRoot opens credstore-id for contained access. os.OpenRoot
// follows symlinks in its own argument, so the refusal has to happen
// first: one Lstat rejects a symlink, a non-directory, a foreign owner and
// permissions anyone else can use, and the open then confines every
// later name to that directory. The caller closes the root; an absent
// directory returns an error matching fs.ErrNotExist.
func openIdentityRoot(dir string) (*os.Root, error) {
	path := identityDirPath(dir)
	observeIdentity("dirstat")
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		// Absent is not a failure: the caller reads it as "nothing was
		// stored here", so it stays the bare filesystem error.
		return nil, err
	}
	if err != nil {
		return nil, identityDirError(dir, "unreadable: "+err.Error())
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, identityDirError(dir, "a symlink")
	}
	if !fi.IsDir() {
		return nil, identityDirError(dir, "not a directory")
	}
	if err := checkIdentityDirOwnership(fi); err != nil {
		return nil, identityDirError(dir, err.Error())
	}
	observeIdentity("diropen")
	root, err := os.OpenRoot(path)
	if errors.Is(err, fs.ErrNotExist) {
		// Removed between the stat and the open, by a logout in another
		// process: absent, which the caller reads as "nothing stored
		// here", not a directory that cannot be trusted.
		return nil, err
	}
	if err != nil {
		return nil, identityDirError(dir, "unreadable: "+err.Error())
	}
	return root, nil
}

// createIdentityRoot opens credstore-id, creating it owner-only when it is
// not there yet. Only a credential write reaches it: a read never creates
// the directory, so a file-store directory never grows one.
func createIdentityRoot(dir string) (*os.Root, error) {
	if err := EnsureDir(dir); err != nil {
		return nil, err
	}
	parent, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	// The mode bits are what Unix enforces; the access control list is what
	// Windows enforces. A new directory gets its owner-only list in the call
	// that creates it, with no entry that passes to files: a file in it
	// takes its own list when it is created.
	err = mkdirDir(parent, identityDirName, identityDirPerm, false)
	_ = parent.Close()
	switch {
	case err == nil:
	case errors.Is(err, fs.ErrExist):
		// A directory that exists gets the list on every write: the call is
		// idempotent, and a directory that something else created with
		// another list would otherwise never be repaired.
		if err := hardenACLHook(identityDirPath(dir)); err != nil {
			return nil, err
		}
	default:
		return nil, err
	}
	return openIdentityRoot(dir)
}

// ErrIdentityRecordVersion marks the refusal of an identity record that
// another version of the CLI wrote. It is an ErrCredentialIdentity and an
// ErrCredentialFileVersion too.
var ErrIdentityRecordVersion = fmt.Errorf("%w: %w", ErrCredentialIdentity, ErrCredentialFileVersion)

// IsIdentityRecordVersionError reports whether err is the CONFIG_VERSION
// refusal of an identity record another version of the CLI wrote.
func IsIdentityRecordVersionError(err error) bool { return errors.Is(err, ErrIdentityRecordVersion) }

// identityVersionError is the CONFIG_VERSION refusal of the identity record
// file name in dir's credstore-id, which holds the version found (nil for
// none). The file's name is a hash: the message also names the profile or
// plugin login the record is for, when entry names one.
func identityVersionError(dir, name, entry string, found *int64) error {
	path := filepath.Join(identityDirPath(dir), name)
	subject := "the identity record " + path
	if entry != "" {
		kind := "profile"
		if IsExecLoginEntryName(entry) {
			kind = "kubectl login"
		}
		subject = fmt.Sprintf("the identity record of %s %s (%s)", kind, clierr.ShellQuote(entry), path)
	}
	return configVersionError(subject, path, dir, found, identityVersion).WithCause(ErrIdentityRecordVersion)
}

// recordVersionProblem is why the version of a record cannot be read.
type recordVersionProblem int

const (
	// recordVersionRead is a record whose version was read.
	recordVersionRead recordVersionProblem = iota
	// recordNotMapping is a record whose bytes are not a YAML mapping.
	recordNotMapping
	// recordVersionNotInteger is a record whose version is not an integer.
	recordVersionNotInteger
)

// identityRecordVersion judges the version of a record's bytes before its
// body, the way config.yaml's is judged: a record another version wrote is
// refused even when the rest of it does not decode. It returns the refusal
// of another version (a record with no version is the earlier side), or the
// problem of a record whose version cannot be read, or neither for a record
// of this version.
func identityRecordVersion(dir, name, entry string, data []byte) (recordVersionProblem, error) {
	dv, perr := ReadDocumentVersion(data)
	switch {
	case perr != nil, dv.Null, dv.NotMapping:
		return recordNotMapping, nil
	case dv.NotInteger:
		return recordVersionNotInteger, nil
	case !dv.Present:
		return recordVersionRead, identityVersionError(dir, name, entry, nil)
	case dv.Version != identityVersion:
		found := dv.Version
		return recordVersionRead, identityVersionError(dir, name, entry, &found)
	}
	return recordVersionRead, nil
}

// parseIdentityRecord validates raw record bytes for the entry whose file
// they came from. The version is judged first (identityRecordVersion); every
// other state that is not a valid version-1 record for that entry is an
// error, never a reason to write a fresh one.
func parseIdentityRecord(dir, entry string, data []byte) (*identityRecord, error) {
	if len(data) == 0 {
		return nil, identityError(dir, entry, "empty")
	}
	switch problem, err := identityRecordVersion(dir, identityFileName(entry), entry, data); {
	case err != nil:
		return nil, err
	case problem == recordNotMapping:
		return nil, identityError(dir, entry, "unreadable")
	case problem == recordVersionNotInteger:
		return nil, identityError(dir, entry, "carrying a version that is not an integer")
	}
	var rec identityRecord
	if err := yaml.Unmarshal(data, &rec); err != nil {
		return nil, identityError(dir, entry, "unreadable")
	}
	rec.Version = identityVersion
	if rec.Entry != credentialKey(entry) {
		return nil, identityError(dir, entry, "a record for another profile or kubectl login")
	}
	rec.Entry = entry
	if rec.State != identityActive && rec.State != identityPending {
		return nil, identityError(dir, entry, "in no known state")
	}
	if !isLowerHex(rec.ID, identityIDLen) {
		return nil, identityError(dir, entry, "missing its identity")
	}
	if !isLowerHex(rec.Fingerprint, identityFingerprintLen) {
		return nil, identityError(dir, entry, "missing its fingerprint")
	}
	if rec.Prior != nil {
		if rec.State != identityPending {
			return nil, identityError(dir, entry, "active and still carrying an earlier identity")
		}
		if !isLowerHex(rec.Prior.ID, identityIDLen) || !isLowerHex(rec.Prior.Fingerprint, identityFingerprintLen) {
			return nil, identityError(dir, entry, "carrying an unreadable earlier identity")
		}
	}
	return &rec, nil
}

// readIdentityRecord returns the entry's record, or (nil, nil) when the
// directory or the file is absent - nothing was ever stored for the entry
// under this directory's identity. Reads take no lock: a record is written
// by an atomic rename, so a reader sees one whole version or the previous
// one.
func readIdentityRecord(dir, entry string) (*identityRecord, error) {
	root, err := openIdentityRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	name := identityFileName(entry)
	observeIdentity("recordstat")
	fi, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, identityError(dir, entry, "unreadable")
	}
	// os.Root follows a symlink that stays inside the root, so the link has
	// to be refused by name here; a record is always a regular file.
	if fi.Mode()&os.ModeSymlink != 0 {
		return nil, identityError(dir, entry, "a symlink")
	}
	if fi.IsDir() {
		return nil, identityError(dir, entry, "a directory")
	}
	if !fi.Mode().IsRegular() {
		return nil, identityError(dir, entry, "not a regular file")
	}
	observeIdentity("recordread")
	data, err := root.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		// Removed between the stat and the read, by a logout in another
		// process: the same answer this read would give a moment later,
		// and not the broken identity whose remedy names keychain
		// entries that are still live.
		return nil, nil
	}
	if err != nil {
		return nil, identityError(dir, entry, "unreadable")
	}
	return parseIdentityRecord(dir, entry, data)
}

// listIdentityRecords returns every readable record in the directory. Only
// names of exactly the hex length a SHA-256 produces are considered, so the
// writer's temporary files and anything else left beside them are skipped
// rather than parsed as a record.
func listIdentityRecords(dir string) ([]identityRecord, error) {
	root, err := openIdentityRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	observeIdentity("list")
	d, err := root.Open(".")
	if err != nil {
		return nil, identityDirError(dir, "unreadable: "+err.Error())
	}
	entries, err := d.ReadDir(-1)
	_ = d.Close()
	if err != nil {
		return nil, identityDirError(dir, "unreadable: "+err.Error())
	}

	var out []identityRecord
	for _, e := range entries {
		name := e.Name()
		if !isLowerHex(name, identityNameLen) {
			continue
		}
		// A name spelled like a record is a record: refusing it here is
		// the verdict a reader of the same file gets, so one file cannot
		// stop a command and be skipped by an enumeration of the same
		// directory.
		if !e.Type().IsRegular() {
			return nil, identityListError(dir, name, "is not a regular file")
		}
		observeIdentity("recordread")
		data, err := root.ReadFile(name)
		if errors.Is(err, fs.ErrNotExist) {
			// Removed between the directory read and this one: an entry
			// another process has just logged out is not an entry this
			// one has to reach.
			continue
		}
		if err != nil {
			return nil, identityListError(dir, name, fmt.Sprintf("is unreadable: %v", err))
		}
		// The version is judged before the body: a record another version
		// wrote stops the enumeration with that version's refusal, even when
		// its body does not decode.
		switch problem, err := identityRecordVersion(dir, name, recordEntryName(data, name), data); {
		case err != nil:
			return nil, err
		case problem == recordNotMapping:
			return nil, identityListError(dir, name, "does not parse")
		case problem == recordVersionNotInteger:
			return nil, identityListError(dir, name, "has a version that is not an integer")
		}
		var probe identityRecord
		if err := yaml.Unmarshal(data, &probe); err != nil {
			return nil, identityListError(dir, name, "does not parse")
		}
		// A record filed under its own key, a key with no kind prefix of this
		// build, is not a profile's or a plugin login's: an earlier version
		// wrote it, under an account this build never computes. Any other
		// record whose key is not its file name's - a prefixed entry's file
		// holding an unprefixed key or none - is refused, as the reader of
		// that entry refuses it.
		entry, ok := entryOfCredentialKey(probe.Entry)
		if !ok && keyFileName(probe.Entry) == name {
			continue
		}
		if !ok || keyFileName(probe.Entry) != name {
			return nil, identityListError(dir, name, "names a profile or kubectl login it is not the record for")
		}
		rec, err := parseIdentityRecord(dir, entry, data)
		if err != nil {
			return nil, err
		}
		out = append(out, *rec)
	}
	return out, nil
}

// recordEntryName is the profile or plugin login a record's bytes name,
// read as YAML alone, when the record file name is that entry's; ""
// otherwise. It lets the refusal of a record another version wrote name the
// entry even when the rest of the record does not decode.
func recordEntryName(data []byte, name string) string {
	var v struct {
		Entry string `yaml:"entry"`
	}
	if yamlv3.Unmarshal(data, &v) != nil || keyFileName(v.Entry) != name {
		return ""
	}
	entry, _ := entryOfCredentialKey(v.Entry)
	return entry
}

// writeIdentityRecord writes the entry's record atomically inside the
// contained directory. atomicWriteFile is not enough here: it refuses a
// symlink at the final path only, and its directory creation and temporary
// file follow a symlinked parent, which is exactly the directory this
// record's containment has to hold. Callers hold the identity lock.
func writeIdentityRecord(dir string, rec identityRecord) error {
	if identityWriteHook != nil {
		if err := identityWriteHook(); err != nil {
			return err
		}
	}
	onDisk := rec
	onDisk.Entry = credentialKey(rec.Entry)
	data, err := yamlwrite.Marshal(onDisk)
	if err != nil {
		return err
	}
	// Refuse to write a record this package could not read back, so a
	// caller's mistake fails at the write rather than leaving a directory
	// that cannot be used again.
	if _, err := parseIdentityRecord(dir, rec.Entry, data); err != nil {
		return err
	}

	root, err := createIdentityRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	name := identityFileName(rec.Entry)
	// A record that is not a regular file is refused on the way in as it
	// is on the way out: os.Root would rename over a symlink that stays
	// inside the root, destroying whatever it names instead of saying
	// what is wrong.
	switch fi, lerr := root.Lstat(name); {
	case lerr == nil && fi.Mode()&os.ModeSymlink != 0:
		return identityError(dir, rec.Entry, "a symlink")
	case lerr == nil && !fi.Mode().IsRegular():
		return identityError(dir, rec.Entry, "not a regular file")
	case lerr != nil && !errors.Is(lerr, fs.ErrNotExist):
		return identityError(dir, rec.Entry, "unreadable")
	}

	suffix, err := randomHex(8)
	if err != nil {
		return err
	}
	tmp := "." + name + "-" + suffix

	observeIdentity("recordwrite")
	f, err := createFileHook(root, tmp, identityFilePerm)
	if err != nil {
		return err
	}
	// Close before removing: Windows cannot remove a file that is still
	// open, so remove-before-close silently leaks the temporary file there.
	closeAndRemove := func() {
		_ = f.Close()
		_ = root.Remove(tmp)
	}
	if _, err := f.Write(data); err != nil {
		closeAndRemove()
		return err
	}
	if err := f.Sync(); err != nil {
		closeAndRemove()
		return err
	}
	if err := f.Close(); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, name); err != nil {
		_ = root.Remove(tmp)
		return err
	}
	afterWrite("credstore-id " + rec.Entry + " " + string(rec.State))
	return nil
}

// removeIdentityRecord deletes the entry's record; an absent record is not
// an error. Callers hold the identity lock.
func removeIdentityRecord(dir, entry string) error {
	root, err := openIdentityRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	observeIdentity("recordremove")
	switch err := root.Remove(identityFileName(entry)); {
	case err == nil:
		afterWrite("credstore-id " + entry + " removed")
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	return nil
}

// identityLockSem serializes this process's identity-record writers, the
// way configLockSem does for the config lock, and for the same reason: the
// wait has to be cancellable.
var identityLockSem = make(chan struct{}, 1)

// withIdentityLock runs fn while holding <dir>/credstore-id.lock. It is the
// innermost lock in the directory: it is taken while the config lock is
// held, because logins and logouts run under that one, and code holding it
// never acquires another. Reads take it never - only a record write does:
// login, compensation and the delete paths. RANCHER_CLI_CONFIG_NO_LOCK
// skips the flock and keeps the in-process semaphore, exactly as it does
// for the config lock; because records are one file per entry, running
// without the flock can never lose another entry's record.
func withIdentityLock(ctx context.Context, dir string, fn func() error) error {
	return withDirLock(ctx, dir, identityLockName, identityLockSem, nil, nil, fn)
}
