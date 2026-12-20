package runtime

import (
	"bytes"
	"context"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/runtime/safety"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// editionDesc is a mutating command with the edition gate and flags.
func editionDesc() Descriptor {
	return Descriptor{Name: "create widget", CommandType: Mutating, Destructive: "false", Shape: ShapeText,
		Args:    []ArgSpec{{Name: "name", Type: "string", Required: true}},
		Flags:   []ArgSpec{{Name: "cluster", Type: "string"}, {Name: "size", Type: "stringSlice"}, {Name: "fast", Type: "bool"}, {Name: "from", Type: "string"}},
		Edition: EditionRequirement{Feature: "widgets"}}
}

// runEdition runs the command on a server of the edition and reports the
// refusal, whether Plan ran, and the checker.
func runEdition(t *testing.T, edition EditionOutcome, in mapInput) (*clierr.Error, bool, *stubChecker) {
	t.Helper()
	checker := &stubChecker{edition: edition, dec: CapabilityDecision{Server: "https://rancher.example.com"}}
	planned := false
	cmd := fakeMutating{d: editionDesc(),
		eff:  safety.Effect{Action: safety.ActionCreate, PreviewSource: safety.PreviewServerDryRun, DisplayKind: "widget", DisplayName: "w1"},
		exec: func(context.Context) (Result, error) { planned = true; return Result{}, nil }}
	var out bytes.Buffer
	_, ce := Run(t.Context(), planWatch{cmd, &planned}, in, IO{Out: &out, Err: &out, Format: "json", Capability: checker, DryRun: true}, safety.Binding{})
	return ce, planned, checker
}

// planWatch records that Plan ran.
type planWatch struct {
	fakeMutating
	planned *bool
}

func (p planWatch) Plan(ctx context.Context, in Input) (safety.Effect, ExecuteFunc, error) {
	*p.planned = true
	return p.fakeMutating.Plan(ctx, in)
}

func typedInput() mapInput {
	return mapInput{a: []string{"w1"}, s: map[string]string{"cluster": "c-abc"}, sl: map[string][]string{"size": {"1", "2"}},
		b: map[string]bool{"fast": false}, is: map[string]bool{"cluster": true, "size": true, "fast": true}}
}

// TestTheEditionGateRunsTheCommandOnRancherPrime asserts that a Rancher Prime
// server lets the command run after one edition read and no capability read.
func TestTheEditionGateRunsTheCommandOnRancherPrime(t *testing.T) {
	t.Parallel()
	ce, planned, checker := runEdition(t, EditionPrime, typedInput())
	require.Nil(t, ce)
	assert.True(t, planned)
	assert.Equal(t, 1, checker.editionCalls)
	assert.Equal(t, 0, checker.calls, "the command has no capability requirement")
}

// TestTheEditionGateRefusesACommunityServer asserts PRIME_REQUIRED with the
// message, the details and no hint, whatever was typed, before Plan.
func TestTheEditionGateRefusesACommunityServer(t *testing.T) {
	t.Parallel()
	ce, planned, _ := runEdition(t, EditionCommunity, typedInput())
	require.NotNil(t, ce)
	assert.False(t, planned, "nothing but the edition read runs")
	assert.Equal(t, clierr.CodePrimeRequired, ce.Code)
	assert.Equal(t, "create widget requires Rancher Prime; the connected server does not have Rancher Prime; "+clierr.LearnMorePrimeURL, ce.Message)
	assert.Equal(t, clierr.PrimeRequiredDetails{Feature: "widgets", Server: "https://rancher.example.com"}, ce.Details)
	assert.Empty(t, ce.Hint, "the refusal gives no other command")
}

// TestTheEditionRefusalIsTheRefusalOfTheCapabilityCheck asserts that the
// edition gate on a community server refuses with the code, message, details,
// hint and retryable flag of the PRIME_REQUIRED refusal of a command whose
// capability requirement is CapabilityPrime.
func TestTheEditionRefusalIsTheRefusalOfTheCapabilityCheck(t *testing.T) {
	t.Parallel()
	gated, _, _ := runEdition(t, EditionCommunity, typedInput())
	require.NotNil(t, gated)
	d := editionDesc()
	d.Edition = EditionRequirement{}
	d.Capability = CapabilityRequirement{Tier: CapabilityPrime, Feature: "widgets"}
	checker := &stubChecker{dec: CapabilityDecision{Outcome: CapabilityPrimeRequired, Server: "https://rancher.example.com"}}
	cmd := fakeMutating{d: d,
		eff:  safety.Effect{Action: safety.ActionCreate, PreviewSource: safety.PreviewServerDryRun, DisplayKind: "widget", DisplayName: "w1"},
		exec: func(context.Context) (Result, error) { return Result{}, nil }}
	var out bytes.Buffer
	_, tiered := Run(t.Context(), cmd, typedInput(), IO{Out: &out, Err: &out, Format: "json", Capability: checker, DryRun: true}, safety.Binding{})
	require.NotNil(t, tiered)
	assert.Equal(t, tiered.Code, gated.Code)
	assert.Equal(t, tiered.Message, gated.Message)
	assert.Equal(t, tiered.Details, gated.Details)
	assert.Equal(t, tiered.Hint, gated.Hint)
	assert.Equal(t, tiered.Retryable, gated.Retryable)
}

// TestTheEditionGateRefusesAnEditionThatCannotBeRead asserts GENERIC, not
// retryable and with no hint, when the server responds without a known
// edition.
func TestTheEditionGateRefusesAnEditionThatCannotBeRead(t *testing.T) {
	t.Parallel()
	ce, planned, _ := runEdition(t, EditionUnknown, typedInput())
	require.NotNil(t, ce)
	assert.False(t, planned)
	assert.Equal(t, clierr.CodeGeneric, ce.Code)
	assert.False(t, ce.Retryable)
	assert.Equal(t, "the edition of this server could not be read (the version endpoint does not say whether the server has Rancher Prime); "+
		"create widget requires Rancher Prime; "+clierr.LearnMorePrimeURL, ce.Message)
	assert.Empty(t, ce.Hint)
}

// TestTheEditionRefusalOfAFailedReadCarriesItsCause asserts that a failed read
// of the edition ends with the code, the retryable flag and the message of the
// read's error, has no hint, and never runs Plan.
func TestTheEditionRefusalOfAFailedReadCarriesItsCause(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		cause     *clierr.Error
		retryable bool
	}{
		{"a server error", clierr.New(clierr.CodeGeneric, "the server responded 503 Service Unavailable").WithRetryable(true), true},
		{"a refused read", clierr.New(clierr.CodeAuth, "the server responded 401 Unauthorized"), false},
		{"a refused connection", clierr.New(clierr.CodeGeneric, "dial tcp 127.0.0.1:443: connect: connection refused"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checker := &stubChecker{edition: EditionUnknown, editionErr: &EditionReadError{Err: tc.cause}, dec: CapabilityDecision{Server: "https://rancher.example.com"}}
			planned := false
			cmd := fakeMutating{d: editionDesc(),
				eff:  safety.Effect{Action: safety.ActionCreate, PreviewSource: safety.PreviewServerDryRun, DisplayKind: "widget", DisplayName: "w1"},
				exec: func(context.Context) (Result, error) { return Result{}, nil }}
			var out bytes.Buffer
			_, ce := Run(t.Context(), planWatch{cmd, &planned}, typedInput(), IO{Out: &out, Err: &out, Format: "json", Capability: checker, DryRun: true}, safety.Binding{})
			require.NotNil(t, ce)
			assert.False(t, planned)
			assert.Equal(t, tc.cause.Code, ce.Code)
			assert.Equal(t, tc.retryable, ce.Retryable)
			assert.Contains(t, ce.Message, "the edition of this server could not be read ("+tc.cause.Message+"); create widget requires Rancher Prime")
			assert.Empty(t, ce.Hint)
		})
	}
}

