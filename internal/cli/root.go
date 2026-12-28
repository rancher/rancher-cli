package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/rancher/rancher-cli/internal/client/provider"
	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/commands/auth"
	"github.com/rancher/rancher-cli/internal/commands/configcmd"
	"github.com/rancher/rancher-cli/internal/commands/skill"
	"github.com/rancher/rancher-cli/internal/commands/telemetrycmd"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/access"
	"github.com/rancher/rancher-cli/internal/engine/catalog"
	"github.com/rancher/rancher-cli/internal/engine/extres"
	"github.com/rancher/rancher-cli/internal/engine/inspect"
	"github.com/rancher/rancher-cli/internal/engine/k3k"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	kindscomplete "github.com/rancher/rancher-cli/internal/engine/kinds/complete"
	"github.com/rancher/rancher-cli/internal/engine/kubeconfig"
	"github.com/rancher/rancher-cli/internal/engine/managementtoken"
	"github.com/rancher/rancher-cli/internal/engine/nodes"
	"github.com/rancher/rancher-cli/internal/engine/observe"
	"github.com/rancher/rancher-cli/internal/engine/oidcclient"
	"github.com/rancher/rancher-cli/internal/engine/projects"
	"github.com/rancher/rancher-cli/internal/engine/provisioning"
	"github.com/rancher/rancher-cli/internal/engine/rbac"
	"github.com/rancher/rancher-cli/internal/engine/resources"
	"github.com/rancher/rancher-cli/internal/engine/user"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/rancher/rancher-cli/internal/token"
)

// entry is one command's declarative registration: its verb group and a single
// constructor taking runDeps. The constructor pulls whatever it needs (client
// factory, file source, config dir/store) off runDeps and ignores the rest, so
// adding a command is one row here - the compiler enforces the dependency set,
// with no per-shape adapter or wiring switch.
type entry struct {
	group string
	// bare marks commands adaptEntry constructs with only runDeps.version set:
	// it skips resolveDeps/newClientFactory/newFileSource entirely. Two usages
	// exist: commands that need no Rancher config, credential store, or client
	// factory at all (the skill entries), and commands that resolve config/store
	// themselves, lazily, inside Execute on their own schedule (the token shim,
	// which must not let a broken config.yaml block a warm cache hit). bare can
	// never supply a client factory - a command needing one cannot be bare.
	// Schema, completion, and wireEntry validation are unaffected.
	bare bool
	make func(runDeps) runtime.Command
}

