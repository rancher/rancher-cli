package runtime

import (
	"errors"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// errPipelineCheck marks a refusal the pipeline raised from the command line,
// before any capability check or the command's own code ran. It stays
// unexported so that only Run attaches it.
var errPipelineCheck = errors.New("the command pipeline refused the command line before the command ran")

// markPipelineCheck returns a copy of ce that has errPipelineCheck among its
// causes, or ce itself when it has it already.
func markPipelineCheck(ce *clierr.Error) *clierr.Error {
	if errors.Is(ce, errPipelineCheck) {
		return ce
	}
	return ce.WithMessage(ce.Message).WithCause(errors.Join(ce.Unwrap(), errPipelineCheck))
}

// IsPipelineCheck reports whether err is, or wraps, a refusal the pipeline
// raised from the command line before the command ran.
func IsPipelineCheck(err error) bool { return errors.Is(err, errPipelineCheck) }
