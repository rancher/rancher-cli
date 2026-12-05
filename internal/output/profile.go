package output

import (
	"encoding/json"

	"github.com/rancher/rancher-cli/internal/clierr"
)

// ProfileForm is how much of the profile object an envelope carries.
type ProfileForm int

const (
	// ProfileFull carries the name, the server URL, the user, the credential
	// and how the profile was chosen.
	ProfileFull ProfileForm = iota
	// ProfileShort carries the name and the credential.
	ProfileShort
	// ProfileNameOnly carries the name and how the profile was chosen.
	ProfileNameOnly
)

// ProfileUser is the user a profile records: its kind and id, never the
// login name.
type ProfileUser struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// ProfileCredential is where the run's credential comes from. Helper is the
// name of the credential helper and is set only when Source is helper.
type ProfileCredential struct {
	Source string `json:"source"`
	Helper string `json:"helper,omitempty"`
}

// Profile is the profile object of an envelope: the profile the run used,
// its server URL as config.DisplayServerURL prints it, the user when the
// credential is the profile's stored login (nil otherwise), the credential
// and how the profile was chosen. It is built from the config the run
// loaded and checks nothing with the server.
type Profile struct {
	Name       string
	URL        string
	User       *ProfileUser
	Credential ProfileCredential
	ChosenBy   string
	// Form is the form the object was built in: full, or name-only for a
	// profile whose selection or connection was refused.
	Form ProfileForm
}

// In returns the object in form. A name-only object stays name-only: it has
// nothing more to give. A form that would carry no key gives nil.
func (p *Profile) In(form ProfileForm) *Profile {
	if p == nil {
		return nil
	}
	out := *p
	if p.Form == ProfileNameOnly {
		form = ProfileNameOnly
	}
	out.Form = form
	if form == ProfileNameOnly && out.Name == "" {
		return nil
	}
	if out.User != nil {
		u := *out.User
		out.User = &u
	}
	return &out
}

// withoutRemovalMark is p with clierr.RemovalMark removed from each of its
// strings: an envelope says nothing about removed characters.
func (p *Profile) withoutRemovalMark() *Profile {
	out := *p
	out.Name = clierr.WithoutRemovalMark(out.Name)
	out.URL = clierr.WithoutRemovalMark(out.URL)
	if out.User != nil {
		out.User = &ProfileUser{Kind: clierr.WithoutRemovalMark(out.User.Kind), ID: clierr.WithoutRemovalMark(out.User.ID)}
	}
	out.Credential.Helper = clierr.WithoutRemovalMark(out.Credential.Helper)
	return &out
}

// fullProfile is the JSON of the full form: user is always present, null
// when the user is not known.
type fullProfile struct {
	Name       string            `json:"name,omitempty"`
	URL        string            `json:"url"`
	User       *ProfileUser      `json:"user"`
	Credential ProfileCredential `json:"credential"`
	ChosenBy   string            `json:"chosenBy,omitempty"`
}

type shortProfile struct {
	Name       string            `json:"name,omitempty"`
	Credential ProfileCredential `json:"credential"`
}

type nameOnlyProfile struct {
	Name     string `json:"name"`
	ChosenBy string `json:"chosenBy,omitempty"`
}

// MarshalJSON writes the keys of p's form. The yaml format is written from
// this JSON.
func (p Profile) MarshalJSON() ([]byte, error) {
	switch p.Form {
	case ProfileShort:
		return json.Marshal(shortProfile{Name: p.Name, Credential: p.Credential})
	case ProfileNameOnly:
		return json.Marshal(nameOnlyProfile{Name: p.Name, ChosenBy: p.ChosenBy})
	}
	return json.Marshal(fullProfile{Name: p.Name, URL: p.URL, User: p.User, Credential: p.Credential, ChosenBy: p.ChosenBy})
}

// SetProfile puts p on env under the key profile, or pluginLogin when
// pluginLogin is true; a nil p sets neither.
func (env *Envelope) SetProfile(p *Profile, pluginLogin bool) {
	env.Profile, env.PluginLogin = nil, nil
	if p == nil {
		return
	}
	p = p.withoutRemovalMark()
	if pluginLogin {
		env.PluginLogin = p
		return
	}
	env.Profile = p
}