// buildEntries is the single source of command wiring: the bespoke config/token
// and create commands, plus generated get/delete commands for every kind in the
// table. Adding a command is one row here (plus a kind-table row for a new
// kind).
func buildEntries() []entry {
	entries := []entry{
		{group: "auth", make: func(d runDeps) runtime.Command {
			if d.cfg == nil {
				return auth.NewLoginFor(d.dir, d.selection)
			}
			return auth.NewLoginForRun(d.dir, d.selection, d.cfg.DefaultProfile)
		}},
		{group: "auth", make: func(d runDeps) runtime.Command {
			if d.cfg == nil {
				return auth.NewLogoutFor(d.dir, d.selection)
			}
			return auth.NewLogoutForRun(d.dir, d.selection, d.cfg.DefaultProfile)
		}},
		{group: "auth", make: func(d runDeps) runtime.Command {
			return auth.NewCheckForRun(d.dir, d.store, d.selection, d.cfg, d.resolved)
		}},
		{group: "auth", make: func(d runDeps) runtime.Command { return auth.NewListProfiles(d.dir) }},
		{group: "auth", make: func(d runDeps) runtime.Command { return token.NewTokenCommand(d.dir, d.store, d.anchor) }},
		{group: "auth", make: func(d runDeps) runtime.Command { return token.NewListTokensCommand(d.dir, d.store) }},
		{group: "auth", make: func(d runDeps) runtime.Command { return token.NewDeleteTokenCommand(d.dir, d.store) }},
		{group: "auth", make: func(d runDeps) runtime.Command { return auth.NewSetDefaultProfile(d.dir) }},
		{group: "auth", make: func(d runDeps) runtime.Command { return auth.NewSetServerCA(d.dir) }},
		{group: "auth", make: func(d runDeps) runtime.Command { return auth.NewDeleteProfile(d.dir) }},
		{group: "config", make: func(d runDeps) runtime.Command { return configcmd.NewConfigPath(d.dir) }},
		{group: "config", make: func(d runDeps) runtime.Command { return configcmd.NewConfigInfo(d.dir) }},
		{group: "config", make: func(d runDeps) runtime.Command { return configcmd.NewConfigEdit(d.dir) }},
		{group: "config", make: func(d runDeps) runtime.Command { return configcmd.NewSetCompletion(d.dir) }},
		{group: "config", make: func(d runDeps) runtime.Command { return configcmd.NewSetTokenReuse(d.dir) }},
		{group: "skill", bare: true, make: func(d runDeps) runtime.Command { return skill.NewInstall(d.version) }},
		{group: "skill", bare: true, make: func(d runDeps) runtime.Command { return skill.NewUninstall(d.version) }},
		{group: "skill", bare: true, make: func(d runDeps) runtime.Command { return skill.NewStatus(d.version) }},
		{group: "telemetry", make: func(d runDeps) runtime.Command { return telemetrycmd.NewStatus(d.dir, d.experiments, d.version) }},
		{group: "telemetry", make: func(d runDeps) runtime.Command { return telemetrycmd.NewUpload(d.dir, d.upload) }},
		{group: "telemetry", make: func(d runDeps) runtime.Command { return telemetrycmd.NewOn(d.dir) }},
		{group: "telemetry", make: func(d runDeps) runtime.Command { return telemetrycmd.NewOff(d.dir) }},
		{group: "telemetry", make: func(d runDeps) runtime.Command { return telemetrycmd.NewReset(d.dir) }},
		{group: "telemetry", make: func(d runDeps) runtime.Command { return telemetrycmd.NewShow(d.dir) }},
		{group: "create", make: func(d runDeps) runtime.Command { return projects.NewCreate(d.clients) }},
		{group: "create", make: func(d runDeps) runtime.Command { return projects.NewCreateNamespace(d.clients) }},
		{group: "create", make: func(d runDeps) runtime.Command { return projects.NewCreateSecret(d.clients, d.src) }},
		{group: "create", make: func(d runDeps) runtime.Command { return resources.NewCreate(d.clients, d.src, createChecks(d)...) }},
		{group: "create", make: func(d runDeps) runtime.Command { return extres.NewCreateToken(d.clients) }},
		{group: "create", make: func(d runDeps) runtime.Command { return extres.NewCreateKubeconfig(d.clients) }},
		{group: "create", make: func(d runDeps) runtime.Command { return extres.NewCreatePasswordChangeRequest(d.clients, d.src) }},
		{group: "create", make: func(d runDeps) runtime.Command { return user.NewCreate(d.clients, d.roots, d.src) }},
		{group: "create", make: func(d runDeps) runtime.Command { return oidcclient.NewCreate(d.clients, d.roots, d.serverBase) }},
		{group: "create", make: func(d runDeps) runtime.Command { return provisioning.NewCreateCluster(d.clients, d.roots) }},
		{group: "create", make: func(d runDeps) runtime.Command { return provisioning.NewCreateMachineConfig(d.clients) }},
		{group: "create", make: func(d runDeps) runtime.Command { return k3k.NewCreate(d.clients) }},
		{group: "create", make: func(d runDeps) runtime.Command { return k3k.NewCreateVirtualCluster(d.clients, d.roots) }},
		{group: "create", make: func(d runDeps) runtime.Command {
			return provisioning.NewCreateCloudCredential(d.clients, d.roots, d.cloudCreds, d.src)
		}},
		{group: "project", make: func(d runDeps) runtime.Command { return projects.NewAddNamespace(d.clients) }},
		{group: "project", make: func(d runDeps) runtime.Command {
			return projects.NewMoveNamespace(d.clients, kindscomplete.NamespacePositionalSource())
		}},
		{group: "project", make: func(d runDeps) runtime.Command { return projects.NewRemoveNamespace(d.clients) }},
		{group: "oidc-client", make: func(d runDeps) runtime.Command { return oidcclient.NewAddSecret(d.clients) }},
		{group: "oidc-client", make: func(d runDeps) runtime.Command { return oidcclient.NewRotateSecret(d.clients) }},
		{group: "oidc-client", make: func(d runDeps) runtime.Command { return oidcclient.NewRemoveSecret(d.clients) }},
		{group: "cluster", make: func(d runDeps) runtime.Command { return provisioning.NewScale(d.clients) }},
		{group: "cluster", make: func(d runDeps) runtime.Command { return provisioning.NewSetAutoscaling(d.clients) }},
		{group: "cluster", make: func(d runDeps) runtime.Command { return provisioning.NewClearAutoscaling(d.clients) }},
		{group: "cluster", make: func(d runDeps) runtime.Command { return provisioning.NewPauseAutoscaling(d.clients) }},
		{group: "cluster", make: func(d runDeps) runtime.Command { return provisioning.NewResumeAutoscaling(d.clients) }},
		{group: "cluster", make: func(d runDeps) runtime.Command { return provisioning.NewUpgrade(d.clients, d.roots, d.normanClusters) }},
		{group: "cluster", make: func(d runDeps) runtime.Command { return provisioning.NewSaveEtcdSnapshot(d.clients, d.roots) }},
		{group: "cluster", make: func(d runDeps) runtime.Command { return provisioning.NewRestoreEtcdSnapshot(d.clients, d.roots) }},
		{group: "cluster", make: func(d runDeps) runtime.Command { return provisioning.NewRotateCertificates(d.clients, d.roots) }},
		{group: "cluster", make: func(d runDeps) runtime.Command { return provisioning.NewRotateEncryptionKeys(d.clients, d.roots) }},
		{group: "cluster", make: func(d runDeps) runtime.Command {
			return provisioning.NewUpgradeStrategy(d.clients, d.roots, d.normanClusters)
		}},
		{group: "node", make: func(d runDeps) runtime.Command { return nodes.NewDrain(d.clients, d.roots, d.nodeActions) }},
		{group: "node", make: func(d runDeps) runtime.Command { return nodes.NewStopDrain(d.clients, d.roots, d.nodeActions) }},
		{group: "inspect", make: func(d runDeps) runtime.Command { return inspect.NewInspectCluster(d.clients, d.roots) }},
		{group: "inspect", make: func(d runDeps) runtime.Command { return inspect.NewPod(d.clients) }},
		{group: "inspect", make: func(d runDeps) runtime.Command { return inspect.NewDeployment(d.clients) }},
		{group: "inspect", make: func(d runDeps) runtime.Command { return inspect.NewInspectProject(d.clients, d.roots) }},
		{group: "inspect", make: func(d runDeps) runtime.Command { return inspect.NewInspectUser(d.clients, d.roots) }},
		{group: "access", make: func(d runDeps) runtime.Command { return access.NewCan(d.clients, d.roots, nil) }},
		{group: "access", make: func(d runDeps) runtime.Command { return access.NewList(d.clients, d.roots, nil) }},
		{group: "access", make: func(d runDeps) runtime.Command { return access.NewWhoCan(d.clients, d.roots, nil) }},
		{group: "access", make: func(d runDeps) runtime.Command { return access.NewExplain(d.clients, d.roots, nil) }},
		{group: "access", make: func(d runDeps) runtime.Command { return access.NewClusters(d.clients, d.roots, nil) }},
		{group: "access", make: func(d runDeps) runtime.Command { return access.NewProjects(d.clients, d.roots, nil) }},
		{group: "get", make: func(d runDeps) runtime.Command { return provisioning.NewGetCloudCredential(d.clients, d.roots) }},
		{group: "get", make: func(d runDeps) runtime.Command { return provisioning.NewGetKubernetesVersions(d.roots, d.clients) }},
		{group: "app", make: func(d runDeps) runtime.Command {
			return catalog.NewInstall(d.clients, d.roots, d.actions, d.src)
		}},
		{group: "app", make: func(d runDeps) runtime.Command {
			return catalog.NewUpgrade(d.clients, d.roots, d.actions, d.src)
		}},
		{group: "app", make: func(d runDeps) runtime.Command { return catalog.NewUninstall(d.clients, d.actions) }},
		{group: "extension", make: func(d runDeps) runtime.Command { return catalog.NewExtensionAddRepository(d.clients) }},
		{group: "extension", make: func(d runDeps) runtime.Command { return catalog.NewExtensionList(d.clients, d.roots) }},
		{group: "extension", make: func(d runDeps) runtime.Command {
			return catalog.NewExtensionInstall(d.clients, d.roots, d.actions)
		}},
		{group: "extension", make: func(d runDeps) runtime.Command {
			return catalog.NewExtensionUpgrade(d.clients, d.roots, d.actions)
		}},
		{group: "extension", make: func(d runDeps) runtime.Command {
			return catalog.NewExtensionUninstall(d.clients, d.actions)
		}},
		{group: "", make: func(d runDeps) runtime.Command { return catalog.NewCharts(d.clients, d.roots) }},
		{group: "", make: func(d runDeps) runtime.Command { return rbac.NewGrant(d.clients, d.roots) }},
		{group: "", make: func(d runDeps) runtime.Command { return rbac.NewRevoke(d.clients) }},
		// Bare entries are invoked with zero runDeps (adaptEntry never calls
		// resolveDeps for them), so dir/store are passed explicitly zero here:
		// the shim resolves both lazily in Execute.
		{group: "", bare: true, make: func(runDeps) runtime.Command { return token.NewLegacyTokenCommand("", nil, nil) }},
		{group: "", make: func(d runDeps) runtime.Command { return inspect.NewImages(d.clients, d.roots) }},
		{group: "", make: func(d runDeps) runtime.Command { return inspect.NewUsage(d.clients, d.roots) }},
		{group: "", make: func(d runDeps) runtime.Command {
			return kubeconfig.NewCommandForRun(d.dir, d.store, d.clients, d.roots, d.selection, d.cfg, d.resolved)
		}},
		{group: "", make: func(d runDeps) runtime.Command { return observe.NewLogs(d.clients, d.roots) }},
	}
	ov := kindOverrides()
	for _, k := range kinds.All() {
		o := ov[k.Key]
		entries = append(entries, entry{group: "get", make: func(d runDeps) runtime.Command {
			if o.get != nil {
				return o.get(k, d)
			}
			return resources.NewGet(k, d.clients)
		}})
		entries = append(entries, entry{group: "patch", make: func(d runDeps) runtime.Command {
			if o.patch != nil {
				return o.patch(k, d)
			}
			if k.NoPatchReason != "" {
				return resources.NewRefusePatch(k)
			}
			return resources.NewPatch(k, d.clients, d.src)
		}})
		if k.Deletable || delOverrideOnNonDeletable(k, o) {
			entries = append(entries, entry{group: "delete", make: func(d runDeps) runtime.Command {
				if o.del != nil {
					return o.del(k, d)
				}
				return resources.NewDelete(k, d.clients)
			}})
		}
	}
	entries = append(entries, entry{group: "patch", make: func(d runDeps) runtime.Command {
		return provisioning.NewPatchCloudCredential(d.clients, d.roots, d.cloudCreds, d.src)
	}})
	entries = append(entries, entry{group: "delete", make: func(d runDeps) runtime.Command {
		return provisioning.NewDeleteCloudCredential(d.clients, d.roots, d.cloudCreds)
	}})
	entries = append(entries, entry{group: "delete", make: func(d runDeps) runtime.Command {
		return k3k.NewDeleteVirtualCluster(d.clients, d.roots)
	}})
	return entries
}

