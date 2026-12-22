package token

// readAndPreviewWords is what a text gives for an ext token with a recorded
// uid after its lead-in: the read by name, the preview of its delete and the
// sentence that says when to run the delete, with the default config
// directory.
func readAndPreviewWords(name, uid string) string {
	return "rancher get token '" + name + "' -o yaml; then preview its delete with: rancher delete token '" + name + "' --dry-run" +
		"; if the read's metadata.uid is '" + uid + "' and the preview's resourceVersion equals the read's metadata.resourceVersion, run the same delete without --dry-run, with the gate flags its preview lists"
}
