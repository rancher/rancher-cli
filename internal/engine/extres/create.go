package extres

import (
	"context"
	"crypto/rand"
	"errors"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type createTokenCmd struct {
	clients engine.ClusterClientFactory
}

// NewCreateToken builds `create token [--ttl <dur>] [--description <d>]
// [--cluster <c>]` (mutating): the ext Token store creates a derived bearer
// token (spec.kind stays empty - only Rancher's own login flow sets
// "session"). The store ignores metadata.name/generateName and always
// generates one, so neither is set here.
func NewCreateToken(clients engine.ClusterClientFactory) runtime.Command {
	return &createTokenCmd{clients: clients}
}

func (createTokenCmd) Describe() runtime.Descriptor {
	return runtime.Descriptor{
		Name:        "create token",
		Usage:       "Create a token on the server",
		CommandType: runtime.Mutating,
		Flags: []runtime.ArgSpec{
			{Name: "ttl", Type: "string", Desc: "token expiration, e.g. 30d, 12h (omit for server default)"},
			{Name: "description", Type: "string", Desc: "description of the token, to identify it"},
			{Name: "cluster", Type: "string", Desc: "scope the token to this cluster `id|name`"},
		},
		Examples: []string{
			"rancher create token --ttl 90d --description ci --apply --yes",
		},
		Destructive:  "true", // the token kind is Sensitive
		Auth:         true,
		OutputPolicy: runtime.OnceOnlyOutputPolicy(),
		Delivery:     runtime.DeliveryOnceOnly,
		Shape:        runtime.ShapeText,
	}
}

func (c createTokenCmd) Plan(ctx context.Context, in runtime.Input) (safety.Effect, runtime.ExecuteFunc, error) {
	ttl, err := ParseTTL("ttl", in.String("ttl"))
	if err != nil {
		return safety.Effect{}, nil, err
	}
	ttlMs, err := TTLMilliseconds("ttl", ttl, in.String("ttl"))
	if err != nil {
		return safety.Effect{}, nil, err
	}

	spec := map[string]any{}
	if desc := in.String("description"); desc != "" {
		spec["description"] = desc
	}
	if ttlMs > 0 {
		spec["ttl"] = ttlMs
	}
	if clusterFlag := in.String("cluster"); clusterFlag != "" {
		id, err := c.clients.ResolveCluster(ctx, clusterFlag)
		if err != nil {
			return safety.Effect{}, nil, err
		}
		spec["clusterName"] = id
	}

	requestID := rand.Text()
	tokenKind, _ := kinds.Lookup("token")
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "ext.cattle.io/v1",
		"kind":       "Token",
		"metadata":   map[string]any{"labels": map[string]any{requestIDLabel: requestID}},
		"spec":       spec,
	}}

	client, err := c.clients.Cluster(ctx, engine.LocalCluster)
	if err != nil {
		return safety.Effect{}, nil, err
	}
	eff, _, err := engine.PlanCreate(ctx, client, tokenKind.GVR, "", obj, tokenKind.Redaction(), engine.LocalCluster, tokenKind.Name, "Token", tokenKind.Sensitive)
	if err != nil {
		return safety.Effect{}, nil, err
	}

	list := clierr.NewCommand("get token").FlagKeyValue("--selector", requestIDLabel, requestID).FlagText(" -o yaml")
	exec := func(ctx context.Context) (runtime.Result, error) {
		created, err := client.Create(ctx, tokenKind.GVR, "", obj, false)
		if err != nil {
			return runtime.Result{}, noteLostCreate(err, tokenLost(list), list)
		}
		name := created.GetName()
		recovery := tokenRecovery(clierr.TokenRef{Kind: clierr.TokenKindExt, Name: name, UID: string(created.GetUID())})
		bearer, _, _ := unstructured.NestedString(created.Object, "status", "bearerToken")
		if bearer == "" {
			return runtime.Result{}, clierr.New(clierr.CodeGeneric,
				"the server created the token but returned no bearerToken value").
				WithDetails(clierr.CommittedContextDetails{
					Committed: true, ResourceKind: "Token", ResourceName: name, Recovery: recovery,
				})
		}
		expiresAt, _, _ := unstructured.NestedString(created.Object, "status", "expiresAt")
		bearerLine, shownOnce := runtime.OnceOnlyLine("bearer token", bearer, "bearer token")
		lines := []clierr.Filtered{clierr.Plain(bearerLine)}
		if expiresAt != "" {
			lines = append(lines, clierr.Plain("expires: ").Append(output.FilterValue(expiresAt)))
		}
		res := runtime.MutationTextOf("token", output.FilterValue(name), "created", lines...)
		res.Kind = "TokenCreated"
		res.Data = map[string]string{
			"name":        name,
			"bearerToken": bearer,
			"expiresAt":   expiresAt,
		}
		res.OnceOnlyNotice = shownOnce
		res.CommittedContext = &runtime.CommittedContext{ResourceKind: "Token", ResourceName: name, Recovery: recovery}
		return res, nil
	}
	return eff, exec, nil
}

// tokenRecovery is the text that says how to create the token again: read
// the one the server created, which this run recorded with its uid, and delete
// it.
func tokenRecovery(ref clierr.TokenRef) string {
	return clierr.ReadAndPreviewText("to create it again, delete this one first; read it", clierr.ReadWith, ref, "", "")
}

// noteLostCreate is engine.NoteLostValue for create token and create
// kubeconfig: for an error whose result is unknown, it also makes list the
// hint, in place of the list of every object of the kind; list is the get of
// the objects whose request-id label has the value the request sent. Any other
// error is returned as it is.
func noteLostCreate(err error, note string, list clierr.Command) error {
	err = engine.NoteLostValue(err, note)
	if ce, ok := errors.AsType[*clierr.Error](err); ok && ce.OutcomeUnknown {
		return ce.WithHintCommand(list)
	}
	return err
}

// tokenLost says, for a create of a token whose response was lost, that a
// token the request created, whose bearer token was never shown and cannot be
// read later, and names list, the get of the tokens whose request-id label
// has the value the request sent, which finds exactly that token. The server
// names the token, and the response that held the name was lost: the delete
// command shows the placeholder <name> in its place.
func tokenLost(list clierr.Command) string {
	return clierr.Text("if the request created a token, its bearer token was never shown and cannot be read later",
		clierr.Lead("; list it with: "), list,
		"; <name> is the name that list shows, and to delete the token add --apply --yes after reading the preview of: "+clierr.Rancher+" delete token <name> --dry-run")
}