// kindOverride replaces the GENERIC constructor for exactly the verbs it
// sets, for exactly one kind row. The row remains the single source of
// schema/completion/routing identity; only execution changes. A kind
// whose row would not generate a verb (Deletable:false + del override)
// still gets the override's command - that is how provisioningcluster
// delete ships guarded without a bare Deletable flip.
type kindOverride struct {
	get   func(k kinds.Kind, d runDeps) runtime.Command
	patch func(k kinds.Kind, d runDeps) runtime.Command
	del   func(k kinds.Kind, d runDeps) runtime.Command
	// refusals marks override commands that are pure refusals (registered,
	// but declining at Plan), keyed by verb; the note is surfaced as the
	// verb's state in the schema manifest. A verb listed here must
	// also have its constructor set above.
	refusals map[string]string
	// create builds the per-kind create check `create resource` runs for a
	// manifest of the row: reads of the server before the dry-run and a
	// comparison after it. The key of the check is the row's key.
	create func(k kinds.Kind, d runDeps) resources.CreateCheck
}

// createChecks returns the create check of every row whose override sets one,
// for resources.NewCreate.
func createChecks(d runDeps) []resources.CreateCheck {
	var checks []resources.CreateCheck
	ov := kindOverrides()
	for _, k := range kinds.All() {
		if o := ov[k.Key]; o.create != nil {
			checks = append(checks, o.create(k, d))
		}
	}
	return checks
}

// importedDay2Create is the create check of a day-2 operation row: Rancher's
// preconditions for an imported cluster, read before the dry-run.
func importedDay2Create(k kinds.Kind, d runDeps) resources.CreateCheck {
	server := func() string {
		if d.serverBase == nil {
			return ""
		}
		base, err := d.serverBase.ServerBaseURL()
		if err != nil {
			return ""
		}
		return base
	}
	return provisioning.ImportedDay2Check(k.Key, d.roots, server)
}

// delOverrideOnNonDeletable reports whether ov installs a del override for a
// kind whose own row stays Deletable: false - the one combination both
// buildEntries (does a delete command get generated at all) and BuildRoot's
// delOverrides loop (does an extra resolver binding need composing, since
// kinds.Bindings() never emits "delete <name>" for a non-Deletable row)
// need to agree on. Single source over the two underlying facts (k.Deletable,
// ov.del != nil) so an edit to one call site can't silently desync from the
// other.
func delOverrideOnNonDeletable(k kinds.Kind, ov kindOverride) bool {
	return ov.del != nil && !k.Deletable
}

// kindOverrideTable is the override registry, keyed by kinds.Kind.Key. A
// package var rather than a literal inside kindOverrides so tests can
// install a marker override and restore the original on cleanup.
//
// clusterregistrationtoken: get is a Steve /v1 read (the
// only place the real token is spliced into the command/manifest fields);
// patch is refused outright - the row is read-only surface.
// featureRestartWarning returns the advisory for a feature whose read
// status.dynamic is false: the server must restart to apply the change, and
// until the server is available again the next command can fail confusingly.
func featureRestartWarning(orig *unstructured.Unstructured) (string, bool) {
	dynamic, found, _ := unstructured.NestedBool(orig.Object, "status", "dynamic")
	if !found || dynamic {
		return "", false
	}
	return "this feature flag is not dynamic: Rancher restarts to apply it - wait until the server is available again before running more commands", true
}

// primeFeatureCommunityWarning warns that a rendered Feature's VALUE column
// reads enabled - via spec.value or the status.default fallback - only
// because that reading never reflects a community server's own build gate:
// Rancher's own Feature.Enabled() disables any status.prime:true feature on
// a non-Prime build ahead of spec.value/status.default/lockedValue (see
// decideCapability), so the object's own enabled reading is honest about
// what is stored but inert about what the server will do. clients must be
// the concrete client factory that exposes ServerInfo; any other
// implementation (never true in production) gets a no-op enricher. Unknown
// edition never warns - the fact asserted here is "this server is
// confirmed community", never guessed.
func primeFeatureCommunityWarning(clients engine.ClusterClientFactory) resources.GetEnricher {
	f, ok := clients.(*clientFactory)
	if !ok {
		return func(context.Context, *unstructured.Unstructured) (string, bool) { return "", false }
	}
	return func(ctx context.Context, obj *unstructured.Unstructured) (string, bool) {
		enabled, prime := featureState(obj)
		if enabled == nil || !*enabled {
			return "", false
		}
		info, err := f.ServerInfo(ctx)
		if err != nil || !primeInertOnCommunity(prime, info.Edition) {
			return "", false
		}
		name, _, _ := unstructured.NestedString(obj.Object, "metadata", "name")
		return name + " is enabled on this server but inactive without Rancher Prime", true
	}
}

var kindOverrideTable = map[string]kindOverride{
	// The day-2 operation rows of an imported cluster: create resource checks
	// the cluster before the dry-run.
	"etcdsnapshotsave":      {create: importedDay2Create},
	"etcdsnapshotrestore":   {create: importedDay2Create},
	"encryptionkeyrotation": {create: importedDay2Create},
	"certificaterotation":   {create: importedDay2Create},
	"clusterregistrationtoken": {
		get:      func(k kinds.Kind, d runDeps) runtime.Command { return provisioning.NewGetCRT(k, d.roots) },
		patch:    func(k kinds.Kind, d runDeps) runtime.Command { return provisioning.NewRefuseCRTPatch(k) },
		refusals: map[string]string{"patch": "patching a cluster registration token is not supported; create a new one instead"},
	},
	// managementtoken: patch is refused - Rancher sets the key, the TTL and the
	// user of a token itself; the CLI does not change them. Delete is guarded
	// against removing the token backing the current session.
	"managementtoken": {
		patch: func(k kinds.Kind, d runDeps) runtime.Command { return managementtoken.NewRefusePatch(k) },
		del: func(k kinds.Kind, d runDeps) runtime.Command {
			return managementtoken.NewDeleteGuard(k, d.clients, d.sessionNamer)
		},
		refusals: map[string]string{"patch": "Rancher sets these token fields itself (the key, a TTL within the server's maximum TTL, and the user the token belongs to); the CLI does not change them"},
	},
	// feature: patching a flag whose status.dynamic is false takes effect
	// only after Rancher restarts - on a single-node server that is a real
	// outage window, and the CLI otherwise says nothing. Advisory only,
	// never a gate. get carries the community-edition counterpart: a
	// prime-classified feature that reads enabled is inert there regardless
	// of what the object says.
	"feature": {
		get: func(k kinds.Kind, d runDeps) runtime.Command {
			return resources.NewGet(k, d.clients, primeFeatureCommunityWarning(d.clients))
		},
		patch: func(k kinds.Kind, d runDeps) runtime.Command {
			return resources.NewPatch(k, d.clients, d.src, func(orig, _ *unstructured.Unstructured, eff *safety.Effect) {
				if w, ok := featureRestartWarning(orig); ok {
					eff.Warnings = append(eff.Warnings, w)
				}
			})
		},
	},
	// user: delete adds a cascade warning (Rancher controllers remove the
	// user's role bindings when the user goes) and a self-delete guard that
	// refuses deletion when the target matches the authenticated caller's own
	// user ID (SelfUser probe via the local cluster client).
	"user": {
		del: func(k kinds.Kind, d runDeps) runtime.Command { return rbac.NewDeleteUser(k, d.clients) },
	},
	// k3kcluster: the generated delete, with a warning when a Rancher
	// cluster imports the k3k Cluster as a virtual cluster.
	"k3kcluster": {
		del: func(k kinds.Kind, d runDeps) runtime.Command { return k3k.NewDeleteK3kCluster(k, d.clients, d.roots) },
	},
	// project: delete lists the namespaces Rancher deletes and keeps, and
	// --delete-namespace deletes the listed ones with the project.
	"project": {
		del: func(k kinds.Kind, d runDeps) runtime.Command {
			return resources.NewDeleteProject(k, d.clients, d.roots)
		},
	},
	// provisioningcluster: patch keeps the generic
	// diff/redaction/RV-precondition behavior - only an advisory etcd-quorum
	// preview is added, via the EffectEnricher seam, never a gate.
	"provisioningcluster": {
		patch: func(k kinds.Kind, d runDeps) runtime.Command {
			return resources.NewPatch(k, d.clients, d.src, func(orig, patched *unstructured.Unstructured, eff *safety.Effect) {
				if delta, ok := provisioning.ComputeQuorumDelta(orig, patched); ok {
					eff.Warnings = append(eff.Warnings, delta.Note)
				}
			})
		},
		// del: the row stays Deletable: false (no generic
		// verb would be generated), but the override still supplies a
		// bespoke, guarded delete command. See
		// BuildRoot's extra "delete provisioning-cluster" resolver, derived
		// from this row's own Binding: kinds.Bindings() never emits a
		// binding for this op since the row is not Deletable, so wireEntry
		// would otherwise reject this command at BuildRoot startup.
		del: func(k kinds.Kind, d runDeps) runtime.Command {
			return provisioning.NewDeleteProvisioningCluster(k, d.clients)
		},
	},
}

