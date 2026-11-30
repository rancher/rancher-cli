package config

// Env var names the CLI resolves from the process environment. Centralized
// so a rename touches one line instead of every call site.
const (
	EnvConfigDir         = "RANCHER_CLI_CONFIG_DIR"
	EnvURL               = "RANCHER_CLI_URL"
	EnvToken             = "RANCHER_CLI_TOKEN"
	EnvProfile           = "RANCHER_CLI_PROFILE"
	EnvCACert            = "RANCHER_CLI_CACERT"
	EnvCredentialStore   = "RANCHER_CLI_CREDENTIAL_STORE"
	EnvReadOnly          = "RANCHER_CLI_READONLY"
	EnvOAuthAuthFlow     = "RANCHER_CLI_OAUTH_AUTH_FLOW"
	EnvOAuthCallbackPort = "RANCHER_CLI_OAUTH_CALLBACK_PORT"

	// EnvLegacyOAuthAuthFlow/EnvLegacyOAuthCallbackPort are the legacy
	// CLI's spellings honored by the OAuth flow (both the native get-token
	// path and the `token` compat shim share a single resolver), so
	// legacy-generated environments keep working. Precedence:
	// flag, then RANCHER_CLI_*, then CATTLE_*.
	EnvLegacyOAuthAuthFlow     = "CATTLE_OAUTH_AUTH_FLOW"
	EnvLegacyOAuthCallbackPort = "CATTLE_OAUTH_CALLBACK_PORT"

	// EnvConfigNoLock, when non-empty, disables the cross-process config
	// write lock (the in-process serialization stays). Escape hatch for
	// filesystems with broken advisory locking.
	EnvConfigNoLock = "RANCHER_CLI_CONFIG_NO_LOCK"

	// EnvCompletionDebug, when non-empty, makes a shell completion request
	// write one line per phase (config load, token source, HTTP budget,
	// each request, candidate count) to stderr. Completion is silent-empty
	// on every failure by design; this is the only way to see why without
	// a source build. Stdout is unaffected.
	EnvCompletionDebug = "RANCHER_CLI_COMPLETION_DEBUG"
)
