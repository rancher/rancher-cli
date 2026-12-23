package config

// fileInUseHook, when set by a test, makes fileInUse report true for the
// errors it accepts. Nil in production.
var fileInUseHook func(err error) bool

// fileInUse reports whether err shows that another process holds the file
// open: on Windows a rename onto it fails with a sharing violation or an
// access error until the other process closes it. No other system reports
// it.
func fileInUse(err error) bool {
	return err != nil && (isShareError(err) || (fileInUseHook != nil && fileInUseHook(err)))
}
