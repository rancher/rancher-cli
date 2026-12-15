package resources

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"github.com/rancher/rancher-cli/internal/engine/kinds"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// inEachNamespace returns the namespaces to list one by one, in the order of
// their names, and true when a list of this row across all namespaces under
// --project failed with err and each namespace of the project can be listed
// instead: the row has a plain namespace, the list was not limited to a
// namespace (ns is empty), scope is the project's, and the Kubernetes API
// refused the list (RefusedByKubernetes). A project with no namespaces gives
// no names. The Kubernetes API can return the list of one namespace to a caller
// whose list across all namespaces it refuses.
func (c getCmd) inEachNamespace(scope *ProjectScope, ns string, err error) ([]string, bool) {
	if scope == nil || scope.Members == nil || ns != "" || c.k.Policy != kinds.NSPlain || !engine.RefusedByKubernetes(err) {
		return nil, false
	}
	return slices.Sorted(maps.Keys(scope.Members)), true
}

// listInEachNamespace lists gvr with selector in each of namespaces, at most
// engine.NamespaceListLimit at a time, and joins the items in the order of
// namespaces. When a list fails, the error is that of the first such namespace.
func listInEachNamespace(ctx context.Context, client engine.ClusterClient, gvr schema.GroupVersionResource, namespaces []string, selector string) ([]unstructured.Unstructured, error) {
	lists, err := engine.InEachNamespace(ctx, namespaces, engine.NewNamespaceListLimiter(), func(ctx context.Context, ns string) (*unstructured.UnstructuredList, error) {
		return client.List(ctx, gvr, ns, selector)
	})
	if err != nil {
		return nil, err
	}
	var items []unstructured.Unstructured
	for _, list := range lists {
		items = append(items, list.Items...)
	}
	return items, nil
}

// tableInEachNamespace is listInEachNamespace for the table of gvr, joined by
// joinTableAnswers.
func tableInEachNamespace(ctx context.Context, tables engine.TableReader, gvr schema.GroupVersionResource, namespaces []string, selector string) (engine.TableAnswer, error) {
	reads, err := engine.InEachNamespace(ctx, namespaces, engine.NewNamespaceListLimiter(), func(ctx context.Context, ns string) (engine.TableAnswer, error) {
		return tables.ListTable(ctx, gvr, ns, selector)
	})
	if err != nil {
		return engine.TableAnswer{}, err
	}
	return joinTableAnswers(namespaces, reads)
}

// joinTableAnswers joins the table reads of namespaces, one TableAnswer for each
// namespace in the same order, into one TableAnswer: the rows in that order
// under the columns every one has. Table reads with different column
// definitions, or some with a table and some without, are an error: the
// server's printers give one set of columns for a kind.
func joinTableAnswers(namespaces []string, reads []engine.TableAnswer) (engine.TableAnswer, error) {
	var out engine.TableAnswer
	for i, a := range reads {
		switch {
		case i == 0 && a.Table != nil:
			t := *a.Table
			t.ListMeta = metav1.ListMeta{}
			t.Rows = nil
			out.Table = &t
		case i > 0 && (a.Table == nil) != (out.Table == nil):
			withTable, without := namespaces[i], namespaces[0]
			if out.Table != nil {
				withTable, without = namespaces[0], namespaces[i]
			}
			return engine.TableAnswer{}, clierr.New(clierr.CodeGeneric, fmt.Sprintf(
				"unexpected response from the Kubernetes API: the response for namespace %q is a table and the response for namespace %q is not",
				withTable, without))
		case i > 0 && a.Table != nil && !slices.Equal(a.Table.ColumnDefinitions, out.Table.ColumnDefinitions):
			return engine.TableAnswer{}, clierr.New(clierr.CodeGeneric, fmt.Sprintf(
				"unexpected response from the Kubernetes API: the table for namespace %q has different columns from the table for namespace %q",
				namespaces[i], namespaces[0]))
		}
		if a.Table != nil {
			out.Table.Rows = append(out.Table.Rows, a.Table.Rows...)
		} else {
			out.Items = append(out.Items, a.Items...)
		}
	}
	return out, nil
}
