package engine

import (
	"errors"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// NoteLostValue adds note to the message of err, the error of a write of a
// command that shows a value once, when the write's result is unknown: note
// says what the write may have left on the server whose value was never
// shown, and how to find it and act on it. The OutcomeUnknown field, the hint
// and the cause stay. Any other error is returned as it is.
func NoteLostValue(err error, note string) error {
	ce, ok := errors.AsType[*clierr.Error](err)
	if !ok || !ce.OutcomeUnknown {
		return err
	}
	return ce.WithMessage(ce.Message + "; " + note)
}
