package conformance

// evProductionAllow is the rows the guard 3a walk consults over the
// production tree.
var evProductionAllow = evAllow{
	originCallees: evOriginCallees,
	originThrough: evOriginThrough,
	originParams:  evOriginParams,
}

// evOriginCallees are the calls guard 3a accepts as the source of a value,
// each with its reason: a value read from the server, the config or the
// typed line, or the canonical form of a server URL that is the command's
// meaning.
var evOriginCallees = map[string]string{
	"internal/runtime/completion.TailFlag":                "reads a flag's value from the typed line as it was typed",
	"internal/commands/auth.logoutTargets":                "returns the names of config entries as the config holds them",
	"internal/engine/catalog.runningOperation":            "returns the name of an operation object as the server holds it",
	"internal/engine.ResolveClusterArgument":              "returns the cluster id the server lists for the typed name or id",
	"internal/engine.ClusterClientFactory.ResolveCluster": "returns the cluster id the server lists for the typed name or id",
	"internal/engine/oidcclient.resolveSecretName":        "returns the name of a client secret as the server holds it, or the typed name",
	"internal/engine/resources.Route":                     "returns the cluster and namespace the server and the typed flags name",
	"internal/token.identifyEntry":                        "returns the name of a config entry as the config holds it",
	"internal/token.caForServer":                          "returns the name of a config entry as the config holds it",
	"internal/config.Config.ProfilesAtServer":             "returns the names of profiles as the config holds them",
	"internal/config.Config.ServerTrustAt":                "returns the name of a profile as the config holds it",
	"internal/config.ExecLoginEntryNameFor":               "returns the name of the exec login entry the config holds or will hold",
	"internal/config.CollisionFreeName":                   "returns a config entry name the config does not hold yet, which the command creates",
	"internal/token.tokenCmd.resolveConnWithCA":           "returns the server, cluster and entry the config and the typed flags name",
	"internal/config.CanonicalServerIdentity":             "the canonical identity of a server URL, the form the config is read by",
	"internal/commands/register.CanonicalizeServerURL":    "the canonical form of a server URL, the form the config stores",
	"internal/clierr.RecoveryEntryName":                   "the name of the entry a recovery creates, derived from the server's host",
	"internal/config.DisplayServerURL":                    "the server URL in the form the config shows and accepts",
	"internal/cli.remedyDirOf":                            "the config directory the invocation opens, in the form its remedies name it, or none when they need no --config",
	"internal/client/kube.BaseURL":                        "the server URL reduced to its scheme and host, the form a kubeconfig's cluster server names",
	"internal/token.entryOfName":                          "returns the config entry identifyEntry finds, or the entry the exec entry's name was made from",
	"credhelper.CheckServerURL":                           "the canonical identity of a server URL, the form the cache and the config are read by",
	"internal/config.CacheKeyFor":                         "the key of the cache record the call reads, built from the name, the canonical server and the cluster; the command refers to the record by that key",
	"internal/token.computeCacheProbeKey":                 "the key of the cache record the call reads, built from the name, the canonical server and the cluster; the command refers to the record by that key",
	"internal/config.MaskedCacheKey":                      "the key of the cache record as output shows it, with its server in the masked form",
}

// evOriginThrough are calls that return one of their arguments unchanged:
// the walk goes on through their arguments.
var evOriginThrough = map[string]string{
	"slices.Compact": "drops repeated neighbours and keeps every element it returns unchanged",
	"cmp.Or":         "returns the first of its arguments that is not empty, unchanged",
}