// kindOverrides returns the override registry. The FUNCTION is the loop's
// seam - buildEntries calls this, never the var directly - so later tasks
// (and tests) have exactly one place to swap the table.
func kindOverrides() map[string]kindOverride {
	return kindOverrideTable
}

// schemaKinds builds the manifest's kind rows with the effective verb
// surface from the same two sources buildEntries generates commands
// from - the kind table and the override registry - so the manifest cannot
// drift from what is actually registered: a refusals entry surfaces as
// "refused"; a del override on a Deletable: false row surfaces delete as
// "available" (the provisioningcluster case); a delete neither the row nor
// an override generates is "absent", carrying the row's NoDeleteReason.
//
// Every row has a "create" entry (kindVerbs): refused with the row's
// NoCreateViaManifest as the note, or available with a note that says how to
// create an object of the kind. The entry describes the commands that create
// one, not a command `create <kind>`.
func schemaKinds(rows []kinds.Kind, overrides map[string]kindOverride) []runtime.SchemaKind {
	out := make([]runtime.SchemaKind, 0, len(rows))
	for _, k := range rows {
		verbs := kindVerbs(k, overrides[k.Key])
		out = append(out, runtime.SchemaKind{
			Name:             k.Name,
			Aliases:          k.Aliases,
			Key:              k.Key,
			Group:            k.GVR.Group,
			Version:          k.GVR.Version,
			Resource:         k.GVR.Resource,
			Scope:            string(k.Scope),
			NamespacePolicy:  string(k.Policy),
			DefaultNamespace: k.DefaultNamespace,
			Sensitive:        k.Sensitive,
			Completable:      k.Completable,
			WaitDefault:      k.WaitDefault,
			Prime:            k.Capability.Tier == runtime.CapabilityPrime,
			Verbs:            verbs,
		})
	}
	return out
}

// registeredVerbState describes a verb that HAS a registered command:
// available unless the override marks it a refusal. Contract/stability come from
// the row's own Binding - the same source kinds.Bindings() (and BuildRoot's
// del-override resolver) feed the resolver from.
func registeredVerbState(k kinds.Kind, verb string, ov kindOverride) runtime.VerbState {
	vs := runtime.VerbState{
		State:     runtime.VerbAvailable,
		Contract:  string(k.Binding.Contract),
		Stability: string(k.Binding.Stability),
	}
	if note, refused := ov.refusals[verb]; refused {
		vs.State = runtime.VerbRefused
		vs.Note = note
	}
	if verb == "patch" && k.NoPatchReason != "" {
		vs.State = runtime.VerbRefused
		vs.Note = k.NoPatchReason
	}
	return vs
}

// wireEntry validates one entry and returns its leaf plus the
// command's registered name (BuildRoot records it in the entry's root
// section). It probes Describe() with zero deps (Describe must be
// dir/store/client-independent), checks the name's group matches the declared
// group, requires every engine command - read or mutating (CommandType !=
// Local) - to resolve to a binding, registers the probe, and wires it through
// the single run adapter.
func wireEntry(reg *runtime.Registry, resolver runtime.Resolver, version string, e entry) (*Command, string, error) {
	if e.make == nil {
		return nil, "", fmt.Errorf("internal error: the entry in group %q has no function that creates its command", e.group)
	}
	d := e.make(runDeps{}).Describe()

	// The tree is two levels deep: a command name is exactly one part (a
	// top-level command) or two (group + leaf). Reject 3 or more parts with a
	// clear message rather than a misleading group mismatch.
	if n := strings.Count(d.Name, " "); n > 1 {
		return nil, "", fmt.Errorf("internal error: command name %q must have one or two space-separated parts, has %d", d.Name, n+1)
	}
	if g := groupName(d.Name); g != e.group {
		return nil, "", fmt.Errorf("internal error: command %q is listed under group %q but its name belongs to group %q", d.Name, e.group, g)
	}
	// Engine commands (read or mutating) must resolve to a binding; Local
	// config/auth commands carry no contract.
	if d.CommandType != runtime.Local {
		if _, ok := resolver.Resolve(d.Name); !ok {
			return nil, "", fmt.Errorf("internal error: command %q has no contract and stability set", d.Name)
		}
	}

	reg.Register(e.make(runDeps{}))
	return adaptEntry(reg, version, e.bare, e.make), d.Name, nil
}

// groupUsages documents the known verb groups. A group discovered from the
// entries but absent here still gets a (usage-less) group command - command
// reachability never depends on an allowlist.
var groupUsages = map[string]string{
	"auth":        "Auth commands",
	"config":      "Config commands",
	"create":      "Create resources",
	"get":         "Get resources",
	"patch":       "Patch resources",
	"delete":      "Delete resources",
	"inspect":     "Inspect a cluster, workload or project with its related objects",
	"project":     "Project namespace commands (project membership is managed with `rancher grant` and `rancher revoke`)",
	"skill":       "Install, remove and check the agent skills that come with rancher-cli",
	"telemetry":   "Local usage recording: status, turn on, turn off, delete, list and send events",
	"oidc-client": "Manage OIDC client secrets (`rancher create oidc-client` creates the client itself)",
	"cluster":     "Scale a machine pool, manage cluster-autoscaler settings, upgrade the Kubernetes version of a cluster, set its upgrade strategy, take an etcd snapshot, restore a cluster from one, or rotate its certificates or encryption keys (create a provisioning cluster with `rancher create cluster` and delete it with `rancher delete provisioning-cluster`)",
	"node":        "Drain a node of a cluster or stop a drain (read nodes with `rancher get node --cluster <cluster>` and the drain state with `rancher get management-node --cluster <cluster>`)",
	"app":         "Install a chart from a repository as an app, upgrade an app, or uninstall an app (list charts with `rancher charts`, read apps with `rancher get app`)",
	"extension":   "Add a Rancher extension repository; list, install, upgrade and uninstall Rancher UI extensions",
	"access":      "Which clusters a subject can reach, which projects it can see into, and what it can do, as the server answers (never inferred from bindings)",
}

// aliasAwareGroupComplete is a verb group's own Complete. It lists each
// leaf's canonical Name and its Aliases, so `po<TAB>` under `get` completes
// toward an alias as well as toward the canonical "pod" form.
//
// rawCurrentWord is classified the same way the leaf path does it
// (ParseArgTail): equals-form flag values, partial flag names, and bare words
// are each routed to the appropriate candidate generator. The classification
// lives in completeCurrentWord, shared with the root command's own
// ShellComplete; only the bare-word branch - the alias-aware subcommand
// listing - is supplied here.
func aliasAwareGroupComplete(ctx context.Context, cmd *Command, _ *Input) {
	completeCurrentWord(ctx, cmd, func(w io.Writer) {
		// Bare word (or empty): prefix-filter subcommand names and aliases
		// by rawCurrentWord independently. An empty rawCurrentWord matches
		// everything (strings.HasPrefix(s, "") is always true), preserving the
		// "list all kinds + aliases" behavior for `get <TAB>`. Name and each
		// alias are tested independently so an alias-only prefix (e.g. "ns" for
		// namespace) is not gated on the canonical name matching first.
		for _, leaf := range cmd.Commands {
			if strings.HasPrefix(leaf.Name, rawCurrentWord) {
				printCompletionCandidate(w, leaf.Name, leaf.Usage)
			}
			for _, alias := range leaf.Aliases {
				if strings.HasPrefix(alias, rawCurrentWord) {
					printCompletionCandidate(w, alias, leaf.Usage)
				}
			}
		}
	})
}

