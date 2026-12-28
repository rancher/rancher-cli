package cli

import (
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/rancher/rancher-cli/internal/engine/kinds"
	"github.com/rancher/rancher-cli/internal/runtime"
	"github.com/rancher/rancher-cli/internal/runtime/completion"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// completionIDSection is the heading of the REFERENCE.md section whose
// paragraph has the list of the kinds whose ids complete.
const completionIDSection = "### Live completion (opt-in)"

// completionIDListMinimum is how many distinct kind names a Markdown unit of
// that section must have, as code spans, to count as the list.
const completionIDListMinimum = 3

var (
	completionIDCodeSpan = regexp.MustCompile("`([^`]+)`")
	markdownHeadingLine  = regexp.MustCompile("(?m)^#{1,6} ")
	markdownListItemLine = regexp.MustCompile(`^\s*([-*+]|[0-9]+[.)])\s`)
)

// completingIDVerbs are the generated commands whose first argument is the id
// of a kind; the paragraph names them, and a kind has the ones its row does
// not refuse (completingIDKindHasCommand).
var completingIDVerbs = []string{"get", "patch", "delete"}

// kindsBesideCompletionIDList are kinds the list may have next to the kinds
// whose ids complete, with the reason each is not one of them.
var kindsBesideCompletionIDList = map[string]string{
	"cluster": "takes an id or a display name and completes both, which the paragraph before the list says",
}

// completingIDs is what the live completion sources say about the ids of the
// kinds that take an id.
type completingIDs struct {
	// kinds are the names of the kinds whose ids complete, sorted.
	kinds []string
	// needCluster are the names among kinds whose source completes only with
	// the cluster typed (--cluster), sorted.
	needCluster []string
	// labels are the labels of the fields that describe those ids, sorted.
	labels []string
}

// completingIDKindHasCommand reports whether the kind has the generated
// command for verb that takes its id: every kind has get, a kind has patch
// unless its row refuses every patch (NoPatchReason), and has delete when its
// row is Deletable.
func completingIDKindHasCommand(k kinds.Kind, verb string) bool {
	switch verb {
	case "patch":
		return k.NoPatchReason == ""
	case "delete":
		return k.Deletable
	}
	return true
}

// completingIDKinds returns the kinds that take an id (the kinds whose row
// sets Handle) and whose generated get has a live completion source for its
// first argument, with what that source needs and describes. It asks
// claimLiveSource with the tables BuildRoot wires and counts a kind source, a
// source of its own and the generic kinds source.
func completingIDKinds() completingIDs {
	var ids completingIDs
	for _, k := range kinds.All() {
		if k.Handle == nil {
			continue
		}
		command := "get " + k.Name
		req := completion.Request{Command: command}
		_, reqs, owned := claimLiveSource(req, runtime.Descriptor{Name: command}, nil, flagSources, kindSources, positionalKinds)
		if !owned {
			continue
		}
		ids.kinds = append(ids.kinds, k.Name)
		if reqs.Cluster == completion.ClusterResolved {
			ids.needCluster = append(ids.needCluster, k.Name)
		}
		for _, f := range k.Handle.Lookup {
			if !slices.Contains(ids.labels, f.Label) {
				ids.labels = append(ids.labels, f.Label)
			}
		}
	}
	slices.Sort(ids.kinds)
	slices.Sort(ids.needCluster)
	slices.Sort(ids.labels)
	return ids
}

// markdownSection returns the text under heading up to the next heading, and
// false when the heading is absent. Line endings of CRLF read as LF.
func markdownSection(text, heading string) (string, bool) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	_, rest, found := strings.Cut(text, "\n"+heading+"\n")
	if !found {
		return "", false
	}
	if loc := markdownHeadingLine.FindStringIndex(rest); loc != nil {
		rest = rest[:loc[0]]
	}
	return rest, true
}

// markdownTextUnits splits Markdown text into paragraphs, list items and table
// rows, with the lines of a wrapped unit joined by a space.
func markdownTextUnits(text string) []string {
	var units, current []string
	flush := func() {
		if len(current) > 0 {
			units = append(units, strings.Join(current, " "))
			current = nil
		}
	}
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimRight(line, "\r")
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			flush()
		case strings.HasPrefix(trimmed, "|"):
			flush()
			units = append(units, trimmed)
		case markdownListItemLine.MatchString(line):
			flush()
			current = append(current, trimmed)
		default:
			current = append(current, trimmed)
		}
	}
	flush()
	return units
}