// evOriginParams are the functions whose parameters reach the builder
// through a function value or an interface method, which the walk does not
// follow, each with what its callers pass. A key is a function, or a function
// and the path of one receiver field or parameter ("pkg.T.Method t.field"),
// which lets the row cover that value alone.
var evOriginParams = map[string]string{
	"internal/client/provider.dynamicClient.Get":                             "a method of the provider client, called through the engine.ClusterClient interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.List":                            "a method of the provider client, called through the engine.ClusterClient interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.ListFieldSelector":               "a method of the provider client, called through the engine.ClusterClient interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.Logs":                            "a method of the provider client, called through the engine.ClusterClient interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.Create":                          "a method of the provider client, called through the engine.ClusterClient interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.Update":                          "a method of the provider client, called through the engine.ClusterClient interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.Delete":                          "a method of the provider client, called through the engine.ClusterClient interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.DeleteWithUID":                   "a method of the provider client, called through the engine.UIDDeleter interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.ServerResources":                 "a method of the provider client, called through the engine.ClusterClient interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.ListTable":                       "a method of the provider client, called through the engine.ClusterClient interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.GetTable":                        "a method of the provider client, called through the engine.ClusterClient interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, and the namespace and name come from the typed line or the server unchanged",
	"internal/client/provider.dynamicClient.ListObject":                      "a method of the provider client, called through the engine.ObjectWatcher interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, or the local cluster, and the namespace and name come from the command line or the server unchanged",
	"internal/client/provider.dynamicClient.WatchObject":                     "a method of the provider client, called through the engine.ObjectWatcher interface: its receiver's cluster id is the id the engine resolved from the server or the typed --cluster, or the local cluster, and the namespace and name come from the command line or the server unchanged",
	"internal/client/provider.Identity":                                      "a provider function the CLI layer holds as a function value: the effective config it is given names the server entry and the known servers as the config holds them",
	"internal/client/provider.Owner":                                         "a provider function the CLI layer holds as a function value: the effective config it is given names the server entry and the known servers as the config holds them",
	"internal/client/provider.Preflight":                                     "a provider function the CLI layer holds as a function value: the effective config it is given names the server entry and the known servers as the config holds them",
	"internal/client/provider.EffectiveTokenMetadata":                        "a provider function the CLI layer holds as a function value: the effective config it is given names the server entry and the known servers as the config holds them",
	"internal/client/provider.V3TokenMetadata":                               "a provider function the CLI layer holds as a function value: the effective config it is given names the server entry and the known servers as the config holds them",
	"internal/cli.clientFactory.ResolveClusterArgument":                      "the client factory's method, called through engine.ClusterClientFactory: callers pass the cluster name or id as typed",
	"internal/cli.clientFactory.ResolveCluster":                              "the client factory's method, called through engine.ClusterClientFactory: callers pass the cluster name or id as typed, or the manifest's namespace for a kind whose namespace is a cluster",
	"internal/cli.projectResolver.ResolveProject":                            "the --project lookup, called through the runtime.ProjectResolver interface: the pipeline passes the --project value as typed",
	"internal/commands/auth.loginCmd.CompletionTarget":                       "the CompletionTarget of a command, called through the completion interface: the config and the typed completion request, read as they are",
	"internal/token.tokenCmd.CompletionTarget":                               "the CompletionTarget of a command, called through the completion interface: the config and the typed completion request, read as they are",
	"internal/token.legacyTokenCmd.CompletionTarget":                         "the CompletionTarget of a command, called through the completion interface: the config and the typed completion request, read as they are",
	"internal/commands/auth.loginCmd.authenticateAndStore":                   "a function literal handed to LoginTokenWarning or a failure renderer: it is called with the TokenFate of a token the CLI created, whose Ref names the token as the create response did",
	"internal/token.tokenCmd.pluginLogin":                                    "a function literal handed to LoginTokenWarning or a failure renderer: it is called with the TokenFate of a token the CLI created, whose Ref names the token as the create response did",
	"internal/token.signInForClusterToken":                                   "a function literal called with the outcome of the cluster token's create: its UserID is the owner the create response named",
	"internal/token.clusterSignIn.warning":                                   "a function literal handed to LoginTokenWarning or a failure renderer: it is called with the TokenFate of a token the CLI created, whose Ref names the token as the create response did",
	"internal/config.DeleteLoginToken":                                       "held as a function value so a test can replace it: callers pass the ServerRef of a config entry, whose Name is the entry name as the config holds it",
	"internal/config.keyringStore.GetToken":                                  "a method of the credential store, called through the config.CredStore interface: callers pass the ServerRef of a config entry as the config holds it",
	"internal/config.keyringStore.SetToken":                                  "a method of the credential store, called through the config.CredStore interface: callers pass the ServerRef of a config entry as the config has it (the callers are lazyStore.SetToken, and the test helpers KeychainCopy in internal/commands/cmdtest/prelude.go and SeedUnpinned in internal/commands/cmdtest/store.go)",
	"internal/config.keyringStore.DeleteToken":                               "a method of the credential store, called through the config.CredStore interface: callers pass the ServerRef of a config entry as the config has it (the caller is lazyStore.DeleteToken)",
	"internal/engine/catalog.appWait.steps":                                  "a step of the app wait, called through its waiter interface: the release, namespace and cluster are the ones the command resolved, and the operation's name and namespace the ones the server sent",
	"internal/engine/kinds.operationStalledRemedy":                           "the StalledRemedy of a kinds table row, called as a function value with the observed object and --cluster as typed",
	"internal/engine/provisioning.scaleCmd.Plan":                             "a function literal planClusterFamilyMutation calls with the cluster object the server sent and its name",
	"internal/engine/resources.refusePatchCmd.Plan":                          "the Plan of a command, called through the runtime.MutatingCommand interface: its receiver's kind is the kinds table row the command was built from, whose Name the table has",
	"internal/runtime.IO.ExpandText":                                         "a method of the invocation's streams, called through an interface: RemedyDir is the config directory the invocation opens, set by the CLI layer",
	"internal/runtime.IO.ExpandLines":                                        "a method of the invocation's streams, called through an interface: RemedyDir is the config directory the invocation opens, set by the CLI layer",
	"internal/commands/auth.loginCmd.Execute l.selection.Name":               "the command's Execute, called through the runtime.Command interface: the receiver's selection has the profile name as typed, and the remedies name it through the builder, which quotes it",
	"internal/cli.capabilityChecker.Edition c.f.cfg.PluginLogins":            "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file has them",
	"internal/cli.capabilityChecker.Check c.f.cfg.PluginLogins":              "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/cli.clientFactory.ActiveTokenID f.cfg.PluginLogins":            "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/cli.clientFactory.Cluster f.cfg.PluginLogins":                  "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/cli.clientFactory.ImpersonatedCluster f.cfg.PluginLogins":      "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/cli.clientFactory.Root f.cfg.PluginLogins":                     "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/cli.clientFactory.ServerBaseURL f.cfg.PluginLogins":            "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/cli.clientFactory.ServerEdition f.cfg.PluginLogins":            "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/cli.clientFactory.ServerVersion f.cfg.PluginLogins":            "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/cli.clientFactory.StoredLoginName f.cfg.PluginLogins":          "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/cli.profileObject.resolved o.cfg.PluginLogins":                 "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/commands/auth.authCheckCmd.Execute a.cfg.PluginLogins":         "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/engine/kubeconfig.kubeconfigCmd.Execute c.cfg.PluginLogins":    "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/engine/kubeconfig.kubeconfigCmd.Execute c.cfg.PluginLogins.CA": "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/engine/kubeconfig.kubeconfigCmd.Execute c.cfg.Profiles.CA":     "the run's config, which the root hook loaded from config.yaml once for the run and hands on unchanged: the profiles and kubectl logins are read as the file holds them",
	"internal/token.tokenCmd.Execute":                                        "the command's Execute, called through the runtime.Command interface: the receiver's user check holds the server, cluster, auth config and CA source the command resolved from the config and the typed line",
}