// completeCurrentWord is the single classification of the current word for
// non-leaf Complete callbacks (verb groups and the root command):
// equals-form flag value, space-form flag value, partial flag name, or bare
// word. Flag-value sites get the static enum values of the global flags (no
// request: a live source for a global flag, such as the project list, needs a
// cluster, and the only way to name one is a leaf flag that a root or group
// rejects), partial flag names get flag-name candidates; only the bare-word
// branch differs per level, so the caller supplies it (a group lists its
// leaves with aliases, the root lists top-level commands).
func completeCurrentWord(ctx context.Context, cmd *Command, bareWord func(w io.Writer)) {
	// A flag this level does not accept, or a word that names no command,
	// sits between the command path and the word being completed: the
	// command rejects the line whatever is completed next (a command name,
	// a flag or a flag's value), so offer nothing.
	checked := rawArgv
	if eq := strings.Index(rawCurrentWord, "="); eq > 0 && strings.HasPrefix(rawCurrentWord, "-") {
		// An equals-form word for a flag that may be given once is one more
		// instance of that flag; the check reads it together with the words
		// before it.
		if _, once := onceFlagNames(cmd)[strings.TrimLeft(rawCurrentWord[:eq], "-")]; once {
			checked = append(slices.Clone(rawArgv), rawCurrentWord)
		}
	}
	if lineRejected(cmd, checked, 0) {
		return
	}
	w := cmd.Root().Writer
	tail := stripRoutingPrefixByCmd(rawArgv, cmd)
	site := ParseArgTail(tail, rawCurrentWord, runtime.Descriptor{}, globalArgSpecs)
	// A value-taking flag with no value typed last takes the current word as its
	// value, whatever the word starts with: it names no flag.
	awaitingValue := site.Kind == SiteFlagValue && !site.EqualsForm
	if strings.HasPrefix(rawCurrentWord, "-") && !awaitingValue {
		if eq := strings.Index(rawCurrentWord, "="); eq > 0 {
			// Equals-form flag value (e.g. --output=json<TAB>): the static enum
			// values, as the leaf path offers - but only for a recognized global
			// value-taking flag. An empty Descriptor is passed: enumCandidates
			// falls back to globalArgSpecs, so --output enum candidates are
			// found without any leaf flags.
			spelling := rawCurrentWord[:eq]
			canonical := resolveFlagCanonical(spelling, globalArgSpecs)
			if flagTakesValue(canonical, globalArgSpecs) {
				site := CompletionSite{
					Kind:         SiteFlagValue,
					FlagName:     canonical,
					FlagSpelling: spelling,
					EqualsForm:   true,
					Partial:      rawCurrentWord[eq+1:],
				}
				for _, cand := range enumCandidates(site, runtime.Descriptor{}) {
					_, _ = fmt.Fprintln(w, cand)
				}
			}
			// Per-leaf or bool flag in equals-form at this level: no candidates.
			// The shell falls back to file completion for the value.
			return
		}
		// Partial flag name (e.g. "--cl"): emit flag-name candidates.
		for _, cand := range withoutGivenOnceFlags(nameLikeCandidates(cmd, rawCurrentWord), cmd, rawArgv) {
			_, _ = fmt.Fprintln(w, cand)
		}
		return
	}
	// Space-form flag value (e.g. `get --output <TAB>`, `rancher -o <TAB>`):
	// if the last token in the arg tail is a value-taking flag, the current
	// word is its partial value - offer its static enum values, the same as
	// the leaf path does, and skip the bare-word branch. An empty Descriptor
	// is sufficient; the enum falls back to globalArgSpecs for global flags.
	if site.Kind == SiteFlagValue {
		for _, cand := range enumCandidates(site, runtime.Descriptor{}) {
			_, _ = fmt.Fprintln(w, cand)
		}
		return
	}
	bareWord(w)
}

// lineRejected reports whether the arguments typed before the current one
// make a command line the command rejects whatever is completed next. argv is
// the command line after the program name, and cmd the command it reaches. In
// the arguments after cmd's path: a flag cmd does not accept (the run fails
// with "flag provided but not defined"), more than maxWords arguments that
// are neither a flag nor a flag's value, or an argument typed after a bool
// flag that accepts it as its value (lineRefusal refuses it in any position).
// Anywhere on the command line: a bool flag typed with "=" and an empty value
// (`--dry-run=`) or one of only whitespace, which lineRefusal refuses, a
// second typing of a flag that may be typed once (the run fails with
// "may be given once"), a flag that takes a value followed by a flag spelling
// the command knows (checkFlagValues refuses it, as for a run), and a bare "-":
// a command line with an argument after it is refused before the command runs,
// and the argument being completed would be that argument. maxWords is 0 at the
// root or a group, where an argument either names a subcommand and enters it or
// is refused, and the number of positional arguments a leaf declares (no limit
// past a repeating last argument). Two values of a repeating last argument that
// are the same, or an empty one among several, make the line one the command
// refuses too (runtime.RepeatedArgError). A rejected command line gets no
// candidates, and no request is made for it.
func lineRejected(cmd *Command, argv []string, maxWords int) bool {
	words, _, undefined := tailWords(stripRoutingPrefixByCmd(argv, cmd), levelFlags(cmd))
	if undefined || len(words) > maxWords {
		return true
	}
	head, typed := scanLine(argv, cmd)
	if slices.ContainsFunc(head, isEmptyBool) || slices.ContainsFunc(typed, isEmptyBool) {
		return true
	}
	if hasBareDash(head) || hasBareDash(typed) {
		return true
	}
	var flags []runtime.ArgSpec
	d, described := commandDescriptor(cmd)
	if described {
		flags = d.Flags
		if runtime.RepeatedArgError(d, words) != nil {
			return true
		}
	}
	if checkFlagValues(flags, argv, false, described && d.SecretInput) != nil {
		return true
	}
	once := onceFlagNames(cmd)
	given := map[string]bool{}
	for _, w := range slices.Concat(head, typed) {
		if name, ok := once[w.name]; ok && w.kind == flagWord {
			if given[name] {
				return true
			}
			given[name] = true
		}
	}
	for i := range typed {
		if isBoolValue(typed, i) {
			return true
		}
	}
	return false
}

// printCompletionCandidate writes one completion candidate line using
// formatCandidate (the single format source), followed by a newline.
// A candidate line is "name:usage", or a bare name when usage is empty.
func printCompletionCandidate(w io.Writer, name, usage string) {
	_, _ = fmt.Fprintln(w, formatCandidate(name, usage))
}

// groupIsPrime reports whether a group is Prime: every one of its leaves is -
// an all-Prime group carries the same marker as its members do, a mixed one
// carries none. It reads the leaves' own marker rather than the schema
// manifest on purpose: the help rows under this group row are rendered from
// that same marker, so the group row and its rows agree by construction,
// with no second source that could drift from what the rows show. The schema
// renderer's groupAllPrime states the same rule over manifest commands, and
// TestPrimeMarkerConformance asserts the two agree on the real manifest.
func groupIsPrime(leaves []*Command) bool {
	return len(leaves) > 0 && !slices.ContainsFunc(leaves, func(leaf *Command) bool { return !commandIsPrime(leaf) })
}

// assembleCommands builds the root command list: the top-level commands
// followed by one group command per group in first-appearance order. Leaves in
// the "" group are attached at the top level.
func assembleCommands(topLevel []*Command, order []string, groups map[string][]*Command) []*Command {
	out := append([]*Command{}, topLevel...)
	for _, g := range order {
		leaves := groups[g]
		if len(leaves) == 0 {
			continue
		}
		if g == "" {
			out = append(out, leaves...)
			continue
		}
		// The group reads flags only before its first argument: a known
		// subcommand parses the rest itself, and an unknown first argument is
		// reported before any flag typed after it.
		out = append(out, &Command{Name: g, Usage: groupUsages[g], Commands: leaves, prime: groupIsPrime(leaves), StopAtFirstWord: true})
	}
	return out
}