// completionIDKindSpans returns the distinct names of the kinds written as code
// spans in text, sorted, except the kinds in kindsBesideCompletionIDList.
func completionIDKindSpans(text string, allKinds map[string]bool) []string {
	var named []string
	for _, m := range completionIDCodeSpan.FindAllStringSubmatch(text, -1) {
		name := m[1]
		if !allKinds[name] || kindsBesideCompletionIDList[name] != "" || slices.Contains(named, name) {
			continue
		}
		named = append(named, name)
	}
	slices.Sort(named)
	return named
}

// completionIDDifferences returns the names in want that are not in named, and
// the names in named that are not in want.
func completionIDDifferences(named, want []string) (missing, extra []string) {
	for _, name := range want {
		if !slices.Contains(named, name) {
			missing = append(missing, name)
		}
	}
	for _, name := range named {
		if !slices.Contains(want, name) {
			extra = append(extra, name)
		}
	}
	return missing, extra
}

// completionIDListProblems checks the text of REFERENCE.md against want, what
// the sources say about the ids of the kinds that take an id. The section
// completionIDSection must have exactly one unit with at least
// completionIDListMinimum kind names as code spans, and the kinds of that
// unit, the code spans that are kind names except those in
// kindsBesideCompletionIDList, must equal want.kinds. In that unit, exactly
// one sentence has the code span of the --cluster flag and its kinds must
// equal want.needCluster (a sentence is needed only when want.needCluster has
// kinds), and exactly one sentence says that an id is offered with a
// description and must have every label of want.labels. The sentence with the
// list must have the code span of each command in completingIDVerbs.
//
// The check has limits. It sees the list only when the unit has the kinds as
// code spans of their Name: a list that spells a kind by its Key
// (managementnode) or in prose is not seen, and a list of fewer than
// completionIDListMinimum kinds is not seen. Another unit of the section with
// that many kind names fails the count; the fix is another wording. A kind
// with a Handle and no live completion source is not in the list this check
// derives, but it is in the list that the guard of every list of the kinds
// that take an id (test/conformance) derives. The two guards then disagree
// about this paragraph, one wanting the kind in it and the other out of it;
// the fix is another wording that both accept, stated in both. The sentences
// are cut at a full stop and a space; a sentence of the paragraph has no such
// pair inside a code span.
func completionIDListProblems(text string, want completingIDs) []string {
	section, ok := markdownSection(text, completionIDSection)
	if !ok {
		return []string{"no section " + completionIDSection}
	}
	allKinds := map[string]bool{}
	for _, k := range kinds.All() {
		allKinds[k.Name] = true
	}
	var problems, listUnits []string
	for _, unit := range markdownTextUnits(section) {
		named := completionIDKindSpans(unit, allKinds)
		if len(named) < completionIDListMinimum {
			continue
		}
		listUnits = append(listUnits, unit)
		missing, extra := completionIDDifferences(named, want.kinds)
		var parts []string
		if len(missing) > 0 {
			parts = append(parts, fmt.Sprintf("lacks %v, whose ids complete", missing))
		}
		if len(extra) > 0 {
			parts = append(parts, fmt.Sprintf("has %v, whose ids no source completes", extra))
		}
		if len(parts) > 0 {
			problems = append(problems, fmt.Sprintf("the list of the kinds whose ids complete %s: %s", strings.Join(parts, " and "), unit))
		}
	}
	if len(listUnits) != 1 {
		return append(problems, fmt.Sprintf("the section %q has %d lists of the kinds whose ids complete, want 1", completionIDSection, len(listUnits)))
	}
	return append(problems, completionIDSentenceProblems(listUnits[0], want, allKinds)...)
}

