package clierr

// Class says which way out a refusal of the exec plugin gives. The plugin runs
// inside kubectl, which has no terminal for a person to type into, so what a
// refusal tells the reader to do first decides whether the reader can act on
// it. The class is data on the error and never reaches the envelope.
type Class uint8

const (
	// ClassUnset is an error nothing classified.
	ClassUnset Class = iota
	// ClassFixInKubeconfig is a refusal that a change inside kubectl or the
	// kubeconfig answers: it says that first, and a rancher command may follow.
	ClassFixInKubeconfig
	// ClassNoFixInKubeconfig is a refusal that no change inside kubectl or the
	// kubeconfig answers.
	ClassNoFixInKubeconfig
	// ClassAfterLogin is a refusal reachable only after a login was stored
	// with auth login: it may name rancher commands first.
	ClassAfterLogin
)

// String is the class as the plugin's error table names it.
func (c Class) String() string {
	switch c {
	case ClassFixInKubeconfig:
		return "fix in the kubeconfig"
	case ClassNoFixInKubeconfig:
		return "no fix in the kubeconfig"
	case ClassAfterLogin:
		return "after auth login"
	}
	return "unset"
}

// Class is the class set on the error, ClassUnset for none.
func (e *Error) Class() Class { return e.class }

// WithClass sets the class of the error and returns it. The message, code and
// every other field stay as they are.
func (e *Error) WithClass(c Class) *Error { e.class = c; return e }