// evOriginSites are single calls guard 3a accepts between a value and the
// builder, each with its reason.
var evOriginSites = map[evOriginSite]string{
	{"internal/token.legacyTokenCmd.execute", "strings.TrimSpace"}:                                             "the CLI acts on the trimmed --cluster value; the command names what it acted on",
	{"internal/cli.boolValueRefusal", "strings.TrimSpace"}:                                                     "the CLI acts on the trimmed joined bool value, so the hint names what it read",
	{"internal/cli.typedWord", "strings.Cut"}:                                                                  "splits a typed --flag=value word into the flag and the value the parser read",
	{"internal/config.listIdentityRecords", "internal/config.entryOfCredentialKey"}:                            "an identity record carries its profile or plugin login name after the kind prefix of the record's key; the name without the prefix is the entry config.yaml lists and every command names",
	{"internal/config.ErrNoServerFor", "strings.TrimLeft"}:                                                     "the entry name a login of the host gets: auth login creates it under the name without a leading dash, which would read as a flag",
	{"internal/engine/provisioning.resolveCredentialObj", "internal/engine/provisioning.credentialSecretName"}: "the namespaced id form names the same Secret; the command names the Secret by the name the lookup used",
	{"internal/engine/provisioning.createCloudCredentialCmd.execute", "strings.TrimPrefix"}:                    "the namespaced id Rancher responds with names the Secret; the command reads and names the Secret by the name without the namespace",
	{"internal/engine/kubeconfig.kubeconfigCmd.Execute", "canonicalDir"}:                                       "config.CanonicalDir held in a variable: the absolute config directory the exec entry names, so kubectl's working directory never chooses another one",
	{"internal/engine/provisioning.createMachineConfigCmd.build", "strings.Cut"}:                               "the --set key as the parser splits key=value; the refusal names that key",
	{"internal/engine/k3k.deleteVirtualCmd.Plan", "internal/engine/k3k.importName"}:                            "the name of the import Job, ConfigMap and Secret is the prefix import- and the virtual cluster's name; a hint that refers to those objects uses it",
	{"internal/engine/k3k.importHint", "+"}:                                                                    "--from-k3k-cluster takes namespace/name, the typed namespace and name joined with a slash",
	{"internal/engine/k3k.createVirtualCmd.Plan", "internal/engine/k3k.readFromK3kCluster"}:                    "the namespace is the part of the typed --from-k3k-cluster value before the slash; the command acts on that namespace and gives it in a command",
	{"internal/engine/k3k.createVirtualCmd.execute", "internal/engine/k3k.createVirtualCmd.manifestURL"}:       "the id of the Rancher cluster is status.clusterName of the provisioning cluster as the server has it; the manifest URL is never given in a command",
	{"internal/engine/resources.getCmd.getOne", "internal/engine/resources.getCmd.sentName"}:                   "a project typed as <cluster id>:<project id>, with the id of the cluster the command acts on, is sent as the id after the colon; the command reads the project by that id",
}

