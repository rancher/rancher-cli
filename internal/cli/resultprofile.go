package cli

import (
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/output"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// localProfileForms maps every local command that acts with a profile (its
// class is checked or self-checked) to the form its results carry the
// profile object in. A local command that acts with a profile and has no row
// carries none.
var localProfileForms = map[string]output.ProfileForm{
	// Its result is the kubeconfig's bytes, which carry no envelope; its
	// errors carry the full object.
	"kubeconfig":  output.ProfileFull,
	"auth status": output.ProfileShort,
	// The commands that change a profile's own record carry only the name
	// and how the profile was chosen: data reports the state after the
	// change.
	"auth login":               output.ProfileNameOnly,
	"auth logout":              output.ProfileNameOnly,
	"auth delete-profile":      output.ProfileNameOnly,
	"auth set-default-profile": output.ProfileNameOnly,
	"auth set-server-ca":       output.ProfileNameOnly,
}

// profileResultForm is the form the results of the command described by d
// carry the profile object in: full for a change, short for a read, the
// form of localProfileForms for a local command; ok is false for a command
// that carries none (it acts with no profile).
func profileResultForm(d runtime.Descriptor) (form output.ProfileForm, ok bool) {
	switch profileClassOf(d) {
	case profileChecked, profileSelfChecked:
	default:
		return 0, false
	}
	switch d.CommandType {
	case runtime.Mutating:
		return output.ProfileFull, true
	case runtime.ReadOnly:
		return output.ProfileShort, true
	}
	form, ok = localProfileForms[d.Name]
	return form, ok
}

// namesNoProfile reports whether the line names no profile to act on:
// auth logout --all, auth set-default-profile --clear and auth
// set-default-profile with no name and no --clear (a refusal that lists the
// profiles), and auth login --url with no name and no selection, which takes
// the host's name.
func namesNoProfile(d runtime.Descriptor, in *Input, run profileRun) bool {
	switch d.Name {
	case "auth logout":
		return in.Bool("all")
	case "auth set-default-profile":
		args := in.Args()
		return in.Bool("clear") || len(args) == 0 || args[0] == ""
	case "auth login":
		return in.String("url") != "" && !run.sel.Selected()
	}
	return false
}

// profileObject builds the profile object of one run from the config the
// run loaded, before the command runs, and builds it again from that config
// after every resolution of the run's connection.
type profileObject struct {
	cfg  *config.Config
	sel  config.Selection
	opts config.RunProfileOptions
	// named is set for a command whose results carry the name-only form:
	// it acts on a profile's own record by its name, and the object names
	// that profile with none of the steps of a connection.
	named bool
	run   *runtime.RunProfile
}

// newProfileObject is the profile object of a run of d, nil for a run that
// carries none: a command that acts with no profile, a line that names no
// profile, a usage conflict of --profile, or a run with no config.
func newProfileObject(d runtime.Descriptor, in *Input, cfg *config.Config, run profileRun) *profileObject {
	form, ok := profileResultForm(d)
	if !ok || cfg == nil || run.conflict || namesNoProfile(d, in, run) {
		return nil
	}
	o := &profileObject{
		cfg:   cfg,
		sel:   run.sel,
		opts:  config.RunProfileOptions{PluginLogins: d.Name == "auth logout" || d.Name == "auth delete-profile"},
		named: form == output.ProfileNameOnly,
		run:   runtime.NewRunProfile(form),
	}
	o.set(o.build())
	return o
}

// build is the object of the run's config as it is now.
func (o *profileObject) build() *config.RunProfile {
	if o.named {
		return o.cfg.NamedProfileFor(o.sel, o.opts)
	}
	return o.cfg.RunProfileFor(o.sel, o.opts)
}

// forPipeline is the object the pipeline renders, nil for none.
func (o *profileObject) forPipeline() *runtime.RunProfile {
	if o == nil {
		return nil
	}
	return o.run
}

// resolvedFunc is resolved as a function value, nil for none.
func (o *profileObject) resolvedFunc() func(config.Effective) {
	if o == nil {
		return nil
	}
	return o.resolved
}

// resolved builds the object again after a resolution of the run's
// connection: from the run's config, which a second load under a
// credential helper replaced in place, and with no user and the credential
// source none when the token read found no token for the profile's stored
// login. It reads nothing.
func (o *profileObject) resolved(eff config.Effective) {
	p := o.build()
	if eff.NoStoredToken() {
		p = p.WithoutStoredToken()
	}
	o.set(p)
}

func (o *profileObject) set(p *config.RunProfile) {
	if p == nil {
		o.run.Set(nil, false)
		return
	}
	object := &output.Profile{
		Name:       p.Name,
		URL:        p.URL,
		Credential: output.ProfileCredential{Source: string(p.Source), Helper: p.Helper},
		ChosenBy:   p.ChosenBy,
		Form:       output.ProfileFull,
	}
	if p.User != nil {
		object.User = &output.ProfileUser{Kind: p.User.Kind, ID: p.User.ID}
	}
	if p.NameOnly {
		object.Form = output.ProfileNameOnly
	}
	o.run.Set(object, p.PluginLogin)
}
