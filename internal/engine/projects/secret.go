package projects

import (
	"context"
	"fmt"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// projectScopedSecretLabel marks a secret Rancher propagates into every
// namespace of the project named by its value (bare short project id).
const projectScopedSecretLabel = "management.cattle.io/project-scoped-secret"

// parseLiteralPairs parses a comma-separated k=v list for --from-literal.
// Unlike quota pairs, an empty value is valid (e.g. an intentionally blank
// secret entry). Values containing a comma can't be expressed this way -
// the VALIDATION message points at --from-file instead. The message never
// quotes the pair: it may be, or hold the second half of, a secret value.
func parseLiteralPairs(s string) (map[string]any, error) {
	return parsePairs(s, "from-literal", true, func(string) error {
		return clierr.New(clierr.CodeValidation,
			"malformed --from-literal value; pass key=value pairs separated by commas; a value containing a comma goes in a file: give it with --from-file <key>=<path>, where a <path> of - reads stdin")
	})
}

type createSecretCmd struct {
	clients engine.ClusterClientFactory
	src     engine.FileSource
}

// NewCreateSecret builds `create secret <name> [--from-literal k=v[,k=v...]]
// [--from-file [key=]path]... [--from-env-file path]... [--type <t>]`
// (mutating) with two routing modes,
// exactly one of which the flags select: --namespace (an ordinary namespaced
// Secret on the target cluster) and --project (a project-scoped Secret,
// written on the management cluster into the project's backing namespace -
// Rancher's own GetProjectBackingNamespace fallback semantics). src reads the
// files and stdin of --from-file and --from-env-file.
func NewCreateSecret(clients engine.ClusterClientFactory, src engine.FileSource) runtime.Command {
	return &createSecretCmd{clients: clients, src: src}
}

func (createSecretCmd) Describe() runtime.Descriptor {
	namespace := engine.NamespaceFlag(false)
	namespace.Desc = "`namespace` for the secret"
	return runtime.Descriptor{
		Name:        "create secret",
		Usage:       "Create a secret, optionally project-scoped",
		CommandType: runtime.Mutating,
		Desc: "Creates a Secret in --namespace, or a project-scoped Secret in the backing namespace of --project. " +
			"--from-literal gives key=value pairs on the command line, separated by commas; a value with a comma is refused. " +
			"--from-file [key=]path reads a value from a file and can be repeated. As in kubectl create secret generic, " +
			"the key is the last element of the path when left out, a key and a path cannot contain \"=\" and the Secret keeps the bytes of the file as they are in data; " +
			"unlike kubectl, a directory is refused and a comma is part of a path. " +
			"--from-file key=- reads stdin, once, with every UTF-8 byte order mark at its start dropped and a UTF-16 mark kept; stdin must not be a terminal or empty, and a path that names stdin, such as /dev/stdin, is read the same way. " +
			"The preview warns of a file that starts with a UTF-8 or a UTF-16 byte order mark, and of stdin that starts with a UTF-16 mark. " +
			"A file that is a terminal is refused, and so is a value of more than 1 MiB, the size limit of a Secret. " +
			"--from-env-file path reads KEY=value lines as kubectl create secret generic does: a line is split at its first \"=\", the value keeps its quotes and trailing white space, and a blank line and a line that starts with # are skipped; it can be repeated, a key given twice is refused, and it cannot be combined with --from-file or --from-literal. " +
			"Unlike kubectl, --from-env-file with a path of - reads stdin, once, with every UTF-8 byte order mark at its start dropped; a line with no \"=\" is refused, where kubectl reads the environment variable of that name; and a line of more than 64 KiB is read. " +
			"The preview warns of a value in quotes, and of a file with no KEY=value line. " +
			"A refusal says which --from-file or --from-env-file argument it is about by its position, and which line of an env file by its number, and never repeats their text: a pasted secret stays out of the error; a refusal of the server is shown as the server wrote it. " +
			"The preview hides every value. " +
			"To set labels, annotations or other fields these flags do not cover, create the Secret from a manifest; to see the command for a manifest, run: `rancher schema --kind secret`.",
		Args: []runtime.ArgSpec{{Name: "name", Type: "string", Required: true}},
		Flags: []runtime.ArgSpec{
			namespace,
			engine.ClusterFlag(true, true),
			runtime.ProjectFlag(false, "create a project-scoped secret in this project's backing namespace; Rancher copies it into every namespace of the project (not with --namespace)"),
			{Name: "from-literal", Type: "string", Once: true, Desc: "secret data as `key=value` pairs (comma-separated); give a credential with --from-file"},
			{Name: flagFromFile, Type: "stringSlice", Secret: true, Desc: "a secret value read from a file, as `[key=]path`; key=- reads stdin once"},
			{Name: flagFromEnvFile, Type: "stringSlice", Secret: true, Desc: "a file of KEY=value lines, given as `path`; a path of - reads stdin once"},
			{Name: "type", Type: "string", Desc: "secret `type` (default Opaque)"},
		},
		Examples: []string{
			"rancher create secret app-secret --namespace team-a --cluster c-x --from-literal key=v1,other=v2 --apply --yes",
			"rancher create secret registry-auth --namespace tools --cluster c-x --type kubernetes.io/dockerconfigjson --from-file .dockerconfigjson=./config.json --apply --yes",
			"rancher create secret shared-cred --project p-x --cluster c-x --from-file token=- --apply --yes < token.txt",
			"rancher create secret app-env --namespace team-a --cluster c-x --from-env-file ./app.env --apply --yes",
		},
		Destructive: "true",
		Auth:        true,
		Shape:       runtime.ShapeText,
		SecretInput: true,
	}
}

func (c createSecretCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	args := in.Args()
	if len(args) == 0 || args[0] == "" {
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation, "argument <name> is required")
	}
	name := args[0]

	projectScoped := in.String(runtime.FlagProject) != ""
	nsFlag := in.String("namespace")
	switch {
	case projectScoped && nsFlag != "":
		return safety.Effect{}, nil, clierr.New(clierr.CodeValidation,
			"--project and --namespace cannot be combined: --project creates a project-scoped secret in the project's backing namespace, --namespace creates a secret in that namespace")
	case !projectScoped && nsFlag == "":
		ce := clierr.New(clierr.CodeValidation,
			"pass --namespace <namespace> to create a secret in a namespace, or --project <project> to create a project-scoped secret")
		if cluster := in.String(engine.FlagCluster); cluster != "" {
			ce = ce.WithHintCommand(clierr.NewCommand("access projects").FlagValue("--cluster", cluster))
		}
		return safety.Effect{}, nil, ce
	}

	envWords, err := envFileWords(in, in.String("from-literal"))
	if err != nil {
		return safety.Effect{}, nil, err
	}
	var stringData map[string]any
	if literal := in.String("from-literal"); literal != "" {
		var err error
		stringData, err = parseLiteralPairs(literal)
		if err != nil {
			return safety.Effect{}, nil, err
		}
	}
	words, err := fileWords(in, stringData)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	secretType := in.String("type")
	if secretType == "" {
		secretType = "Opaque"
	}

	secretKind, _ := kinds.Lookup("secret")

	if projectScoped {
		cluster, err := engine.ResolveDownstreamCluster(ctx, c.clients, in, true)
		if err != nil {
			return safety.Effect{}, nil, err
		}
		// The project is resolved on the downstream cluster it belongs to;
		// the secret itself is written through the local cluster.
		p, _, err := runtime.TypedProjectOn(ctx, in, cluster)
		if err != nil {
			return safety.Effect{}, nil, err
		}
		projectID := p.ID
		backingNS, statusEmpty, err := BackingNamespace(ctx, c.clients, cluster, projectID)
		if err != nil {
			return safety.Effect{}, nil, err
		}
		data, fileWarnings, err := c.readValues(words, envWords)
		if err != nil {
			return safety.Effect{}, nil, err
		}

		obj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1",
			"kind":       "Secret",
			"metadata": map[string]any{
				"name":      name,
				"namespace": backingNS,
				"labels":    map[string]any{projectScopedSecretLabel: projectID},
			},
			"type": secretType,
		}}
		setSecretData(obj, stringData, data)

		client, err := c.clients.Cluster(ctx, engine.LocalCluster)
		if err != nil {
			return safety.Effect{}, nil, err
		}
		eff, exec, err := engine.PlanCreate(ctx, client, secretKind.GVR, backingNS, obj, secretKind.Redaction(), cluster, secretKind.Name, "Secret", secretKind.Sensitive)
		if err != nil {
			return safety.Effect{}, nil, err
		}
		eff.Warnings = append(eff.Warnings, fileWarnings...)
		if statusEmpty {
			// status.backingNamespace was absent/empty; the fallback still
			// writes to a namespace, but Rancher might not copy the secret
			// into the project's namespaces.
			inner := exec
			exec = func(ctx context.Context) (runtime.Result, error) {
				res, err := inner(ctx)
				if err != nil {
					return res, err
				}
				res.Warnings = append(res.Warnings, fmt.Sprintf("the project has no status.backingNamespace yet; Rancher might not copy this project-scoped secret into the project's namespaces (copying needs Rancher %s or later, the oldest version this CLI supports)", config.MinRancherVersion))
				return res, nil
			}
		}
		return eff, exec, nil
	}

	cluster, err := engine.ResolveDownstreamCluster(ctx, c.clients, in, true)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	data, fileWarnings, err := c.readValues(words, envWords)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata":   map[string]any{"name": name, "namespace": nsFlag},
		"type":       secretType,
	}}
	setSecretData(obj, stringData, data)
	client, err := c.clients.Cluster(ctx, cluster)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	eff, exec, err := engine.PlanCreate(ctx, client, secretKind.GVR, nsFlag, obj, secretKind.Redaction(), cluster, secretKind.Name, "Secret", secretKind.Sensitive)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	eff.Warnings = append(eff.Warnings, fileWarnings...)
	return eff, exec, nil
}

// setSecretData puts the --from-literal pairs in the stringData field of obj
// and the --from-file or --from-env-file values in its data field, each only
// when it has a pair.
func setSecretData(obj *unstructured.Unstructured, stringData, data map[string]any) {
	if stringData != nil {
		_ = unstructured.SetNestedMap(obj.Object, stringData, "stringData")
	}
	if len(data) > 0 {
		_ = unstructured.SetNestedMap(obj.Object, data, "data")
	}
}
