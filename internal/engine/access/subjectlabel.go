package access

import (
	"cmp"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/output"
)

// subjectLabel is the subject as the first line of an access answer names it:
// "<display name, else username> (<id>)" for a Rancher user the CLI read; the
// id alone when the display name and the username are both empty or the display
// name (else the username) equals the id; the name alone for any other subject.
// The label passes through the terminal-safety filter, as every server value
// does. The user picker of the Rancher UI shows a user the same way.
func subjectLabel(s AccessSubject) clierr.Filtered {
	who := output.FilterValue(s.Name)
	if shown := cmp.Or(s.DisplayName, s.Username); shown != "" && shown != s.Name {
		return clierr.Sprintf("%s (%s)", output.FilterValue(shown), who)
	}
	return who
}

// subjectLine is the subject of the first line of an access answer: "you" for
// the caller, the label of the subject for anyone else. identity decides it,
// never the text of the name: a subject may be named "you".
func subjectLine(s AccessSubject, identity Identity) clierr.Filtered {
	if identity == IdentityCaller {
		return clierr.Plain("you")
	}
	return subjectLabel(s)
}