// completionIDSentenceProblems checks the sentences of the paragraph that has
// the list: the one about --cluster and the one about descriptions.
func completionIDSentenceProblems(paragraph string, want completingIDs, allKinds map[string]bool) []string {
	var listSentences, clusterSentences, describeSentences []string
	for sentence := range strings.SplitSeq(paragraph, ". ") {
		if len(completionIDKindSpans(sentence, allKinds)) >= completionIDListMinimum && !strings.Contains(sentence, "`--cluster`") {
			listSentences = append(listSentences, sentence)
		}
		if strings.Contains(sentence, "`--cluster`") {
			clusterSentences = append(clusterSentences, sentence)
		}
		if strings.Contains(sentence, "offered with a description") {
			describeSentences = append(describeSentences, sentence)
		}
	}
	var problems []string
	if len(listSentences) != 1 {
		problems = append(problems, fmt.Sprintf("the paragraph has %d sentences with the list, want 1: %s", len(listSentences), paragraph))
	} else {
		var lacks []string
		for _, verb := range completingIDVerbs {
			if !strings.Contains(listSentences[0], "`"+verb+"`") {
				lacks = append(lacks, verb)
			}
		}
		if len(lacks) > 0 {
			problems = append(problems, fmt.Sprintf("the sentence with the list lacks %v, the commands whose ids complete: %s", lacks, listSentences[0]))
		}
	}
	switch {
	case len(clusterSentences) > 1:
		problems = append(problems, fmt.Sprintf("the paragraph has %d sentences about --cluster, want 1: %s", len(clusterSentences), paragraph))
	case len(clusterSentences) == 0 && len(want.needCluster) > 0:
		problems = append(problems, fmt.Sprintf("no sentence says that the ids of %v need --cluster typed: %s", want.needCluster, paragraph))
	case len(clusterSentences) == 1:
		missing, extra := completionIDDifferences(completionIDKindSpans(clusterSentences[0], allKinds), want.needCluster)
		if len(missing) > 0 {
			problems = append(problems, fmt.Sprintf("the sentence about --cluster lacks %v, whose ids need --cluster typed: %s", missing, clusterSentences[0]))
		}
		if len(extra) > 0 {
			problems = append(problems, fmt.Sprintf("the sentence about --cluster has %v, whose ids need no --cluster: %s", extra, clusterSentences[0]))
		}
	}
	if len(describeSentences) != 1 {
		return append(problems, fmt.Sprintf("the paragraph has %d sentences that say an id is offered with a description, want 1: %s", len(describeSentences), paragraph))
	}
	var lacks []string
	for _, label := range want.labels {
		if !strings.Contains(describeSentences[0], label) {
			lacks = append(lacks, label)
		}
	}
	if len(lacks) > 0 {
		problems = append(problems, fmt.Sprintf("the sentence about descriptions lacks %v, the fields that describe ids: %s", lacks, describeSentences[0]))
	}
	return problems
}

// TestDocListOfCompletingIDKindsMatchesTheSources asserts that the paragraph
// of REFERENCE.md's live completion section that has the list of the kinds
// whose ids complete matches the sources: the list has exactly the kinds that
// take an id and have a live completion source for the argument of their
// generated get, the sentence about --cluster has exactly the kinds whose
// source needs the cluster typed, and the sentence about descriptions has
// every field that describes an id.
func TestDocListOfCompletingIDKindsMatchesTheSources(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(docPath(t, "REFERENCE.md"))
	require.NoError(t, err)
	want := completingIDKinds()
	require.GreaterOrEqual(t, len(want.kinds), completionIDListMinimum)
	require.NotEmpty(t, want.needCluster)
	require.NotEmpty(t, want.labels)
	assert.Empty(t, completionIDListProblems(string(raw), want))
}

// TestEveryCommandOfACompletingIDKindCompletesItsIDs asserts that, for each
// kind whose ids complete, every command of completingIDVerbs that the kind
// has takes its id from a live completion source that needs the cluster typed
// exactly when the source of get does, so the paragraph's statement about the
// commands and about --cluster holds for each of them. Each command is checked
// for at least one kind.
func TestEveryCommandOfACompletingIDKindCompletesItsIDs(t *testing.T) {
	t.Parallel()
	want := completingIDKinds()
	checked := map[string]int{}
	for _, k := range kinds.All() {
		if !slices.Contains(want.kinds, k.Name) {
			continue
		}
		needsCluster := slices.Contains(want.needCluster, k.Name)
		for _, verb := range completingIDVerbs {
			if !completingIDKindHasCommand(k, verb) {
				continue
			}
			command := verb + " " + k.Name
			_, reqs, owned := claimLiveSource(completion.Request{Command: command}, runtime.Descriptor{Name: command}, nil, flagSources, kindSources, positionalKinds)
			assert.True(t, owned, "%s has no live completion source for its id", command)
			assert.Equal(t, needsCluster, reqs.Cluster == completion.ClusterResolved, "%s needs --cluster typed as get does", command)
			checked[verb]++
		}
	}
	for _, verb := range completingIDVerbs {
		assert.Positive(t, checked[verb], "no kind has the command %s", verb)
	}
}