// Keys of the whole-text filters, for the rows below.
const (
	evPrintable         = "internal/output.Printable"
	evPrintableLines    = "internal/output.PrintableLines"
	evPrintableRemedies = "internal/runtime.PrintableRemedies"
	evWithoutUnsafe     = "internal/clierr.WithoutUnsafeToDisplay"
	evValuesFilter      = "internal/engine/catalog.Values.Filter"
	evValuesFilterError = "internal/engine/catalog.Values.FilterError"
	evValuesFilterFunc  = "internal/engine/catalog.Values.filterFunc"
	evFilterValue       = "internal/output.FilterValue"
	evFilterRemedies    = "internal/runtime.FilterRemedies"
	evWithoutMark       = "internal/clierr.WithoutRemovalMark"
	evHasMark           = "internal/clierr.HasRemovalMark"
	evErrorWithoutMark  = "internal/clierr.Error.WithoutRemovalMark"
)

// evFilterRows is every function that references a whole-text filter, with
// whether the filtered text may hold a command and, for a row whose text
// holds none, why a relayed text the walk reaches holds none.
var evFilterRows = []evFilterRow{
	{"internal/clierr.Error.WithoutRemovalMark", evHasMark, true, "", "the mark's removal from an error: reads whether the message, the hint or a warning has it"},
	{"internal/clierr.Error.WithoutRemovalMark", evWithoutMark, true, "", "the mark's removal from an error: the message, the hint and each warning"},
	{"internal/clierr.Filtered.TrimRight", evHasMark, true, "", "reads whether the text had the mark, to write one mark again after the trim"},
	{"internal/clierr.Filtered.TrimRight", evWithoutMark, true, "", "trims the text without the mark: the mark is never cut"},
	{"internal/clierr.Filtered.TrimSuffix", evHasMark, true, "", "reads whether the text had the mark, to write one mark again after the trim"},
	{"internal/clierr.Filtered.TrimSuffix", evWithoutMark, true, "", "trims the text without the mark: the mark is never cut"},
	{"internal/clierr.Filtered.Width", evWithoutMark, true, "", "counts the runes of the text without the mark; prints nothing from it"},
	{"internal/clierr.Filtered.WithoutMark", evWithoutMark, true, "", "the text without the mark, for the outputs that are not the printed text"},
	{"internal/output.Profile.withoutRemovalMark", evWithoutMark, true, "", "the profile object's strings in a JSON or YAML envelope, which say nothing about removed characters: json and yaml encode the value as data"},
	{"internal/clierr.IDText", evWithoutMark, true, "", "removes the mark first: a relayed value prints without it"},
	{"internal/clierr.LineText", evWithoutMark, true, "", "removes the mark first: a relayed line prints without it, and the mark could hide a clause boundary"},
	{"internal/clierr.ValueText", evWithoutMark, true, "", "removes the mark first: a relayed value prints without it"},
	{"internal/clierr.WholeValueText", evWithoutMark, true, "", "removes the mark first: a relayed value prints without it"},
	{"internal/cli.completionDebugf", evPrintableRemedies, true, "", "a debug line of the completion trace, which may relay a remedy"},
	{"internal/commands/auth.credentialReport", evFilterValue, false, "", "the auth config and the facts of a stored credential, named in prose"},
	{"internal/commands/auth.userLine", evFilterValue, false, "", "the login name a profile records, named in prose beside the user id"},
	{"internal/commands/auth.writeProfileTable", evFilterValue, false, "", "a cell of the profile list: the name, the server and the auth config a profile records"},
	{"internal/commands/auth.listUser", evFilterValue, false, "", "the USER cell of the profile list: the recorded login name beside the user id"},
	{"internal/commands/auth.listCredential", evFilterValue, false, "", "the CREDENTIAL cell of the profile list: the credential helper's name or the recorded expiry"},
	{"internal/commands/auth.renderAuthCheckText", evFilterValue, false, "", "the server version and the identity the server reports, named in prose"},
	{"internal/commands/auth.trustCard", evPrintable, false, "", "the lines of the trust card: the server's certificate facts"},
	{"internal/commands/configcmd.entrySection", evFilterValue, false, "the stored text was written by an earlier process; it has no remedy marker of this process and nothing in it is a command this process expands", "the fields of a server entry as the config holds them"},
	{"internal/commands/configcmd.recordLines", evFilterValue, false, "the stored text was written by an earlier process; it has no remedy marker of this process and nothing in it is a command this process expands", "a superseded token's reference and its last revoke attempt as the config holds them"},
	{"internal/commands/configcmd.tokenSection", evFilterValue, false, "", "a token reference as the config holds it"},
	{"internal/engine/access.canText", evFilterRemedies, true, "", "the note of an access answer, which can hold a remedy"},
	{"internal/engine/access.canText", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/access.clustersText", evFilterRemedies, true, "", "the message of a stage that could not be read, which can hold a remedy"},
	{"internal/engine/access.clustersText", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/access.explainText", evFilterRemedies, true, "", "the note of an access answer, which can hold a remedy"},
	{"internal/engine/access.explainText", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/access.grantNames", evFilterValue, false, "", "the names of grants the server lists"},
	{"internal/engine/access.listText", evFilterRemedies, true, "", "the note of an access answer, which can hold a remedy"},
	{"internal/engine/access.listText", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/access.listWideText", evFilterRemedies, true, "", "the note and the issues of an access answer, which can hold a remedy"},
	{"internal/engine/access.listWideText", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/access.printableAll", evFilterRemedies, true, "", "the lines of an access answer, which can hold a remedy"},
	{"internal/engine/access.projectsText", evFilterRemedies, true, "", "the note and the issues of an access answer, which can hold a remedy"},
	{"internal/engine/access.projectsText", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/access.renderTree", evFilterRemedies, true, "", "the note of a node of the access chain, which can hold a remedy"},
	{"internal/engine/access.subjectLabel", evFilterValue, false, "", "the display name, the username and the name of a subject as the server sent them, named in prose; no command is built from them here"},
	{"internal/engine/access.whoCanText", evFilterRemedies, true, "", "the note of an access answer, which can hold a remedy"},
	{"internal/engine/access.whoCanText", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/catalog.Values.Filter", evValuesFilterFunc, true, "", "the values filter itself"},
	{"internal/engine/catalog.Values.FilterError", evValuesFilter, true, "", "the values filter over an error's message and hint"},
	{"internal/engine/catalog.appWait.clean", evPrintable, false, "", "the condition and status messages a wait reads from the server"},
	{"internal/engine/catalog.extensionOutcome.report", evValuesFilterFunc, true, "", "the values filter handed to the extension wait"},
	{"internal/engine/catalog.installCmd.execute", evValuesFilterFunc, true, "", "the values filter handed to the install wait"},
	{"internal/engine/catalog.operationPodRefusal", evValuesFilter, true, "", "the values filter over the server's message of a refused pod Rancher runs Helm in"},
	{"internal/engine/catalog.outcomeUnknown", evValuesFilter, true, "", "the values filter over the server's message"},
	{"internal/engine/catalog.postAction", evValuesFilterError, true, "", "the values filter over the error of an action"},
	{"internal/engine/catalog.refused", evValuesFilterFunc, true, "", "the values filter over the body of a refused action"},
	{"internal/engine/catalog.uninstallCmd.Plan", evValuesFilterFunc, true, "", "the values filter handed to the uninstall wait"},
	{"internal/engine/catalog.upgradeCmd.execute", evValuesFilterFunc, true, "", "the values filter handed to the upgrade wait"},
	{"internal/engine/extres.createTokenCmd.Plan", evFilterValue, false, "", "the expiry and the name of the created token, named in prose"},
	{"internal/engine/inspect.renderAgentLine", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderClusterText", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderConditionsSection", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderDeploymentText", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderMachinePoolsSection", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderMachinesSection", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderMembersSection", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderProjectText", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderRoleRow", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderTokenRow", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderUserGroups", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.renderUserIdentity", evFilterValue, false, "", "names, states and messages the server sent, named in prose; no command is built from them here"},
	{"internal/engine/inspect.scopeLabel", evFilterValue, false, "", "a scope id the server sent"},
	{"internal/engine/inspect.writeRegistrationField", evFilterValue, false, "", "a registration value the server sent"},
	{"internal/engine/inspect.writeSortedMap", evFilterValue, false, "", "the keys and values of a label or annotation map the server sent"},
	{"internal/engine/kubeconfig.installHint", evPrintable, false, "the commands are file text built with FileCommandIn, which holds no remedy marker, and their values passed NotQuotable, which refuses every character Printable removes", "the install hint written into a kubeconfig file: the exec command's path and the regenerate commands"},
	{"internal/engine/kubeconfig.kubeconfigCmd.Execute", evFilterRemedies, true, "", "the reasons an entry was not written, which can hold a remedy"},
	{"internal/engine/kubeconfig.lookupNotice", evFilterRemedies, true, "", "a notice that holds a remedy"},
	{"internal/engine/kubeconfig.machineNotice", evFilterValue, false, "", "a config directory, a credential store and a command recorded in a kubeconfig, named in prose"},
	{"internal/engine/kubeconfig.machineNotice", evPrintable, false, "", "compares the config directory with its filtered form; prints nothing from it"},
	{"internal/engine/oidcclient.addSecretCmd.execute", evFilterValue, false, "", "the name of the added secret, named in prose"},
	{"internal/engine/oidcclient.createCmd.execute", evFilterValue, false, "", "the client id and name the server returned, named in prose"},
	{"internal/engine/oidcclient.rotateSecretCmd.execute", evFilterValue, false, "", "the name of the regenerated secret, named in prose"},
	{"internal/engine/projects.removeNamespaceCmd.Plan", evFilterValue, false, "", "the name of the project a namespace was removed from"},
	{"internal/engine/projects.moveNamespaceCmd.Plan", evFilterValue, false, "", "the names of the project a namespace was moved from and of the project it was moved to"},
	{"internal/engine/rbac.revokeCmd.Plan", evFilterValue, false, "", "the name and the role of each binding deleted, named in prose"},
	{"internal/engine/resources.deleteTarget.state", evPrintable, false, "", "the finalizers, condition types and condition messages the server sent"},
	{"internal/output.FilterValue", evPrintable, false, "", "the builder filter itself"},
	{"internal/output.Printable", evWithoutUnsafe, false, "", "the filter itself"},
	{"internal/output.renderName", evPrintable, true, "", "the name writer of result data, which is not a remedy channel"},
	{"internal/output.writePlainTable", evPrintable, true, "", "the table and wide writer of result data, which is not a remedy channel"},
	{"internal/remedytest.AssertIDShownWithEscapes", evWithoutUnsafe, false, "", "a test helper that compares an id with its filtered form"},
	{"internal/runtime.FilterRemedies", evPrintableRemedies, true, "", "the builder filter for a text that may have remedy commands: the definition itself"},
	{"internal/runtime.ObjectLines", evPrintable, false, "", "the lines of an object's details"},
	{"internal/runtime.RenderErrorFor", evErrorWithoutMark, true, "", "an error says nothing about removed characters: its message, hint and warnings print and encode without the mark"},
	{"internal/runtime.RenderErrorFor", evWithoutMark, true, "", "the notices put on an error print and encode without the mark"},
	{"internal/runtime.OnceOnlyLine", evPrintable, false, "", "compares a value with its filtered form; no text is printed from it"},
	{"internal/runtime.PrintableRemedies", evPrintableLines, true, "", "the filter itself"},
	{"internal/runtime.detailLineText", evPrintable, false, "", "a details line, each value shown with its hidden characters as escapes"},
	{"internal/runtime.dryRunText", evPrintable, false, "", "the changes a dry run reports, field paths and values"},
	{"internal/runtime.errorLines", evPrintable, false, "", "the lines of the message and hint of an error, after LineText and the remedy expansion"},
	{"internal/runtime.filterNoteDue", evHasMark, true, "", "reads whether a result text has the mark, to write the filter note"},
	{"internal/runtime.filterNoteDue", evPrintableLines, true, "", "compares a result text with its filtered form to decide the filter note; prints nothing from it"},
	{"internal/runtime.mirrorWarnings", evPrintable, false, "", "the warnings an invocation mirrors to stderr"},
	{"internal/runtime.printableText", evPrintableLines, true, "", "the text of a result, which can hold a remedy"},
	{"internal/runtime.renderEffect", evPrintableLines, true, "", "the text of a dry run, which can hold a remedy"},
	{"internal/runtime.renderResult", evPrintableRemedies, true, "", "the summary of a result, which can hold a remedy"},
	{"internal/runtime.renderResult", evWithoutMark, true, "", "the text of a PlainText result prints without the mark: that branch writes no note"},
	{"internal/token.Deletion.textLine", evPrintable, false, "", "the token reference, named in prose"},
	{"internal/token.Deletion.textLine", evPrintableRemedies, true, "", "the reason a token was not revoked, which can hold a remedy"},
	{"internal/token.certificateFailureLines", evPrintable, false, "", "the lines of a certificate failure: the certificate's facts"},
	{"internal/token.certificateFailureLines", evPrintableRemedies, true, "", "the message of a certificate failure, which can hold a remedy"},
	{"internal/token.chooseAuthConfig", evFilterValue, false, "", "the labels of the auth configs the server lists"},
	{"internal/token.legacyFallbackNotice", evFilterValue, false, "", "the expiry of a token, named in prose"},
	{"internal/token.showSignInPage", evFilterValue, false, "", "the sign-in URL, which the server sent for an OAuth auth-code sign-in"},
	{"internal/token.openSignInPage", evFilterValue, false, "", "the reason the browser did not open, which an operating system call or a launcher gave"},
	{"internal/token.oauthDeviceCodeAuth", evFilterValue, false, "", "the verification URL and code the server sent"},
	{"internal/token.samlAuth", evFilterRemedies, true, "", "relays the message of a failed delete, which can hold a remedy"},
	{"internal/token.selectAuthProvider", evFilterValue, false, "", "the label of the auth config the server lists, and its note"},
	{"internal/token.signInNotice", evFilterValue, false, "", "the label of the chosen auth config"},
	{"internal/token.tokenCmd.classifyRejection", evFilterRemedies, true, "", "relays the message of the rejection, which can hold a remedy"},
	{"internal/ui.Prompter.Notice", evHasMark, true, "", "reads whether a notice has the mark before its rewrite, to write the filter note"},
	{"internal/ui.Prompter.Notice", evPrintableLines, true, "", "a notice, which can hold a remedy"},
	{"internal/ui.Prompter.writeErr", evPrintableLines, true, "", "text written to stderr, which can hold a remedy"},
}

// evUnsafeRuneRows is every function that references
// clierr.IsUnsafeToDisplay, the test for a character a terminal cannot show
// as text, with what it does with the result.
var evUnsafeRuneRows = []evUnsafeRuneRow{
	{"internal/clierr.NotPrintable", "the one test for a value that cannot be printed as it is; IDText and WholeValueText use it"},
	{"internal/clierr.WithoutUnsafeToDisplay", "the filter's own definition: removes each such character from a text"},
	{"internal/config.EntryNameProblem", "refuses a new entry name that holds such a character; prints nothing"},
	{"internal/output.printableKeepingNewlines", "the filter for a text with lines: removes each such character except the newline"},
	{"internal/token.successTextID", "chooses the quoted form of a user id in a success text"},
}

// evCommandRows are the guard 4 sites that stay as they are, each with its
// reason.
var evCommandRows = []evCommandRow{
	{"4.3", "internal/config.removeEntriesText", "a list of commands joined in a loop; every element appended is a string, a Lead or a Command, and the site's test asserts the text"},
	{"4.3", "internal/config.Unpinned.Err", "a list of commands joined in a loop; every element appended is a string, a Lead or a Command, and the site's test asserts the text"},
	{"4.3", "internal/engine/catalog.outcomeUnknown", "a list of commands joined in a loop; every element appended is a string, a Lead or a Command, and the site's test asserts the text"},
	{"4.3", "internal/engine/catalog.installPlan.checkNoApp", "a list of commands joined in a loop; every element appended is a string, a Lead or a Command, and the site's test asserts the text"},
	{"4.3", "internal/engine/user.notBoundClauses", "a list of commands joined in a loop; every element appended is a string, a Lead or a Command, and the site's test asserts the text"},
	{"4.5", evTypedLineUse, "the line refusal hint: every word it prints passed ShellWord or NotQuotable, and the hint is file text with a plain rancher"},
	{"4.6", "internal/cli.hintLine", "returns the TypedLine's Field, the hint of the line refusal, which passes through BoolValueError's line unchanged"},
	{"4.5", "internal/clierr.MarkRemedy", "writes the marker before a command built elsewhere; its argument is the whole command"},
	{"4.6", "internal/clierr.MarkRemedy", "writes the marker before a command built elsewhere; its argument is the whole command"},
	{"4.6", "internal/engine/extres.kubeconfigHeader", "the header of a kubeconfig file: the revoke goes through clierr.Text, and the header of a left-out revoke names only its list command, which takes no value"},
	{"4.5", "internal/remedytest.markedLeaves", "a helper of tests that builds marked text to assert the expansion; it is never printed"},
	{"4.6", "internal/remedytest.markedLeaves", "a helper of tests that builds marked text to assert the expansion; it is never printed"},
}

// evFilterPlaces are the functions that may reference output.Printable,
// output.PrintableLines, runtime.PrintableRemedies or
// clierr.WithoutUnsafeToDisplay, each with its reason. A builder of a result
// text or a notice is not one of them: it filters a value with
// output.FilterValue or runtime.FilterRemedies, whose result is a
// clierr.Filtered that no code can cut at a length.
var evFilterPlaces = map[string]string{
	"internal/output.Printable":                    "the filter's definition",
	"internal/output.FilterValue":                  "the builder filter, which calls Printable",
	"internal/runtime.PrintableRemedies":           "the filter's definition, on PrintableLines",
	"internal/runtime.FilterRemedies":              "the builder filter, which calls PrintableRemedies",
	"internal/output.writePlainTable":              "a renderer: applies Printable after WholeValueText",
	"internal/output.renderName":                   "a renderer: applies Printable after WholeValueText",
	"internal/runtime.mirrorWarnings":              "a renderer: applies Printable after LineText and the expansion",
	"internal/runtime.printableText":               "the renderer of a result text",
	"internal/runtime.renderResult":                "a renderer: the summary line, after LineText",
	"internal/runtime.renderEffect":                "a renderer: the dry-run preview text, after ValueText",
	"internal/runtime.dryRunText":                  "a renderer: a diff line, after ValueText",
	"internal/runtime.ObjectLines":                 "a renderer: an object line, after ValueText",
	"internal/runtime.detailLineText":              "a renderer: a details line, after WholeValueText",
	"internal/runtime.errorLines":                  "a renderer: the lines of the message and hint of an error, after LineText; a TLS_TRUST error keeps certificate text with the characters removed",
	"internal/ui.Prompter.Notice":                  "the renderer of a notice",
	"internal/ui.Prompter.writeErr":                "a renderer: a prompt label, after LineText",
	"internal/runtime.OnceOnlyLine":                "a check: compares a value with its filtered form; prints nothing from it",
	"internal/engine/kubeconfig.machineNotice":     "a check: compares the config directory with its filtered form; prints nothing from it",
	"internal/cli.completionDebugf":                "the completion trace, a debug line written only when asked for",
	"internal/engine/kubeconfig.installHint":       "text kubectl prints from the kubeconfig file, not this process",
	"internal/remedytest.AssertIDShownWithEscapes": "a test helper that compares an id with its filtered form",
	"internal/commands/auth.trustCard":             "certificate text: the trust card keeps the text with the characters removed until certificate text is shown with escapes",
	"internal/token.certificateFailureLines":       "certificate text: the lines of a certificate failure keep the text with the characters removed until certificate text is shown with escapes",
	"internal/token.Deletion.textLine":             "the lines of a token deletion, which a result with certificate lines prints",
	"internal/engine/catalog.appWait.clean":        "the message of an app wait error, which the error renderer writes as LineText writes it",
	"internal/engine/resources.deleteTarget.state": "the message of a delete wait timeout, which the error renderer writes as LineText writes it",
	"internal/runtime.filterNoteDue":               "the note condition: compares a result text with its filtered form; prints nothing from it",
}

// evRemovalMarkPlaces are the functions that may reference
// clierr.WithoutRemovalMark, clierr.HasRemovalMark or
// Error.WithoutRemovalMark, each with its reason: the functions that remove
// the mark before they write text, the two places that read it to write the
// filter note, and the methods of clierr.Filtered that measure or trim the
// text without it.
var evRemovalMarkPlaces = map[string]string{
	"internal/clierr.IDText":                     "removes the mark first: a relayed value prints without it",
	"internal/clierr.LineText":                   "removes the mark first: a relayed value prints without it",
	"internal/clierr.ValueText":                  "removes the mark first: a relayed value prints without it",
	"internal/clierr.WholeValueText":             "removes the mark first: a relayed value prints without it",
	"internal/clierr.Error.WithoutRemovalMark":   "the mark's removal from an error",
	"internal/clierr.Filtered.Width":             "a method of clierr.Filtered: counts the runes a terminal shows",
	"internal/clierr.Filtered.TrimSuffix":        "a method of clierr.Filtered: trims the text without the mark and writes one mark again",
	"internal/clierr.Filtered.TrimRight":         "a method of clierr.Filtered: trims the text without the mark and writes one mark again",
	"internal/clierr.Filtered.WithoutMark":       "a method of clierr.Filtered: the text without the mark, for the outputs that are not the printed text",
	"internal/runtime.RenderErrorFor":            "removes the mark from an error and its notices before they print or encode",
	"internal/output.Profile.withoutRemovalMark": "removes the mark from the profile object's strings before the envelope encodes them",
	"internal/runtime.renderResult":              "removes the mark from the text of a PlainText result, the output of another program, before it prints",
	"internal/runtime.filterNoteDue":             "the note condition reads the mark",
	"internal/ui.Prompter.Notice":                "the notice renderer reads the mark",
}
