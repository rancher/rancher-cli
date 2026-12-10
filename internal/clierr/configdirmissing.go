package clierr

// ConfigDirMissing is the error of a command that only removes or changes
// what a config directory has, run against a directory that does not exist.
// dir is the directory the run resolved. The command creates nothing.
func ConfigDirMissing(dir string) *Error {
	return New(CodeNotFound, "the config directory "+ShellQuote(IDText(dir))+" does not exist; nothing was changed").
		WithHint("--config, RANCHER_CLI_CONFIG_DIR and XDG_CONFIG_HOME choose the config directory; check that this run used the directory you meant")
}
