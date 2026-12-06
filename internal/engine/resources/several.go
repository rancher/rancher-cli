package resources

import (
	"errors"
	"fmt"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/runtime"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// stopError carries the failure of a read in NameReads that is not about
// the name being read.
type stopError struct{ err error }

func (e stopError) Error() string { return e.err.Error() }

// stop marks err, the failure of a read that is not about the name being read
// (a refused flag, a --cluster value that names no cluster): NameReads.Add
// stops the command with err, whatever its code.
func stop(err error) error { return stopError{err: err} }

// SameObjectError is the usage error of the get of kind, given two typed
// names that resolve to one object: each name is of one object, and a second
// read of it adds nothing. first and second are the names as typed.
func SameObjectError(kind, first, second string) error {
	command := "get " + kind
	return clierr.New(clierr.CodeValidation,
		fmt.Sprintf("%s: %s and %s name the same %s; give each %s once", command, clierr.ShellQuote(first), clierr.ShellQuote(second), kind, kind)).
		WithHint(clierr.DirectoryFree(command + " --help"))
}

// NameReads decides the outcome of the reads of the names a get was given,
// read one at a time in the order typed. Add takes the result of each read;
// Err gives the command's error once every name is read. A failure other than
// NOT_FOUND stops the command at once, and its error is the only one returned;
// the names after it are not read. When every failure is NOT_FOUND and one
// name is missing, its error is returned as the read returned it. With two or
// more missing, one NOT_FOUND error names them in the order typed (the first
// five, then a count of the rest), and its hint is the command list returns.
// No object is printed with an error.
type NameReads struct {
	plural    string
	list      func() clierr.Command
	total     int
	missing   []string
	firstMiss error
}

// NewNameReads starts the outcome of reading the names of a kind: plural is
// the plural of the kind's name, and list is the command that lists the
// objects, for the hint.
func NewNameReads(plural string, list func() clierr.Command) *NameReads {
	return &NameReads{plural: plural, list: list}
}

// Add records the result of reading name: err is nil when the object was
// read. It returns the error that stops the command, nil to read the next
// name.
func (r *NameReads) Add(name string, err error) error {
	r.total++
	if err == nil {
		return nil
	}
	if stop, ok := errors.AsType[stopError](err); ok {
		return stop.err
	}
	if !clierr.IsNotFound(err) {
		return err
	}
	if r.firstMiss == nil {
		r.firstMiss = err
	}
	r.missing = append(r.missing, name)
	return nil
}

// Err is the command's error once every name is read: nil when none is
// missing.
func (r *NameReads) Err() error {
	switch len(r.missing) {
	case 0:
		return nil
	case 1:
		return r.firstMiss
	}
	quoted := make([]string, len(r.missing))
	for i, n := range r.missing {
		quoted[i] = clierr.ShellQuote(n)
	}
	return clierr.New(clierr.CodeNotFound,
		fmt.Sprintf("%d of the %d %s you named were not found: %s", len(r.missing), r.total, r.plural, runtime.FirstWords(quoted, ", "))).
		WithHintCommand(r.list())
}

// mergeTableAnswers joins the TableAnswers of the reads of several names into
// one TableAnswer, rows in the order given. When every one is a table with the
// same columns, the rows are joined under those columns; otherwise each one
// gives its objects (the metadata a table row carries, or the object read),
// and the result has no table.
func mergeTableAnswers(answers []engine.TableAnswer) engine.TableAnswer {
	if len(answers) == 0 {
		return engine.TableAnswer{}
	}
	if same := sameColumns(answers); same {
		t := *answers[0].Table
		t.Rows = nil
		for _, a := range answers {
			t.Rows = append(t.Rows, a.Table.Rows...)
		}
		return engine.TableAnswer{Table: &t}
	}
	var items []unstructured.Unstructured
	for _, a := range answers {
		if a.Table == nil {
			items = append(items, a.Items...)
			continue
		}
		objs, _ := objectsOfRows(a.Table, false)
		items = append(items, objs...)
	}
	return engine.TableAnswer{Items: items}
}

// sameColumns reports whether every TableAnswer is a table with columns, and
// all have the column names and types of the first.
func sameColumns(answers []engine.TableAnswer) bool {
	var first []metav1.TableColumnDefinition
	for i, a := range answers {
		if a.Table == nil || len(a.Table.ColumnDefinitions) == 0 {
			return false
		}
		if i == 0 {
			first = a.Table.ColumnDefinitions
			continue
		}
		cols := a.Table.ColumnDefinitions
		if len(cols) != len(first) {
			return false
		}
		for j := range cols {
			if cols[j].Name != first[j].Name || cols[j].Type != first[j].Type {
				return false
			}
		}
	}
	return true
}