// TestCompletingIDsAreDescribedAsTheParagraphSays asserts, through the real
// TAB callback, that the source of each kind whose ids complete offers an id
// with a description made of the fields the kind's row lists (a user: the
// username and the display name; a management node: the node name; the
// others: the display name), which is what the paragraph says. NOT parallel:
// the completion fixture mutates env globals and the stored config.
func TestCompletingIDsAreDescribedAsTheParagraphSays(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Chdir(t.TempDir())
	s := newPathCountingServer(t, map[string]string{
		steveProjectsPath: projectsBody,
		mgmtUsersPath:     usersBody,
		nodeDriversPath:   items(`{"metadata":{"name":"digitalocean"},"spec":{"displayName":"DigitalOcean"}}`),
		roleTemplatesPath: steveItems(`{"metadata":{"name":"project-owner"},"displayName":"Project Owner"}`),
		globalRolesPath:   items(`{"metadata":{"name":"admin"},"displayName":"Administrator"}`),
		"/k8s/clusters/local/apis/management.cattle.io/v3/authconfigs": items(`{"metadata":{"name":"okta"},"displayName":"Okta"}`),
		nodeNodesPath: steveNodesBody,
	}, steveClustersPages)
	rows := map[string]struct {
		words  []string
		labels []string
		want   string
	}{
		"user":            {[]string{"get", "user"}, []string{"display name", "username"}, "u-alice:alice (Alice Smith)"},
		"project":         {[]string{"get", "project", "--cluster", "c-aaa11"}, []string{"display name"}, "p-1:Default"},
		"roletemplate":    {[]string{"get", "roletemplate"}, []string{"display name"}, "project-owner:Project Owner"},
		"globalrole":      {[]string{"get", "globalrole"}, []string{"display name"}, "admin:Administrator"},
		"nodedriver":      {[]string{"get", "nodedriver"}, []string{"display name"}, "digitalocean:DigitalOcean"},
		"authconfig":      {[]string{"get", "authconfig"}, []string{"display name"}, "okta:Okta"},
		"management-node": {[]string{"get", "management-node", "--cluster", "c-aaa11"}, []string{"node name"}, "m-active:active-node"},
	}
	besideRows := map[string]struct {
		words []string
		want  string
	}{
		"cluster": {[]string{"get", "cluster"}, "c-aaa11:prod"},
	}
	want := completingIDKinds()
	assert.ElementsMatch(t, want.kinds, slices.Collect(maps.Keys(rows)), "a row for each kind whose ids complete")
	assert.ElementsMatch(t, slices.Collect(maps.Keys(kindsBesideCompletionIDList)), slices.Collect(maps.Keys(besideRows)), "a row for each kind the paragraph describes beside the list")
	for name, row := range besideRows {
		t.Run(name, func(t *testing.T) {
			completionFixture(t, s.srv.URL, true)
			assert.Contains(t, runCompletion(t, row.words, ""), row.want)
		})
	}
	for _, k := range kinds.All() {
		row, ok := rows[k.Name]
		if !ok || k.Handle == nil {
			continue
		}
		t.Run(k.Name, func(t *testing.T) {
			var labels []string
			for _, f := range k.Handle.Lookup {
				labels = append(labels, f.Label)
			}
			assert.ElementsMatch(t, row.labels, labels, "the fields of the row that describe an id")
			completionFixture(t, s.srv.URL, true)
			assert.Contains(t, runCompletion(t, row.words, ""), row.want)
		})
	}
}