// BuildRoot constructs the root command from the declarative entry table. Kind
// validation and resolver composition fail fast; then one loop probes,
// validates, registers, and wires every command. `schema` is a fixed command
// backed by the same registry. Global flags are defined at root so subcommand
// actions can read them (c.Bool("dry-run"), c.String("config"), ...).
// derivedOpKinds maps every bespoke op whose surface IS a single kind row's
// resource to that row's key. Their bindings are derived from the rows at
// composition time - never hand-copied literals in provider.NewResolver -
// so an edit to a row's Binding propagates to every op it backs.
// TestCreateOpBindingsTrackKindRows ranges over this same map, so a new
// entry is covered the moment it is added. `cluster upgrade` is bound to the
// provisioning Cluster row; for an imported cluster it writes the management
// Cluster, whose row has the same Binding, and the test compares only the row
// named here. The namespace mutations ride the
// same core-v1 dynamic path as the generated namespace verbs and are bound
// to that row, not the project verbs they sit beside.
var derivedOpKinds = map[string]string{
	"create project":                 "project",
	"create token":                   "token",
	"create kubeconfig":              "kubeconfig",
	"create namespace":               "namespace",
	"project add-namespace":          "namespace",
	"project move-namespace":         "namespace",
	"project remove-namespace":       "namespace",
	"create secret":                  "secret",
	"create cluster":                 "provisioningcluster",
	"create k3k-cluster":             "k3kcluster",
	"create virtual-cluster":         "k3kcluster",
	"delete virtual-cluster":         "k3kcluster",
	"create oidc-client":             "oidcclient",
	"oidc-client add-secret":         "oidcclient",
	"oidc-client rotate-secret":      "oidcclient",
	"oidc-client remove-secret":      "oidcclient",
	"app install":                    "app",
	"app upgrade":                    "app",
	"app uninstall":                  "app",
	"extension add-repository":       "clusterrepo",
	"extension install":              "app",
	"extension upgrade":              "app",
	"extension uninstall":            "app",
	"cluster scale":                  "provisioningcluster",
	"cluster set-autoscaling":        "provisioningcluster",
	"cluster clear-autoscaling":      "provisioningcluster",
	"cluster pause-autoscaling":      "provisioningcluster",
	"cluster resume-autoscaling":     "provisioningcluster",
	"cluster upgrade":                "provisioningcluster",
	"cluster save-etcd-snapshot":     "provisioningcluster",
	"cluster restore-etcd-snapshot":  "provisioningcluster",
	"cluster rotate-certificates":    "provisioningcluster",
	"cluster rotate-encryption-keys": "provisioningcluster",
	"cluster set-upgrade-strategy":   "provisioningcluster",
	"node drain":                     "managementnode",
	"node stop-drain":                "managementnode",
}

// bespokePublicOps is the closed, reviewed set of ContractPublic ops with
// no single backing kind row (they span several listed Public API kinds).
// TestPublicContractOpsAreListed consumes it both ways: an op here must
// resolve public, and a public op must be here or back a public kind row -
// so widening the public surface is always a reviewed edit to this file or
// the kind table, never silent.
var bespokePublicOps = map[string]bool{
	"grant":  true,
	"revoke": true,
	// The user-management workflow: the two-resource User+Secret create
	// and the create-only ext.cattle.io PasswordChangeRequest - the same
	// public surface family as the ext token/kubeconfig commands.
	"create user":                    true,
	"create password-change-request": true,
	// The authorization reviews are a public Kubernetes API with no kind
	// row to back them: a review is posted, never listed or deleted.
	"access can":     true,
	"access list":    true,
	"access who-can": true,
	"access explain": true,
	// access clusters reads the steve cluster collection and posts one
	// SelfSubjectReview per cluster: reads and reviews, no kind row.
	"access clusters": true,
	// access projects adds the steve project and namespace collections and
	// one SelfSubjectAccessReview per project namespace: reads and reviews.
	"access projects": true,
}

// lookupRow resolves a kind-table key to its row, shared by the derived-op
// and delete-override loops so the lookup-and-fail shape and its error
// wording exist once.
func lookupRow(key string) (kinds.Kind, error) {
	row, ok := kinds.Lookup(key)
	if !ok {
		return kinds.Kind{}, fmt.Errorf("internal error: kind %q not found", key)
	}
	return row, nil
}

// composeBindings builds the full op→binding resolver BuildRoot registers:
// the bespoke provider map, the kind table's generated ops, the
// derivedOpKinds ops, and the delete overrides derived from their rows.
// Derivation over hand-copied literals is the rule throughout: an edit to a
// row's Binding propagates to every op that row backs, with nothing to keep
// in sync by hand.
func composeBindings() (runtime.Resolver, error) {
	derivedOps := runtime.MapResolver{}
	for op, key := range derivedOpKinds {
		row, err := lookupRow(key)
		if err != nil {
			return nil, err
		}
		derivedOps[op] = row.Binding
	}
	// A kindOverrideTable row whose del override sits on a Deletable: false
	// kind never gets a binding from kinds.Bindings() above - the
	// row is not Deletable, so kinds.Bindings() skips "delete <name>" for it -
	// which would otherwise fail wireEntry's check. Rather than hand-copy
	// each such row's Binding into a literal that could silently drift from
	// an edit to the row, derive one resolver entry per override, read from
	// the row itself at composition time; a Deletable: true row is skipped
	// since kinds.Bindings() already covers its "delete <name>" op, and
	// composing it again here would collide in ComposeResolvers below.
	delOverrides := runtime.MapResolver{}
	for key, ov := range kindOverrideTable {
		// Skip get/patch-only entries before the lookup, same as before this
		// predicate was shared: only a del-bearing entry can possibly need a
		// manual binding, so an invalid key on a get/patch-only override
		// (nothing to do with delete bindings) must not fail BuildRoot here.
		if ov.del == nil {
			continue
		}
		row, err := lookupRow(key)
		if err != nil {
			return nil, err
		}
		if !delOverrideOnNonDeletable(row, ov) {
			continue
		}
		delOverrides["delete "+row.Name] = row.Binding
	}
	// One fold over every source, one error-wrap site: adding a fifth
	// source is one element here, not another compose-and-wrap copy.
	resolver := runtime.Resolver(runtime.MapResolver(provider.NewResolver()))
	for _, src := range []runtime.Resolver{
		runtime.MapResolver(kinds.Bindings()),
		derivedOps,
		delOverrides,
	} {
		var err error
		resolver, err = runtime.ComposeResolvers(resolver, src)
		if err != nil {
			return nil, fmt.Errorf("internal error: command contracts: %w", err)
		}
	}
	return resolver, nil
}

// wiredRegistry is the validated command registry and its adapted CLI
// surface as built by buildWiredRegistry. Callers pull fields by name to
// avoid positional confusion across the former five return values.
type wiredRegistry struct {
	reg    *runtime.Registry
	fixed  []*Command
	groups map[string][]*Command
	order  []string
}

// checkKindTable runs the kind table's own validation and gives its failure
// the "internal error: " lead, once.
func checkKindTable(validate func() error) error {
	if err := validate(); err != nil {
		return fmt.Errorf("internal error: kind definitions: %w", err)
	}
	return nil
}

// checkPatchRefusals rejects a row that sets NoPatchReason and also has a
// patch override, because patch would then have two definitions.
func checkPatchRefusals(rows []kinds.Kind, overrides map[string]kindOverride) error {
	for _, k := range rows {
		if k.NoPatchReason != "" && overrides[k.Key].patch != nil {
			return fmt.Errorf("internal error: kind definitions: kind %q sets NoPatchReason and also has a patch override", k.Key)
		}
	}
	return nil
}

