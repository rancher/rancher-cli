package conformance

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// productNameRows are the Kubernetes distributions whose names Rancher
// writes with capitals, each with the spelling to use.
var productNameRows = []wordingRow{
	{[]string{"k3s"}, "K3s"},
	{[]string{"rke2"}, "RKE2"},
}

// productNamePhrases are the uses in lower case that are not the name of the
// product: the program of that name, with its subcommand.
var productNamePhrases = []wordingPhrase{
	{"k3s", "k3s certificate rotate", "the command that Rancher runs on the node"},
	{"rke2", "rke2 certificate rotate", "the command that Rancher runs on the node"},
}

// TestProductNamesAreSpelledAsRancherSpellsThem asserts that every message,
// help text and user document that TestRejectedWordingStaysOut reads spells
// RKE2 and K3s with those capitals. A field value, an image name and a
// command are written in code spans in the documents, which are not read; in
// a Go string, a use in lower case needs a row in productNamePhrases. A name
// that a message takes from a variable is not seen: clusterops.DistroName
// gives the spelling for it, and the tests of the message assert it. A name
// joined to another word by a hyphen (rke2-server) is not seen either.
func TestProductNamesAreSpelledAsRancherSpellsThem(t *testing.T) {
	for _, failure := range checkProductNames(productNameRows, productNamePhrases, wordingUnits(t)) {
		assert.Fail(t, failure)
	}
}

// checkProductNames returns every whole-word use of a row's name that is not
// the row's spelling and is not inside an allowed phrase, and every phrase
// that matches nothing.
func checkProductNames(rows []wordingRow, phrases []wordingPhrase, units []wordingUnit) []string {
	matchers := newWordingMatchers(rows)
	used := make([]bool, len(phrases))
	var failures []string
	for _, u := range units {
		for _, m := range matchers {
			for _, span := range m.find(u.text) {
				text := u.text[span[0]:span[1]]
				if text == m.instead || wordingInPhrase(m.term, u.text, span, phrases, used) {
					continue
				}
				failures = append(failures, u.path+":"+strconv.Itoa(u.lineOf(span[0]))+`: "`+text+`" - use "`+m.instead+`"`+wordingSection(u.section))
			}
		}
	}
	for i, p := range phrases {
		if !used[i] {
			failures = append(failures, "allowlist entry "+p.term+" "+p.phrase+" matches nothing; remove this entry")
		}
	}
	return failures
}

// TestProductNameProbes asserts what checkProductNames refuses and what it
// leaves alone.
func TestProductNameProbes(t *testing.T) {
	t.Parallel()
	for _, p := range []struct {
		rule, doc string
		phrases   []wordingPhrase
		want      []string
	}{
		{rule: "both names in lower case are hits", doc: "versions (rke2/k3s)\n", want: []string{
			`doc.md:1: "k3s" - use "K3s"`,
			`doc.md:1: "rke2" - use "RKE2"`,
		}},
		{rule: "another wrong spelling is a hit", doc: "a K3S node\n", want: []string{`doc.md:1: "K3S" - use "K3s"`}},
		{rule: "Rancher's spelling passes", doc: "an RKE2 or K3s cluster\n"},
		{rule: "a code span, a version and a longer name pass", doc: "`rancher/k3s` v1.31.4+rke2r1 rke2-server k3s_x\n"},
		{rule: "an allowed phrase passes, another use beside it does not",
			doc: "runs k3s certificate rotate on k3s\n", phrases: productNamePhrases[:1],
			want: []string{`doc.md:1: "k3s" - use "K3s"`}},
		{rule: "a phrase that matches nothing fails", doc: "K3s\n", phrases: productNamePhrases[:1],
			want: []string{"allowlist entry k3s k3s certificate rotate matches nothing; remove this entry"}},
	} {
		t.Run(p.rule, func(t *testing.T) {
			t.Parallel()
			units, err := readWordingDoc("doc.md", p.doc)
			require.NoError(t, err)
			assert.Equal(t, p.want, checkProductNames(productNameRows, p.phrases, units))
		})
	}
}