// TestIsPrimeIsTheCapabilityTierOrTheEditionGate asserts the one predicate of
// the Prime marker.
func TestIsPrimeIsTheCapabilityTierOrTheEditionGate(t *testing.T) {
	t.Parallel()
	assert.True(t, editionDesc().IsPrime())
	assert.True(t, Descriptor{Capability: CapabilityRequirement{Tier: CapabilityPrime, Feature: "f"}}.IsPrime())
	assert.False(t, Descriptor{Capability: CapabilityRequirement{Tier: CapabilityDiscovery}}.IsPrime())
	assert.False(t, Descriptor{}.IsPrime())
}

// TestTheEditionGateReturnsTheErrorOfAServerThatCannotBeResolved asserts that
// a run with no usable profile ends with that error, not with VALIDATION.
func TestTheEditionGateReturnsTheErrorOfAServerThatCannotBeResolved(t *testing.T) {
	t.Parallel()
	checker := &stubChecker{editionErr: clierr.New(clierr.CodeNotLoggedIn, "not logged in")}
	var out bytes.Buffer
	_, ce := Run(t.Context(), refusingPlanMutating{d: editionDesc(), t: t}, typedInput(), IO{Out: &out, Err: &out, Format: "json", Capability: checker}, safety.Binding{})
	require.NotNil(t, ce)
	assert.Equal(t, clierr.CodeNotLoggedIn, ce.Code)
}
