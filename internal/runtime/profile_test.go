package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"

	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
)

func fullObject() *output.Profile {
	return &output.Profile{
		Name: "alice-prod", URL: "https://rancher.example.com",
		User:       &output.ProfileUser{Kind: "user", ID: "u-1"},
		Credential: output.ProfileCredential{Source: "stored"}, ChosenBy: "flag",
	}
}

var (
	fullKeys     = map[string]any{"name": "alice-prod", "url": "https://rancher.example.com", "user": map[string]any{"kind": "user", "id": "u-1"}, "credential": map[string]any{"source": "stored"}, "chosenBy": "flag"}
	shortKeys    = map[string]any{"name": "alice-prod", "credential": map[string]any{"source": "stored"}}
	nameOnlyKeys = map[string]any{"name": "alice-prod", "chosenBy": "flag"}
)

// runProfileOf is a run profile whose results carry the object in form.
func runProfileOf(form output.ProfileForm, object *output.Profile, pluginLogin bool) *RunProfile {
	p := NewRunProfile(form)
	p.Set(object, pluginLogin)
	return p
}

// profileKeyCount is how many keys named profile or pluginLogin the document
// has at any depth.
func profileKeyCount(v any) int {
	n := 0
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if k == "profile" || k == "pluginLogin" {
				n++
			}
			n += profileKeyCount(x)
		}
	case []any:
		for _, x := range v {
			n += profileKeyCount(x)
		}
	}
	return n
}

// decodeDocument decodes a json or yaml document.
func decodeDocument(t *testing.T, format string, b []byte) map[string]any {
	t.Helper()
	if format == "yaml" {
		j, err := yaml.YAMLToJSON(b)
		require.NoError(t, err, "%s", b)
		b = j
	}
	var m map[string]any
	require.NoError(t, json.Unmarshal(b, &m), "%s", b)
	return m
}

// TestEveryEnvelopeCarriesTheProfileObjectInItsForm asserts, for json and
// yaml, results, previews and errors, that the envelope carries exactly one
// object, at its top level, in the form the command and the object give:
// full on a change, a preview and an error, short on a read, name-only for a
// name-only command or a refused profile, none when the run has no object,
// and under pluginLogin alone for a plugin login.
func TestEveryEnvelopeCarriesTheProfileObjectInItsForm(t *testing.T) {
	t.Parallel()
	refused := &output.Profile{Name: "alice-prod", ChosenBy: "flag", Form: output.ProfileNameOnly}
	readCmd := fakeRead{d: Descriptor{Name: "get widget", CommandType: ReadOnly}, res: Result{Kind: "Widget", Data: map[string]any{"name": "x"}}}
	failingRead := fakeRead{d: Descriptor{Name: "get widget", CommandType: ReadOnly}, err: errors.New("boom")}
	change := func() fakeMutating {
		return fakeMutating{d: mutatingDesc(), eff: safety.Effect{PreviewSource: safety.PreviewServerDryRun, Action: safety.ActionUpdate, Target: "x", DisplayKind: "widget", DisplayName: "x"},
			exec: func(context.Context) (Result, error) { return Result{Kind: "Widget"}, nil }}
	}
	type row struct {
		name    string
		cmd     func(*testing.T) Command
		io      IO
		profile *RunProfile
		stderr  bool
		key     string
		want    map[string]any
	}
	rows := []row{
		{name: "a read result", cmd: func(*testing.T) Command { return readCmd }, profile: runProfileOf(output.ProfileShort, fullObject(), false), key: "profile", want: shortKeys},
		{name: "a read error", cmd: func(*testing.T) Command { return failingRead }, profile: runProfileOf(output.ProfileShort, fullObject(), false), stderr: true, key: "profile", want: fullKeys},
		{name: "a change result", cmd: func(*testing.T) Command { return change() }, io: IO{Apply: true}, profile: runProfileOf(output.ProfileFull, fullObject(), false), key: "profile", want: fullKeys},
		{name: "a preview", cmd: func(*testing.T) Command { return change() }, io: IO{DryRun: true}, profile: runProfileOf(output.ProfileFull, fullObject(), false), key: "profile", want: fullKeys},
		{name: "a name-only command's result", cmd: func(*testing.T) Command { return readCmd }, profile: runProfileOf(output.ProfileNameOnly, fullObject(), false), key: "profile", want: nameOnlyKeys},
		{name: "a name-only command's error", cmd: func(*testing.T) Command { return failingRead }, profile: runProfileOf(output.ProfileNameOnly, fullObject(), false), stderr: true, key: "profile", want: nameOnlyKeys},
		{name: "a refused profile's error", cmd: func(*testing.T) Command { return failingRead }, profile: runProfileOf(output.ProfileShort, refused, false), stderr: true, key: "profile", want: nameOnlyKeys},
		{name: "a plugin login's result", cmd: func(*testing.T) Command { return readCmd }, profile: runProfileOf(output.ProfileNameOnly, refused, true), key: "pluginLogin", want: nameOnlyKeys},
		{name: "a plugin login's error", cmd: func(*testing.T) Command { return failingRead }, profile: runProfileOf(output.ProfileNameOnly, refused, true), stderr: true, key: "pluginLogin", want: nameOnlyKeys},
		{name: "a result with no object", cmd: func(*testing.T) Command { return readCmd }},
		{name: "an error with no object", cmd: func(*testing.T) Command { return failingRead }, stderr: true},
		{name: "a run profile with no object", cmd: func(*testing.T) Command { return failingRead }, profile: runProfileOf(output.ProfileFull, nil, false), stderr: true},
	}
	for _, format := range []string{"json", "yaml"} {
		for _, r := range rows {
			t.Run(format+"/"+r.name, func(t *testing.T) {
				t.Parallel()
				var out, errBuf bytes.Buffer
				io := r.io
				io.Out, io.Err, io.Format, io.Profile = &out, &errBuf, format, r.profile
				_, _ = Run(t.Context(), r.cmd(t), mapInput{}, io, safety.Binding{Contract: safety.ContractPublic, Stability: safety.Stable})
				doc := out.Bytes()
				if r.stderr {
					doc = errBuf.Bytes()
				}
				env := decodeDocument(t, format, doc)
				if r.key == "" {
					assert.Zero(t, profileKeyCount(env), "no object: %s", doc)
					return
				}
				assert.Equal(t, 1, profileKeyCount(env), "exactly one object, at the top: %s", doc)
				assert.Equal(t, r.want, env[r.key], "%s", doc)
			})
		}
	}
}

