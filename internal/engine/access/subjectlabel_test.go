package access

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// TestSubjectLabelNamesAUserByDisplayNameElseUsername asserts the first line's
// label of a subject: the display name, else the username, then the id in
// parentheses; the id alone when neither is set or the display name (else the
// username) equals the id; the name alone for a subject that is not a Rancher
// user; and "you" for the caller whatever the subject has.
func TestSubjectLabelNamesAUserByDisplayNameElseUsername(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		subject AccessSubject
		want    string
	}{
		{"display name and username", AccessSubject{Kind: KindUser, Name: "u-7q9kc", ID: "u-7q9kc", DisplayName: "John Doe", Username: "jdoe"}, "John Doe (u-7q9kc)"},
		{"display name only", AccessSubject{Kind: KindUser, Name: "u-7q9kc", ID: "u-7q9kc", DisplayName: "John Doe"}, "John Doe (u-7q9kc)"},
		{"username only", AccessSubject{Kind: KindUser, Name: "u-7q9kc", ID: "u-7q9kc", Username: "jdoe"}, "jdoe (u-7q9kc)"},
		{"neither", AccessSubject{Kind: KindUser, Name: "u-7q9kc", ID: "u-7q9kc"}, "u-7q9kc"},
		{"display name equals the id", AccessSubject{Kind: KindUser, Name: "u-7q9kc", ID: "u-7q9kc", DisplayName: "u-7q9kc", Username: "jdoe"}, "u-7q9kc"},
		{"username equals the id", AccessSubject{Kind: KindUser, Name: "u-7q9kc", ID: "u-7q9kc", Username: "u-7q9kc"}, "u-7q9kc"},
		{"a group", AccessSubject{Kind: KindGroup, Name: "github_org://eng"}, "github_org://eng"},
		{"a service account", AccessSubject{Kind: KindServiceAccount, Name: "system:serviceaccount:team-a:ci"}, "system:serviceaccount:team-a:ci"},
		{"a user Rancher does not have", AccessSubject{Kind: KindUser, Name: "oidc-external@corp"}, "oidc-external@corp"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, subjectLine(tc.subject, IdentityImpersonated).WithoutMark())
			assert.Equal(t, "you", subjectLine(tc.subject, IdentityCaller).WithoutMark())
		})
	}
}

// TestSubjectLabelFiltersTheNamesTheServerGives asserts a display name, a
// username and the name of a group, a service account and a user Rancher does
// not have are each printed without a control character, as every server value
// is.
func TestSubjectLabelFiltersTheNamesTheServerGives(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		subject AccessSubject
		want    string
	}{
		{"display name", AccessSubject{Kind: KindUser, Name: "u-7q9kc", ID: "u-7q9kc", DisplayName: "John\x1b[31m Doe", Username: "jdoe"}, "John"},
		{"username", AccessSubject{Kind: KindUser, Name: "u-7q9kc", ID: "u-7q9kc", Username: "jd\x1b[31moe"}, "jd"},
		{"group", AccessSubject{Kind: KindGroup, Name: "github_org://en\x1b[31mg"}, "github_org://en"},
		{"service account", AccessSubject{Kind: KindServiceAccount, Name: "system:serviceaccount:team-a:c\x1b[31mi"}, "system:serviceaccount:team-a:c"},
		{"user Rancher does not have", AccessSubject{Kind: KindUser, Name: "oidc-ext\x1b[31mernal@corp"}, "oidc-ext"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := subjectLabel(tc.subject).WithoutMark()
			assert.NotContains(t, got, "\x1b")
			assert.Contains(t, got, tc.want)
			if tc.subject.Kind == KindUser && tc.subject.ID != "" {
				assert.Contains(t, got, "(u-7q9kc)")
			}
		})
	}
}
