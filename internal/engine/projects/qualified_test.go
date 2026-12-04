package projects

import (
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// TestParseQualifiedID asserts the parser reads the form QualifiedID writes
// and refuses a value with an empty part or a project part that cannot be a
// project id.
func TestParseQualifiedID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		value, cluster, project string
		ok                      bool
	}{
		{"c-m-9lznkcst:base-ops", "c-m-9lznkcst", "base-ops", true},
		{"local:p-abcde", "local", "p-abcde", true},
		{"c-1:p-1", "c-1", "p-1", true},
		{"", "", "", false},
		{"p-1", "", "", false},
		{":", "", "", false},
		{":p-1", "", "", false},
		{"c-1:", "", "", false},
		{"c-1/p-1", "", "", false},
	} {
		c, p, ok := ParseQualifiedID(tc.value)
		assert.Equal(t, tc.ok, ok, "%q", tc.value)
		assert.Equal(t, tc.cluster, c, "%q", tc.value)
		assert.Equal(t, tc.project, p, "%q", tc.value)
	}

	parts := []string{"", "c", "p"}
	for _, a := range parts {
		for _, b := range parts {
			for _, c := range parts {
				value := a + ":" + b + ":" + c
				_, _, ok := ParseQualifiedID(value)
				assert.False(t, ok, "%q", value)
			}
		}
	}
}

// TestQualifiedIDRoundTrip asserts every place that writes the form writes
// what ParseQualifiedID reads: QualifiedID itself and the annotation
// SetMembership sets, which ProjectOf reads.
func TestQualifiedIDRoundTrip(t *testing.T) {
	t.Parallel()
	for _, tc := range [][2]string{{"c-m-9lznkcst", "base-ops"}, {"local", "p-abcde"}, {"c-1", "p-1"}} {
		c, p, ok := ParseQualifiedID(QualifiedID(tc[0], tc[1]))
		require.True(t, ok, "%v", tc)
		assert.Equal(t, tc[0], c)
		assert.Equal(t, tc[1], p)

		ns := &unstructured.Unstructured{Object: map[string]any{}}
		SetMembership(ns, tc[0], tc[1])
		assert.Equal(t, QualifiedID(tc[0], tc[1]), ns.GetAnnotations()[projectKey])
		c, p, ok = ProjectOf(ns)
		require.True(t, ok, "%v", tc)
		assert.Equal(t, tc[0], c)
		assert.Equal(t, tc[1], p)
	}
}

// TestOtherClusterError asserts only a typed value of the form with another
// cluster's id is an error.
func TestOtherClusterError(t *testing.T) {
	t.Parallel()
	assert.Nil(t, OtherClusterError("c-1:p-1", "c-1"))
	assert.Nil(t, OtherClusterError("p-1", "c-1"))
	assert.Nil(t, OtherClusterError("c-2:", "c-1"))
	err := OtherClusterError("c-2:p-1", "c-1")
	require.NotNil(t, err)
	assert.Equal(t, clierr.CodeValidation, err.Code)
	assert.Equal(t, "the project 'c-2:p-1' names cluster 'c-2', but --cluster names cluster 'c-1'; give the same cluster id in the project and in --cluster, or give only the project id", err.Message)
}

// TestReadStoredProjectName asserts the reader of a stored projectName gives
// the same cluster, project and found result for each value of a table of
// empty and non-empty parts.
func TestReadStoredProjectName(t *testing.T) {
	t.Parallel()
	parts := []string{"", "c", "p"}
	var values []string
	for _, a := range parts {
		values = append(values, a)
		for _, b := range parts {
			values = append(values, a+":"+b)
			for _, c := range parts {
				values = append(values, a+":"+b+":"+c)
			}
		}
	}
	for _, v := range values {
		cluster, project, found := ReadStoredProjectName(v)
		wantCluster, wantProject, wantFound := strings.Cut(v, ":")
		assert.Equal(t, wantCluster, cluster, "%q", v)
		assert.Equal(t, wantProject, project, "%q", v)
		assert.Equal(t, wantFound, found, "%q", v)
		assert.Equal(t, wantFound && wantCluster == "c", StoredInCluster(v, "c"), "%q", v)
	}
}