// checkObjectChecked rejects a row with ObjectChecks whose patch or delete
// command does not run them: an override that is not built with
// resources.NewPatch or resources.NewDelete, or a refused patch.
func checkObjectChecked(rows []kinds.Kind, overrides map[string]kindOverride) error {
	type verb struct {
		name string
		cmd  runtime.Command
	}
	for _, k := range rows {
		if k.ObjectChecks == nil {
			continue
		}
		ov := overrides[k.Key]
		var verbs []verb
		if k.ObjectChecks.Patch != nil {
			switch {
			case ov.patch != nil:
				verbs = append(verbs, verb{"patch", ov.patch(k, runDeps{})})
			case k.NoPatchReason != "":
				verbs = append(verbs, verb{"patch", resources.NewRefusePatch(k)})
			default:
				verbs = append(verbs, verb{"patch", resources.NewPatch(k, nil, nil)})
			}
		}
		if k.ObjectChecks.Delete != nil {
			if ov.del != nil {
				verbs = append(verbs, verb{"delete", ov.del(k, runDeps{})})
			} else {
				verbs = append(verbs, verb{"delete", resources.NewDelete(k, nil)})
			}
		}
		for _, v := range verbs {
			if _, ok := v.cmd.(resources.ObjectChecked); !ok {
				return fmt.Errorf("internal error: kind definitions: kind %q has ObjectChecks for %s but its %s command does not run them; build it with resources.NewPatch or resources.NewDelete", k.Key, v.name, v.name)
			}
		}
	}
	return nil
}

// buildWiredRegistry constructs and validates the command registry for the
// full surface. It handles kind validation, resolver composition, entry wiring,
// and the fixed schema/completion registrations.
func buildWiredRegistry(version string) (wiredRegistry, error) {
	if err := checkKindTable(kinds.Validate); err != nil {
		return wiredRegistry{}, err
	}
	if err := checkPatchRefusals(kinds.All(), kindOverrides()); err != nil {
		return wiredRegistry{}, err
	}
	if err := checkObjectChecked(kinds.All(), kindOverrides()); err != nil {
		return wiredRegistry{}, err
	}
	resolver, err := composeBindings()
	if err != nil {
		return wiredRegistry{}, err
	}
	reg := runtime.NewRegistry(resolver)
	reg.SetKinds(schemaKinds(kinds.All(), kindOverrides()))

	// support-bundle needs the registry (for its own rancher/schema.json
	// collector) in scope at construction time, so it is wired here rather
	// than in buildEntries - the same reason schema.go's fixed command is
	// built inline below instead of through the declarative table.
	entries := append(buildEntries(), entry{group: "", make: func(d runDeps) runtime.Command {
		return observe.NewSupportBundle(d.clients, d.roots, func() any { return reg.Schema(version, config.MinRancherVersion) })
	}})

	groups := map[string][]*Command{}
	sectionCmds := map[string][]string{}
	var order []string
	// leaves and completers feed the live completion setup check below:
	// every adapted command's descriptor, and the source of every command
	// that owns live completion, taken from the same zero-dependency
	// probe adaptEntry installs the TAB callback on.
	leaves := map[string]runtime.Descriptor{}
	completers := map[string]completion.Source{}
	targets := map[string]bool{}
	for _, e := range entries {
		leaf, name, err := wireEntry(reg, resolver, version, e)
		if err != nil {
			return wiredRegistry{}, err
		}
		probe := e.make(runDeps{})
		leaves[name] = probe.Describe()
		if lc, ok := probe.(completion.Completer); ok {
			completers[name] = lc.LiveSource()
			_, targets[name] = lc.(completionTargeter)
		}
		if _, seen := groups[e.group]; !seen {
			order = append(order, e.group)
		}
		groups[e.group] = append(groups[e.group], leaf)
		sectionCmds[e.group] = append(sectionCmds[e.group], name)
	}

	// schema is a fixed command backed by the registry (no dir/store, no
	// binding). It reports the read-only state of the run it executes in,
	// which the pipeline takes from what buildIO read for that run.
	schemaCmd := runtime.NewSchemaCommand(reg, version, config.MinRancherVersion)
	reg.Register(schemaCmd)

	// completion is a fixed command backed by the registry (no dir/store,
	// no binding): reg.Register puts it in the manifest - Adapt alone
	// registers nothing, and the command would silently vanish from
	// `rancher schema` with no test failure.
	completion := newCompletion()
	reg.Register(completion)

	fixedFlags := [][]runtime.ArgSpec{schemaCmd.Describe().Flags, completion.Describe().Flags}
	clierr.SetFlagSpellingCheck(flagSpellingCheck(leaves, fixedFlags...))
	clierr.SetFlagValueCheck(flagValueCheck(leaves, fixedFlags...))

	// groupDescs carries the operator-facing desc for each named group.
	// Unnamed ("") sections are positional bookmarks - no desc.
	groupDescs := map[string]string{
		"auth":      "Authenticate with a Rancher server, manage API tokens, and inspect the session.",
		"config":    "Manage local CLI configuration: config file path, status and editing, credential store, kubectl plugin token reuse, and shell completion.",
		"skill":     "Install, remove, and check the agent skills that come with rancher-cli.",
		"telemetry": "Control and inspect usage recording: status, turn on, turn off, delete, list and send events.",
		"create":    "Create Rancher resources. Most commands in this group have their own flags for one kind; `rancher create resource -f <file|->` creates any kind `rancher schema` lists (one document per run; a few kinds must be created with their dedicated command, and the refusal names it).",
		// "project" is both a command group and a kind. Resolution order is
		// command → group → kind, so rancher schema
		// project returns THIS group's card carrying a kind-view hint, and
		// --kind reaches the kind card. The collision is deliberate and
		// allowlisted (TestSchemaGroupKindCollisionsAreDeliberate): renaming
		// the group would churn the TOC section layout and every agent
		// prompt that references it.
		"project":     "Manage a project's namespaces: add namespaces of the project's cluster to a Rancher project, move them to another project, or remove them from their project.",
		"oidc-client": "Manage OIDC client secrets for Rancher's embedded OIDC provider; `rancher create oidc-client` creates the client itself.",
		// "cluster" is both a command group and a management KIND name -
		// the same deliberate collision "project" already carries (see
		// TestSchemaGroupKindCollisionsAreDeliberate), covered by the same
		// allowlist. Lifecycle CRUD (`create cluster`, `delete
		// provisioning-cluster`, `get cluster`) stays where it is; `get
		// provisioning-cluster` is the read path for this family's target.
		"cluster": "Scale a machine pool, manage cluster-autoscaler settings, upgrade the Kubernetes version of a cluster, set its upgrade strategy, take an etcd snapshot, restore a cluster from one, or rotate its certificates or encryption keys; " +
			"to create or delete a provisioning cluster use `rancher create cluster` and `rancher delete provisioning-cluster`, and to read one use `rancher get provisioning-cluster`.",
		// "node" is both a command group and a kind, the same deliberate
		// collision as "project" and "cluster": `rancher schema node` returns
		// this group's card and --kind reaches the node kind card.
		"node":      "Drain a node of a cluster or stop a running drain, through the management node Rancher keeps for it; Rancher runs the drain. Read nodes with `rancher get node --cluster <cluster>` and the drain state with `rancher get management-node --cluster <cluster>`.",
		"app":       "Install a chart from a ClusterRepo as an app, upgrade an app or uninstall one, through Rancher's catalog actions; list charts with `rancher charts` and read apps with `rancher get app`.",
		"extension": "Add one of the two Rancher extension repositories, list the Rancher UI extensions the ClusterRepos offer, and install, upgrade or uninstall an extension. The two repositories are the ClusterRepos the Rancher UI's Extensions page adds, partner-extensions on every server and rancher-ui-plugins on Rancher Prime.",
		"inspect":   "Show the current state, events and related objects of a cluster, workload or project.",
		"access": "Questions about access, answered by the server: whether a subject can perform a verb on a resource, the rules a subject has in a namespace, " +
			"which of the subjects named in the cluster's bindings the authorizer allows to perform a verb on a resource, why the authorizer decided as it did for one subject " +
			"(the chain of Rancher bindings and templates behind the binding it accepted), which clusters Rancher's proxy lets a subject into, " +
			"with the management bindings that grant that access, and which projects a subject can see into (the authorizer's answer to getting each " +
			"namespace of the project, summarized per project), kept apart from the ProjectRoleTemplateBindings behind them. " +
			"The authorizer questions are answered through the Rancher proxy by SubjectAccessReview, SelfSubjectAccessReview or SelfSubjectRulesReview; " +
			"which clusters a subject can reach is the proxy's own answer; the bindings are only read, and the client never evaluates them.",
		"get":    "Get one resource by name, or list all of a kind. Generated for every kind `rancher schema` lists; `rancher get cloud-credential` and `rancher get kubernetes-versions` are dedicated commands.",
		"patch":  "Apply a partial update to a resource from a patch file or stdin. Generated for every kind `rancher schema` lists. `rancher patch cloud-credential` is a dedicated command with its own flags.",
		"delete": "Delete a resource by name. Generated for kinds that support deletion; some kinds add extra checks or cascade warnings. `rancher delete cloud-credential` is a dedicated command.",
	}

	// The manifest's ordered sections mirror assembleCommands below exactly:
	// the fixed top-level commands lead, then each entry group at
	// first appearance - the ungrouped ("") run at its real position - with
	// commands in registration order. Empty groups are skipped, as in
	// assembleCommands.
	sections := []runtime.SchemaGroup{{Name: "", Commands: []string{
		schemaCmd.Describe().Name, completion.Describe().Name,
	}}}
	for _, g := range order {
		if len(sectionCmds[g]) == 0 {
			continue
		}
		sections = append(sections, runtime.SchemaGroup{Name: g, Desc: groupDescs[g], Commands: sectionCmds[g]})
	}
	reg.SetGroups(sections)

	if err := validateWiring(reg, leaves, completers, targets, flagSources, kindSources, positionalKinds); err != nil {
		return wiredRegistry{}, err
	}
	return wiredRegistry{
		reg:    reg,
		fixed:  []*Command{Adapt(reg, schemaCmd), Adapt(reg, completion)},
		groups: groups,
		order:  order,
	}, nil
}

