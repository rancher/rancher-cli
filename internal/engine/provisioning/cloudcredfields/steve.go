package cloudcredfields

import (
	"encoding/json"
	"errors"
	"slices"
)

// ErrValueNotLeftOut is the error of a credential that the Steve API returned
// with a value of data that is not empty. Its text has no part of the value.
var ErrValueNotLeftOut = errors.New("the Steve API returned a value of data")

// LeftOutValue is one value of data that the Steve API left out: the request
// asked for excludeValues=data, and Steve then returns every value as "".
type LeftOutValue struct{}

// UnmarshalJSON accepts exactly "" and refuses every other value, null
// included, with ErrValueNotLeftOut. The error never has a byte of b.
func (*LeftOutValue) UnmarshalJSON(b []byte) error {
	if string(b) == `""` {
		return nil
	}
	return ErrValueNotLeftOut
}

// SteveSecret is a cloud credential Secret as the Steve API returns it with
// its values left out: the metadata the reader shows and the names of the
// data keys. No value of data and no other annotation has a field.
type SteveSecret struct {
	Metadata SteveSecretMetadata     `json:"metadata"`
	Data     map[string]LeftOutValue `json:"data"`
}

// SteveSecretMetadata is the metadata of a SteveSecret.
type SteveSecretMetadata struct {
	Name              string                 `json:"name"`
	Namespace         string                 `json:"namespace"`
	UID               string                 `json:"uid"`
	ResourceVersion   string                 `json:"resourceVersion"`
	CreationTimestamp string                 `json:"creationTimestamp"`
	Annotations       SteveSecretAnnotations `json:"annotations"`
}

// SteveSecretAnnotations are the two annotations of a SteveSecret that the
// reader shows: the display name and the description.
type SteveSecretAnnotations struct {
	DisplayName string `json:"field.cattle.io/name"`
	Description string `json:"field.cattle.io/description"`
}

// DecodeSteveSecret decodes one item of the Steve list of cloud credentials.
// A value of data that is not "" fails with ErrValueNotLeftOut itself, whose
// text has no part of the value.
func DecodeSteveSecret(raw []byte) (SteveSecret, error) {
	var s SteveSecret
	if err := json.Unmarshal(raw, &s); err != nil {
		if errors.Is(err, ErrValueNotLeftOut) {
			return SteveSecret{}, ErrValueNotLeftOut
		}
		return SteveSecret{}, err
	}
	return s, nil
}

// KeyNames returns the names of the data keys, sorted.
func (s SteveSecret) KeyNames() []string {
	keys := make([]string, 0, len(s.Data))
	for k := range s.Data {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
