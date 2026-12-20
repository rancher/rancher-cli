package runtime

import (
	"context"
	"errors"
	"fmt"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// EditionOutcome is what the connected server's edition reads as.
type EditionOutcome int

const (
	// EditionUnknown is an edition that could not be read: the version
	// endpoint failed, or its RancherPrime field is missing or unrecognized.
	EditionUnknown EditionOutcome = iota
	// EditionCommunity is a server whose version endpoint says it is not
	// Rancher Prime.
	EditionCommunity
	// EditionPrime is a server whose version endpoint says it is Rancher
	// Prime.
	EditionPrime
)

// EditionRequirement is the Rancher Prime gate of a command whose capability
// has no Feature on the server. Run reads the server's edition before any
// other request of the command and refuses the command on a server that is
// not Rancher Prime (PRIME_REQUIRED, the refusal of the capability check) and
// on a server whose edition cannot be read. The refusal of an edition that
// cannot be read is an exception to the rule that an unknown capability
// signal never blocks: with no Feature on the server, the edition is the only
// signal that the server has Rancher Prime. The zero value means no gate. A
// command with the gate carries the Prime marker on every edition
// (Descriptor.IsPrime).
type EditionRequirement struct {
	// Feature is the key that the details of PRIME_REQUIRED carry as
	// feature. The CLI never reads it from the server.
	Feature string
}

// IsSet reports whether the command has the edition gate.
func (r EditionRequirement) IsSet() bool { return r.Feature != "" }

// IsPrime reports whether the command carries the Prime marker: the help
// sentence PrimeSentence, the list marker PrimeMarker and the schema
// manifest's prime and learnMore. A command has it when its capability
// requirement is CapabilityPrime or it has the edition gate.
func (d Descriptor) IsPrime() bool {
	return d.Capability.Tier == CapabilityPrime || d.Edition.IsSet()
}

// EditionReadError is the error of CapabilityChecker.Edition when the read
// of the edition failed (a transport error, or the version endpoint responded
// with an error status): Err is that read's error.
type EditionReadError struct{ Err error }

func (e *EditionReadError) Error() string { return "the edition read failed: " + e.Err.Error() }

func (e *EditionReadError) Unwrap() error { return e.Err }

// checkEdition runs the edition gate of a command that has one: on a Rancher
// Prime server it returns nil; on a community server it returns
// primeRequired, the refusal of the capability check, with no hint. When the
// read of the edition failed, the refusal has the code and the retryable flag
// that clierr.From gives the read's error, with its message: a 5xx is
// retryable, and a transport error is GENERIC and not retryable, as for every
// other request of the CLI, because its error does not tell a connection that
// may come back from a certificate or an address that will fail again. When
// the server responded without a known edition, the refusal is GENERIC. A nil
// streams.Capability is a command registered outside the server-command path,
// an internal error, as for checkCapability.
func checkEdition(ctx context.Context, d Descriptor, streams IO) *clierr.Error {
	req := d.Edition
	if !req.IsSet() {
		return nil
	}
	if streams.Capability == nil {
		return clierr.New(clierr.CodeGeneric,
			fmt.Sprintf("internal error: %s has an edition requirement but no capability checker is set up; "+
				"register the command through the standard server-command path", d.Name))
	}
	edition, server, err := streams.Capability.Edition(ctx)
	var readErr error
	if re, ok := errors.AsType[*EditionReadError](err); ok {
		readErr, err = re.Err, nil
	}
	if err != nil {
		return toClierr(ctx, err)
	}
	if edition == EditionPrime {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return toClierr(ctx, err)
	}
	if edition == EditionCommunity {
		return primeRequired(d.Name, req.Feature, server)
	}
	code, retryable := clierr.CodeGeneric, false
	cause := "the version endpoint does not say whether the server has Rancher Prime"
	if readErr != nil {
		rc := clierr.From(readErr)
		code, retryable, cause = rc.Code, rc.Retryable, rc.Message
	}
	return clierr.New(code,
		fmt.Sprintf("the edition of this server could not be read (%s); %s requires Rancher Prime; %s",
			cause, d.Name, clierr.LearnMorePrimeURL)).WithRetryable(retryable)
}