// TestTheProfileObjectFollowsTheLastSet asserts that an envelope rendered
// after the object was replaced carries the new object, the error envelope
// included.
func TestTheProfileObjectFollowsTheLastSet(t *testing.T) {
	t.Parallel()
	p := runProfileOf(output.ProfileShort, fullObject(), false)
	replaced := fullObject()
	replaced.Name, replaced.User, replaced.Credential = "bob", nil, output.ProfileCredential{Source: "none"}
	cmd := fakeRead{d: Descriptor{Name: "get widget", CommandType: ReadOnly}, err: errors.New("boom")}
	var out, errBuf bytes.Buffer
	runCmd := readFunc{d: cmd.d, run: func() (Result, error) {
		p.Set(replaced, false)
		return Result{}, errors.New("boom")
	}}
	_, _ = Run(t.Context(), runCmd, mapInput{}, IO{Out: &out, Err: &errBuf, Format: "json", Profile: p}, safety.Binding{})
	env := decodeDocument(t, "json", errBuf.Bytes())
	assert.Equal(t, map[string]any{"name": "bob", "url": "https://rancher.example.com", "user": nil, "credential": map[string]any{"source": "none"}, "chosenBy": "flag"}, env["profile"])
}

type readFunc struct {
	d   Descriptor
	run func() (Result, error)
}

func (f readFunc) Describe() Descriptor                                     { return f.d }
func (f readFunc) Execute(context.Context, Input, Prompter) (Result, error) { return f.run() }

// TestTheProfileObjectSizeDoesNotGrowWithTheData asserts that the full
// object, compact, is at most its strings plus 200 bytes for a profile name
// of the longest legal length, a long URL, user id and helper name, and that
// a list of 1000 items carries the same object bytes as a list of one.
func TestTheProfileObjectSizeDoesNotGrowWithTheData(t *testing.T) {
	t.Parallel()
	name := strings.Repeat("n", config.MaxEntryNameLength)
	url := "https://" + strings.Repeat("h", 200) + ".example.com:8443"
	id := "u-" + strings.Repeat("i", 254)
	helper := strings.Repeat("p", 64)
	object := &output.Profile{Name: name, URL: url, User: &output.ProfileUser{Kind: "user", ID: id},
		Credential: output.ProfileCredential{Source: "helper", Helper: helper}, ChosenBy: "variable"}
	b, err := json.Marshal(object)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(b), len(name)+len(url)+len(id)+len(helper)+200, "%s", b)

	objectBytes := func(items int) string {
		rows := make([]map[string]string, items)
		for i := range rows {
			rows[i] = map[string]string{"name": "item"}
		}
		var out bytes.Buffer
		cmd := fakeRead{d: Descriptor{Name: "get widget", CommandType: ReadOnly}, res: Result{Kind: "WidgetList", Data: rows}}
		_, ce := Run(t.Context(), cmd, mapInput{}, IO{Out: &out, Err: &out, Format: "json", Profile: runProfileOf(output.ProfileFull, object, false)}, safety.Binding{})
		require.Nil(t, ce)
		var env map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(out.Bytes(), &env))
		var compact bytes.Buffer
		require.NoError(t, json.Compact(&compact, env["profile"]))
		return compact.String()
	}
	assert.Equal(t, objectBytes(1), objectBytes(1000))
}

// TestEffectSchemaListsEveryEffectField asserts that the Effect schema the
// manifest publishes names every JSON key safety.Effect marshals, and no
// other: a field added to or removed from the Effect changes the schema in
// the same change.
func TestEffectSchemaListsEveryEffectField(t *testing.T) {
	t.Parallel()
	var keys []string
	typ := reflect.TypeFor[safety.Effect]()
	for f := range typ.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" || !f.IsExported() {
			continue
		}
		if name == "" {
			name = f.Name
		}
		keys = append(keys, name)
	}
	var schema []string
	for _, f := range effectSchema().Fields {
		schema = append(schema, f.Name)
	}
	assert.ElementsMatch(t, keys, schema)
}