// validateWiring runs the checks of a built command tree: the registry's own
// rules, then the live completion tables and the completion targets. Each
// failure is a defect of the CLI and leads with "internal error: ".
func validateWiring(reg *runtime.Registry, leaves map[string]runtime.Descriptor, completers map[string]completion.Source, targets map[string]bool,
	flags, kindTable map[string]completion.Source, positional map[string]string) error {
	if err := reg.Validate(); err != nil {
		return fmt.Errorf("internal error: command definitions: %w", err)
	}
	if err := validateLiveWiring(leaves, completers, flags, kindTable, positional); err != nil {
		return fmt.Errorf("internal error: live completion setup: %w", err)
	}
	if err := validateCompletionTargets(leaves, completers, targets); err != nil {
		return fmt.Errorf("internal error: live completion setup: %w", err)
	}
	return nil
}

// BuildRoot builds the command tree. One tree runs any number of lines.
func BuildRoot(version string) (*Command, error) {
	wr, err := buildWiredRegistry(version)
	if err != nil {
		return nil, err
	}
	return wr.root(version), nil
}

// root assembles the root command around the wired commands. Each call
// returns new root and group commands over copies of the leaves, so two
// roots share no command and the parent of each leaf is its own root.
func (wr wiredRegistry) root(version string) *Command {
	groups := make(map[string][]*Command, len(wr.groups))
	for g, leaves := range wr.groups {
		groups[g] = copyCommands(leaves)
	}
	commandsList := assembleCommands(copyCommands(wr.fixed), wr.order, groups)

	// Install aliasAwareGroupComplete on every verb group (any command that
	// has subcommands). For groups whose leaves carry Aliases this lists
	// canonical name + aliases; for others (config, auth, etc.) it lists
	// canonical names only, and a flag-name branch gives flag candidates for
	// the current word (so `config --<TAB>` and `get --<TAB>` both yield flag
	// candidates).
	for _, cmd := range commandsList {
		if len(cmd.Commands) > 0 {
			cmd.Complete = noCompletionAfterDoubleDash(aliasAwareGroupComplete)
		}
	}

	rootComplete := func(ctx context.Context, c *Command, _ *Input) {
		// rawCurrentWord (stripped from argv) is classified by the same shared
		// routing the verb groups use - so root-level flag-value sites
		// (`rancher -o <TAB>`, `rancher --output=<TAB>`) reach the dispatch
		// pipeline instead of the command listing. The bare-word branch keeps
		// the top-level command listing.
		completeCurrentWord(ctx, c, func(w io.Writer) {
			for _, cand := range nameLikeCandidates(c, rawCurrentWord) {
				_, _ = fmt.Fprintln(w, cand)
			}
		})
	}

	return link(&Command{
		Name:     "rancher",
		Complete: noCompletionAfterDoubleDash(rootComplete),
		Usage:    "rancher-cli",
		Version:  version,
		Flags: append([]*Flag{
			// --debug makes a telemetry upload print its lines on stderr; the
			// upload reads it from the parsed line.
			{Name: "debug", Kind: boolFlag, Usage: "print telemetry upload details on stderr (development builds)"},
			{Name: "config", Kind: stringFlag, Aliases: []string{"c"}, Once: true, Usage: "path to the config directory", EnvVar: config.EnvConfigDir},
		}, GlobalFlags()...),
		// The root reads flags only before its first argument: a known
		// command parses the rest itself, and an unknown first argument is
		// reported before any flag typed after it.
		StopAtFirstWord: true,
		Before: func(ctx context.Context, c *Command, in *Input) error {
			in.setReadOnly(resolveReadOnly(in))
			noteExperiments(version)
			return nil
		},
		Commands: commandsList,
	})
}

// copyCommands returns a copy of each command, with its flags, so that
// link on one root's tree leaves the commands of the others as they are.
func copyCommands(cmds []*Command) []*Command {
	out := make([]*Command, len(cmds))
	for i, c := range cmds {
		cp := *c
		out[i] = &cp
	}
	return out
}

// flagSpellingCheck is the check clierr uses to find the profile names that
// no remedy can write after --profile: a word is a flag when it is the name or
// an alias of a global flag, of a flag of any adapted command or of the flags
// in extra (the fixed commands). The set is a superset, chosen on purpose, of
// what the flag-value check (checkFlagValues) refuses after --profile on any
// one command: that check knows only the global flags and the flags of the
// command being run, and a remedy can name any command.
func flagSpellingCheck(leaves map[string]runtime.Descriptor, extra ...[]runtime.ArgSpec) func(string) bool {
	known := map[string]bool{}
	eachFlag(leaves, extra, func(f runtime.ArgSpec) {
		known[f.Name] = true
		for _, a := range f.Aliases {
			known[a] = true
		}
	})
	return func(word string) bool { return known[word] }
}

// flagValueCheck is the check clierr uses to keep the value word of a flag in a
// remedy it cuts: a word takes a value when any global flag, flag of an adapted
// command or flag in extra (the fixed commands) with that name or alias is not
// boolean. A word kept after a flag that takes no value becomes an argument of
// the command, and a cut value leaves the flag with none, so the answer must be
// the same on every command:
// TestNoFlagNameIsBooleanOnOneCommandAndTakesAValueOnAnother refuses a name
// that is both.
func flagValueCheck(leaves map[string]runtime.Descriptor, extra ...[]runtime.ArgSpec) func(string) bool {
	takes := map[string]bool{}
	eachFlag(leaves, extra, func(f runtime.ArgSpec) {
		if f.Type == "bool" {
			return
		}
		takes[f.Name] = true
		for _, a := range f.Aliases {
			takes[a] = true
		}
	})
	return func(word string) bool { return takes[word] }
}

// eachFlag calls f for every global flag, every flag of the commands in leaves
// and every flag in extra.
func eachFlag(leaves map[string]runtime.Descriptor, extra [][]runtime.ArgSpec, f func(runtime.ArgSpec)) {
	for _, flag := range globalArgSpecs {
		f(flag)
	}
	for _, flags := range extra {
		for _, flag := range flags {
			f(flag)
		}
	}
	for _, d := range leaves {
		for _, flag := range d.Flags {
			f(flag)
		}
	}
}
