package runtime

import (
	"sync"

	"github.com/rancher/rancher-cli/internal/output"
)

// RunProfile is the profile object of one run and the form a result of the
// command carries it in. The CLI layer builds it before the command runs
// and may replace the object after the run resolves its connection; every
// envelope rendered after that carries the new object.
type RunProfile struct {
	mu          sync.Mutex
	object      *output.Profile
	pluginLogin bool
	result      output.ProfileForm
}

// NewRunProfile is the profile object of a run whose results carry it in
// the form result: full for a change, short for a read, name-only for a
// command that changes a profile's own record.
func NewRunProfile(result output.ProfileForm) *RunProfile {
	return &RunProfile{result: result}
}

// Set replaces the object; pluginLogin puts it under the key pluginLogin in
// place of profile. A nil object removes it.
func (p *RunProfile) Set(object *output.Profile, pluginLogin bool) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.object, p.pluginLogin = object, pluginLogin
}

// Object is the object as built, and whether it is a plugin login's.
func (p *RunProfile) Object() (*output.Profile, bool) {
	if p == nil {
		return nil, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.object, p.pluginLogin
}

// in is the object in form, with its key.
func (p *RunProfile) in(form output.ProfileForm) (*output.Profile, bool) {
	object, pluginLogin := p.Object()
	return object.In(form), pluginLogin
}

// forResult is the object of a result: in the command's result form.
func (p *RunProfile) forResult() (*output.Profile, bool) {
	if p == nil {
		return nil, false
	}
	return p.in(p.result)
}

// forPreview is the object of a preview and forError of an error: the full
// object, or the name-only one for a command whose results carry that form
// and for a profile whose selection or connection was refused.
func (p *RunProfile) forPreview() (*output.Profile, bool) { return p.forError() }

func (p *RunProfile) forError() (*output.Profile, bool) {
	if p == nil {
		return nil, false
	}
	if p.result == output.ProfileNameOnly {
		return p.in(output.ProfileNameOnly)
	}
	return p.in(output.ProfileFull)
}

// forPreviewText is the object the text preview names the profile and the
// server URL from: the full object only.
func (p *RunProfile) forPreviewText() *output.Profile {
	object, _ := p.forPreview()
	if object == nil || object.Form != output.ProfileFull {
		return nil
	}
	return object
}