// TestCompletionIDListCheckFailsOnADifferentList asserts the check on fixed
// input: a paragraph with every kind, the right kinds in the --cluster
// sentence and every label in the sentence about descriptions passes; a
// list with a kind cut fails; a list with a kind no source completes fails; a
// --cluster sentence with a kind cut, with a kind added or missing fails; a
// sentence with the list that lacks a command fails; a
// sentence about descriptions without a field fails; a second list fails; a
// missing list fails; a missing section fails; a list cut below
// completionIDListMinimum kinds is found missing; a kind in
// kindsBesideCompletionIDList beside the list passes; and CRLF line endings
// read the same as LF.
func TestCompletionIDListCheckFailsOnADifferentList(t *testing.T) {
	t.Parallel()
	want := completingIDs{
		kinds:       []string{"authconfig", "globalrole", "management-node", "nodedriver", "project", "roletemplate", "user"},
		needCluster: []string{"management-node", "project"},
		labels:      []string{"display name", "node name", "username"},
	}
	list := "Ids complete as the argument of `get`, `patch` and `delete`: `user`, `project`, `roletemplate`, `globalrole`, `nodedriver`, `authconfig` and\n`management-node`. `project` and `management-node` ids need `--cluster` typed. An id is offered with a description when the object has a display name, a username or a node name.\n"
	section := func(body string) string {
		return "text\n\n" + completionIDSection + "\n\n" + body + "\n## Next\n\n" + list
	}
	assert.Empty(t, completionIDListProblems(section(list), want))
	assert.Empty(t, completionIDListProblems(section(list+"\n`cluster` ids complete too.\n"), want))
	assert.Empty(t, completionIDListProblems(section(strings.Replace(list, "complete:", "complete (`cluster` too):", 1)), want))

	cut := strings.Replace(list, "`authconfig` and\n", "", 1)
	cutProblems := completionIDListProblems(section(cut), want)
	require.Len(t, cutProblems, 1, "one kind cut from the list")
	assert.Contains(t, cutProblems[0], "lacks [authconfig]")
	assert.NotContains(t, cutProblems[0], "has [")

	extra := strings.Replace(list, "`user`,", "`user`, `secret`,", 1)
	extraProblems := completionIDListProblems(section(extra), want)
	require.Len(t, extraProblems, 1, "a kind no source completes in the list")
	assert.Contains(t, extraProblems[0], "has [secret]")
	assert.NotContains(t, extraProblems[0], "lacks")

	clusterCut := strings.Replace(list, "`project` and `management-node` ids need", "`project` ids need", 1)
	clusterCutProblems := completionIDListProblems(section(clusterCut), want)
	require.Len(t, clusterCutProblems, 1, "a kind cut from the --cluster sentence")
	assert.Contains(t, clusterCutProblems[0], "the sentence about --cluster lacks [management-node]")

	clusterAdded := strings.Replace(list, "`project` and `management-node` ids need", "`user`, `project` and `management-node` ids need", 1)
	clusterAddedProblems := completionIDListProblems(section(clusterAdded), want)
	require.Len(t, clusterAddedProblems, 1, "a kind added to the --cluster sentence")
	assert.Contains(t, clusterAddedProblems[0], "the sentence about --cluster has [user]")

	noCluster := strings.Replace(list, " `project` and `management-node` ids need `--cluster` typed.", "", 1)
	noClusterProblems := completionIDListProblems(section(noCluster), want)
	require.Len(t, noClusterProblems, 1, "no --cluster sentence")
	assert.Contains(t, noClusterProblems[0], "no sentence says that the ids of [management-node project] need --cluster typed")
	assert.Empty(t, completionIDListProblems(section(noCluster), completingIDs{kinds: want.kinds, labels: want.labels}), "no kind needs --cluster and no sentence says so")
	assert.Len(t, completionIDListProblems(section(list), completingIDs{kinds: want.kinds, labels: want.labels}), 1, "a --cluster sentence when no kind needs --cluster")

	noDelete := strings.Replace(list, "`get`, `patch` and `delete`", "`get` and `patch`", 1)
	noDeleteProblems := completionIDListProblems(section(noDelete), want)
	require.Len(t, noDeleteProblems, 1, "a command left out of the sentence with the list")
	assert.Contains(t, noDeleteProblems[0], "the sentence with the list lacks [delete]")

	noNodeName := strings.Replace(list, " or a node name", "", 1)
	noNodeNameProblems := completionIDListProblems(section(noNodeName), want)
	require.Len(t, noNodeNameProblems, 1, "a field of the descriptions left out")
	assert.Contains(t, noNodeNameProblems[0], "the sentence about descriptions lacks [node name]")

	assert.Empty(t, completionIDListProblems(strings.ReplaceAll(section(list), "\n", "\r\n"), want), "CRLF line endings read the same")
	assert.Len(t, completionIDListProblems(section(list+"\n"+list), want), 1, "a second list")
	assert.Len(t, completionIDListProblems(section("no list here\n"), want), 1, "the list is gone")
	assert.Len(t, completionIDListProblems("no section here\n", want), 1, "the section is gone")

	below := "The ids complete: `user` and `project`.\n"
	assert.Len(t, completionIDListProblems(section(below), want), 1, "a list cut below the minimum is found missing")
}
