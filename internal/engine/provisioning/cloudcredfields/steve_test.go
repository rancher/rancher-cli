package cloudcredfields

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDecodeSteveSecretAcceptsOnlyEmptyValues asserts that a credential whose
// values of data are all "" decodes with its metadata, its two annotations and
// its key names, sorted, and that every other value of a key fails with
// ErrValueNotLeftOut, whose text has no part of the value.
func TestDecodeSteveSecretAcceptsOnlyEmptyValues(t *testing.T) {
	t.Parallel()
	raw := `{"id":"cattle-global-data/cc-abcde","type":"secret","metadata":{"name":"cc-abcde","namespace":"cattle-global-data","uid":"u-1","resourceVersion":"7","creationTimestamp":"2024-01-01T00:00:00Z","annotations":{"field.cattle.io/name":"prod","field.cattle.io/description":"old"}},"data":{"zkey":"","amazonec2credentialConfig-accessKey":""}}`
	s, err := DecodeSteveSecret([]byte(raw))
	require.NoError(t, err)
	assert.Equal(t, SteveSecretMetadata{Name: "cc-abcde", Namespace: "cattle-global-data", UID: "u-1", ResourceVersion: "7",
		CreationTimestamp: "2024-01-01T00:00:00Z", Annotations: SteveSecretAnnotations{DisplayName: "prod", Description: "old"}}, s.Metadata)
	assert.Equal(t, []string{"amazonec2credentialConfig-accessKey", "zkey"}, s.KeyNames())

	for name, value := range map[string]string{
		"a string":  `"eA=="`,
		"a space":   `" "`,
		"a number":  `12345`,
		"a bool":    `true`,
		"an object": `{"k":"fake-cc-value-0001"}`,
		"an array":  `["fake-cc-value-0001"]`,
		"null":      `null`,
		"an escape": `"\u0041"`,
		"a canary":  `"fake-cc-value-0001"`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body := `{"metadata":{"name":"cc-abcde"},"data":{"a":"","b":` + value + `}}`
			_, err := DecodeSteveSecret([]byte(body))
			require.ErrorIs(t, err, ErrValueNotLeftOut)
			for _, part := range []string{"eA==", "12345", "fake-cc-value-0001", "u0041"} {
				assert.NotContains(t, err.Error(), part)
			}
		})
	}
}

// TestDecodeSteveSecretShapesOfData asserts that "data" that is null or absent
// is a credential with no keys and no error, and that "data" as a number or a
// string is an error that is not ErrValueNotLeftOut.
func TestDecodeSteveSecretShapesOfData(t *testing.T) {
	t.Parallel()
	for _, body := range []string{`{"metadata":{"name":"cc-abcde"},"data":null}`, `{"metadata":{"name":"cc-abcde"}}`} {
		s, err := DecodeSteveSecret([]byte(body))
		require.NoError(t, err, body)
		assert.Empty(t, s.KeyNames(), body)
	}
	for _, body := range []string{`{"metadata":{"name":"cc-abcde"},"data":12345}`, `{"metadata":{"name":"cc-abcde"},"data":"eA=="}`} {
		_, err := DecodeSteveSecret([]byte(body))
		require.Error(t, err, body)
		assert.NotErrorIs(t, err, ErrValueNotLeftOut, body)
	}
}

// TestDecodeSteveSecretKeepsNoOtherAnnotation asserts that the decoded
// credential has the display name and the description only: an annotation of
// another key is not kept.
func TestDecodeSteveSecretKeepsNoOtherAnnotation(t *testing.T) {
	t.Parallel()
	raw := `{"metadata":{"name":"cc-abcde","annotations":{"field.cattle.io/name":"prod","e2e/keep":"fake-cc-annotation-0001"}},"data":{"a":""}}`
	s, err := DecodeSteveSecret([]byte(raw))
	require.NoError(t, err)
	assert.Equal(t, SteveSecretAnnotations{DisplayName: "prod"}, s.Metadata.Annotations)
	again, err := json.Marshal(s)
	require.NoError(t, err)
	assert.NotContains(t, string(again), "fake-cc-annotation-0001")
}
