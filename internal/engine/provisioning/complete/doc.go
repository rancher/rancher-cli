// Package complete declares the live shell-completion sources of the
// provisioning commands: create cluster's --machine-config (the live
// half: the machine configs of the kind named by the typed `<kind>/`
// prefix, answered behind that prefix) and --cloud-credential (the id of each
// cloud credential Secret of cattle-global-data that the flag accepts, with
// its display name as the description), and --pool on the cluster-family
// verbs that take a pool (the machine pools of the provisioning cluster
// typed as the first positional), create cloud-credential's `<driver>` and
// field names, the `<credential>` of get cloud-credential and delete
// cloud-credential, and
// patch cloud-credential's `<credential>` and field names. It is a restricted package: it may import the completion
// seam, the kind table, and a fixed set of standard-library packages,
// and nothing that reaches a client, a credential store, the
// environment, the file system or a process. A conformance test enforces
// the list, and the surface verifies at build time that every source it
// runs is declared here or in a sibling complete package.
package complete
