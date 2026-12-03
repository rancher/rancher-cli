package extres

// requestIDLabel is the label create token and create kubeconfig set on the
// object they send, with a random value made once in Plan and sent in both
// the dry run and the create. It lets a run whose create response was lost
// name the one list that finds the object that request created:
// --selector requestIDLabel=<value>. The label is never proof that the CLI
// created an object, because anyone who can create a token or a kubeconfig
// can set it; that proof is the provenance and tokenRef the CLI records for
// a token it creates for its own use, and no code reads this label.
const requestIDLabel = "cli.rancher.io/request-id"
