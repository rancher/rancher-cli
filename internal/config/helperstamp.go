package config

import (
	"errors"
	"io/fs"
	"os"
	"syscall"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// ErrConfigChangedDuringRead is the cause of the refusal of a credential a
// credential helper returned, or the keychain or the file store held, while
// the directory's binding stamp moved away from the config the read was
// resolved against.
var ErrConfigChangedDuringRead = errors.New("config.yaml changed while a credential was read from the credential helper")

// IsConfigChangedDuringRead reports whether err is that refusal.
func IsConfigChangedDuringRead(err error) bool { return errors.Is(err, ErrConfigChangedDuringRead) }

// configChangedDuringReadError is the refusal: retryable, since the token was
// dropped before anything was sent with it. A caller that resolves the read
// once more against config.yaml as it is now catches it on its first read;
// on the second read, or for a caller that does not, it is the error. seen is
// what the check found, which SecondReadError compares.
func configChangedDuringReadError(seen stampSeen) *clierr.Error {
	text := "config.yaml changed while a credential was read from the credential helper: the credential was not used, and nothing was sent with it; try again"
	if seen.stored {
		text = "config.yaml changed after this command read it, and the stored credential may belong to another login: the credential was not used, and nothing was sent with it; try again"
	}
	return clierr.Retryable(clierr.CodeConflict, text).WithCause(seen)
}

// stampSeen is what one refused check found: the binding stamp file's value
// (empty when the file is absent or cannot be used), whether it could be
// used, the bindingStamp of the config the read was judged against, the
// name the read was for, and whether the read was of a stored credential (the
// keychain or the file store) rather than a credential helper's. It is
// ErrConfigChangedDuringRead to errors.Is.
type stampSeen struct {
	stamp       string
	usable      bool
	configStamp string
	name        string
	stored      bool
}

func (s stampSeen) Error() string {
	if s.stored {
		return "config.yaml changed after the command read it, before its stored credential was read"
	}
	return ErrConfigChangedDuringRead.Error()
}
func (stampSeen) Unwrap() error { return ErrConfigChangedDuringRead }

// ErrBindingStampMismatch is the cause of the refusal of a stored credential (a
// credential helper's token, or one of the keychain or the file store) when the
// binding stamp file and config.yaml disagree and stay so.
var ErrBindingStampMismatch = errors.New("the binding stamp file does not match config.yaml")

// SecondReadError is the error of a read resolved once more after first, the
// refusal of the first read, gave second. When both are refusals of a stamp
// check and neither the stamp file nor config.yaml's bindingStamp changed
// between them, nothing moved during the second read: the two files disagree
// and stay so (a config write that failed between them, a stamp file damaged
// or removed, a config.yaml written with no bindingStamp), and running the
// command again would give the same refusal. That is the refusal of its own
// bindingStampMismatchError builds, not retryable, whose remedy is a login: a
// login reads no helper credential and writes both files. Any other second
// is returned as it is.
func SecondReadError(dir string, first, second error) error {
	a, aok := errors.AsType[stampSeen](first)
	b, bok := errors.AsType[stampSeen](second)
	if !aok || !bok || a.stamp != b.stamp || a.usable != b.usable || a.configStamp != b.configStamp {
		return second
	}
	if b.stored {
		return storedStampMismatchError(dir, b.name)
	}
	return bindingStampMismatchError(dir, b.name)
}

// OnePassReadError is the error a reader that reads a credential once (a
// credential helper's, the keychain's or the file store's), and never
// resolves the read again, gives for err, its read's error. When err is the
// refusal of a stamp check, config.yaml and the binding stamp file are read
// again: when neither changed since the check and they still disagree, the
// two files disagree and stay so, and the error is the refusal of
// bindingStampMismatchError or storedStampMismatchError, whose remedy is a
// login, as for a reader that resolves the read again (SecondReadError).
// When config.yaml cannot be loaded now, that error is returned. Any other
// err, and a refusal after which something moved, is returned as it is.
func OnePassReadError(dir string, err error) error {
	seen, ok := errors.AsType[stampSeen](err)
	if !ok || dir == "" {
		return err
	}
	cfg, lerr := Load(FilePath(dir))
	if lerr != nil {
		return lerr
	}
	if seen.stored {
		if cerr := checkStoredTokenStamp(cfg, seen.name); cerr != nil {
			return SecondReadError(dir, err, cerr)
		}
		return err
	}
	if cerr := checkBindingStampAfterGet(dir, cfg, seen.name, false); cerr != nil {
		return SecondReadError(dir, err, cerr)
	}
	return err
}

// bindingStampMismatchError is the refusal of a credential helper's token
// while the binding stamp file and config.yaml disagree. Its remedy logs in
// to the profile the read was for; a kubectl login gets the login of any
// profile, which writes both files too.
func bindingStampMismatchError(dir, name string) *clierr.Error {
	return stampMismatchError(dir, name, "a credential helper's token")
}

// storedStampMismatchError is bindingStampMismatchError for a stored
// credential, read from the keychain or the file store.
func storedStampMismatchError(dir, name string) *clierr.Error {
	return stampMismatchError(dir, name, "a stored credential")
}

// stampMismatchError is the refusal of a credential, which what names, while
// the binding stamp file and config.yaml disagree.
func stampMismatchError(dir, name, what string) *clierr.Error {
	text := "the file " + BindingStampPath(dir) + " does not match config.yaml (a config write that failed, or a file changed by hand): " +
		what + " is not used until they match; log in again to write both"
	if login, ok := LoginHintFor(name); ok {
		return clierr.New(clierr.CodeConflict, clierr.Text(text, clierr.Lead(": "), login)).
			WithHintCommand(login).
			WithCause(ErrBindingStampMismatch)
	}
	// A hint runs as written: the login of a kubectl login's read names a
	// placeholder, which only the message carries.
	return clierr.New(clierr.CodeConflict, clierr.Text(text+"; <new-name> stands for a name of your choice", clierr.Lead("; run: "), clierr.NewCommand(LoginWords).Placeholder("<new-name>"))).
		WithCause(ErrBindingStampMismatch)
}

// checkBindingStampAfterGet reads the binding stamp after a credential
// helper's get and compares it with the stamp cfg carries now. A credential
// helper keeps no record of which login of a name it holds: a login by an
// earlier version under a profile's name writes the stamp, then config.yaml,
// then its own token into the same helper slot: a token read after a stamp
// that moved may be that login's. An absent or damaged stamp file counts as
// moved: a token read with it cannot be told apart from that case. A nil cfg
// judges nothing. name is the name the read was for.
//
// unstamped also accepts a directory that has no stamp at all: cfg carries no
// bindingStamp and the stamp file does not exist after the get. A login by an
// earlier version writes the stamp file before it writes config.yaml or the
// helper slot, so with neither, no such login can have changed what the helper
// holds. Only the read of auth login --from-helper (ReadHelperCredential) asks
// for it: in a new directory whose credential helper cannot store, it is the
// first command that reads the helper.
func checkBindingStampAfterGet(dir string, cfg *Config, name string, unstamped bool) error {
	if cfg == nil {
		return nil
	}
	stamp, ok := readBindingStamp(dir)
	if ok && stamp != "" && stamp == cfg.BindingStamp {
		return nil
	}
	if unstamped && cfg.BindingStamp == "" && bindingStampAbsent(dir) {
		return nil
	}
	return configChangedDuringReadError(stampSeen{stamp: stamp, usable: ok, configStamp: cfg.BindingStamp, name: name})
}

// bindingStampAbsent reports whether dir has no binding stamp file: nothing
// is at its path. A path below a plain file counts as absent, as Windows
// reads it: nothing can be stored there.
func bindingStampAbsent(dir string) bool {
	_, err := os.Lstat(BindingStampPath(dir))
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// checkStoredTokenStamp judges a credential read from the keychain or the file
// store for a caller that resolved the read from cfg: the binding stamp read
// after the read must be the one cfg carries. Those stores keep the token
// under the profile's name. A config write that deletes the profile, creates
// it again, or records another user or URL for it advances the stamp
// (Config.Write): a token read after the stamp moved may be a later login's
// while cfg still records the earlier one. A directory that has no stamp at
// all (cfg carries no bindingStamp and the stamp file does not exist)
// passes: no such login has written it. A nil cfg, or one that names no
// file, judges nothing. name is the name the read was for.
func checkStoredTokenStamp(cfg *Config, name string) error {
	if cfg == nil || cfg.dir() == "" {
		return nil
	}
	if err := checkBindingStampAfterGet(cfg.dir(), cfg, name, true); err != nil {
		return storedRead(err)
	}
	return nil
}

// storedRead marks the refusal of a stamp check as one of a stored
// credential's read, for its wording.
func storedRead(err error) error {
	seen, ok := errors.AsType[stampSeen](err)
	if !ok {
		return err
	}
	seen.stored = true
	return configChangedDuringReadError(seen)
}

// ConfigBoundReader is a store whose credential read is judged against the
// config its caller resolved the read from: a credential helper's, directly
// or through the lazy store.
type ConfigBoundReader interface {
	GetTokenFor(ref ServerRef, cfg *Config) (string, error)
}

// TokenReader is the one call a credential read makes.
type TokenReader interface {
	GetToken(ref ServerRef) (string, error)
}

// GetTokenFor reads ref's stored credential from store for a caller that
// resolved ref from cfg. The answer is used only when the binding stamp read
// after the read is the one cfg carries: a credential helper's
// (checkBindingStampAfterGet), and a token or a miss of the keychain or the
// file store (checkStoredTokenStamp). Otherwise the read fails with the error
// IsConfigChangedDuringRead reports, and the caller loads config.yaml again
// and resolves the read once more. Any other error of the store is returned
// as it came.
func GetTokenFor(store TokenReader, cfg *Config, ref ServerRef) (string, error) {
	if b, ok := store.(ConfigBoundReader); ok {
		return b.GetTokenFor(ref, cfg)
	}
	tok, err := store.GetToken(ref)
	if err != nil && !errors.Is(err, ErrNoToken) {
		return "", err
	}
	if cerr := checkStoredTokenStamp(cfg, ref.Name); cerr != nil {
		return "", cerr
	}
	return tok, err
}
