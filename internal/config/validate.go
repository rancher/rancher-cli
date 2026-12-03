package config

import (
	"errors"
	"fmt"
	"strings"
)

// Validate checks a loaded Config's referential integrity - checks Load
// itself never runs (Load only nil-guards the two maps; a dangling default
// profile otherwise surfaces lazily at DefaultProfileEntry()/Effective()
// call time, so repair commands can load a broken file and fix it). It is the seam future config-integrity checks hang
// off; `config edit` is its first caller. Returns a single error joining
// every violation found, or nil when cfg is valid.
func Validate(cfg *Config) error {
	var errs []string

	if cfg.DefaultProfile != "" {
		if _, ok := cfg.Profiles[cfg.DefaultProfile]; !ok {
			errs = append(errs, fmt.Sprintf("defaultProfile %q names no profile", cfg.DefaultProfile))
		}
	}

	// "" means unset (EffectivePolicy falls back to auto); any other value
	// must satisfy the same allowlist OpenStore/NewLazyStore enforce, so
	// Validate cannot reject a policy the runtime accepts.
	if cfg.CredentialStore != "" {
		if err := checkPolicy(cfg.CredentialStore); err != nil {
			errs = append(errs, fmt.Sprintf("credentialStore: %v", err))
		}
	}

	if len(errs) == 0 {
		return nil
	}
	return errors.New(strings.Join(errs, "; "))
}
