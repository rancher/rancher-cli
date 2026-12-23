package auth

// noBrowser gives cmd an opener of sign-in pages that opens nothing, for a
// test that signs in through a browser and does not check the open.
func noBrowser(cmd *loginCmd) *loginCmd {
	cmd.openPage = func(string) error { return nil }
	return cmd
}
