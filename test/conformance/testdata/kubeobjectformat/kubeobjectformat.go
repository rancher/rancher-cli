package kubeobjectformat

import (
	"fmt"
	"io"
	"log"
	"log/slog"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

type withTime struct{ At *metav1.Time }

type withMicroTime struct{ At *metav1.MicroTime }

type stamp struct{ time.Time }

type withStamp struct{ At *stamp }

type withDirect struct{ At *time.Time }

type withUnexported struct{ at *metav1.Time }

type inner struct{ At *metav1.Time }

type withEmbeddedUnexported struct{ inner }

type withEmbeddedUnexportedPointer struct{ *inner }

type withUnexportedStruct struct{ in inner }

type node struct {
	Next *node
	At   *metav1.Time
}

type ring struct {
	Next *ring
	Name string
}

type first struct{ Second *second }

type second struct {
	First *first
	At    *metav1.Time
}

type withObjectMeta struct{ metav1.ObjectMeta }

func metaTime(v withTime) string { return fmt.Sprintf("%v", v) }

func microTime(v withMicroTime) string { return fmt.Sprintf("%v", v) }

func typedObject(pod corev1.Pod, ptr *corev1.Pod) []string {
	return []string{
		fmt.Sprintf("%v", pod), fmt.Sprintf("%+v", pod), fmt.Sprintf("%s", pod), fmt.Sprintf("%q", pod),
		fmt.Sprintf("%v", ptr), fmt.Sprintf("%+v", ptr), fmt.Sprintf("%s", ptr), fmt.Sprintf("%q", ptr),
	}
}

func printFamily(pod corev1.Pod, w io.Writer) {
	fmt.Print(pod)
	fmt.Println(pod)
	_ = fmt.Sprint(pod)
	_, _ = fmt.Fprint(w, pod)
	_ = fmt.Errorf("%v", pod)
	_ = fmt.Appendf(nil, "%v", pod)
	log.Printf("%v", pod)
	slog.Info("pod", "pod", pod)
}

func scanFamily() {
	var pod corev1.Pod
	_, _ = fmt.Sscan("x", &pod)
}

func spread(format string, args ...any) error { return fmt.Errorf(format, args...) }

func wrapper(pod corev1.Pod) error { return spread("%v", pod) }

func takesAny(v any) { _ = v }

func anyParam(pod corev1.Pod) { takesAny(pod) }

func typeVerb(pod corev1.Pod, obj runtime.Object) []error {
	return []error{
		fmt.Errorf("%T %p", pod, &pod),
		fmt.Errorf("%T %p", obj, obj),
		fmt.Errorf("%[2]T %[1]v", pod, obj),
		fmt.Errorf("100%% %T", pod),
		fmt.Errorf("%*d %T", 3, 4, pod),
		fmt.Errorf("%*d %v", 3, 4, pod),
		fmt.Errorf("%d", 1, pod),
	}
}

func nonConstant(format string, pod corev1.Pod) error { return fmt.Errorf(format, pod) }

func conversion(pod corev1.Pod, xs []any) []any {
	v := any(pod)
	return append(xs, pod, v)
}

func convertedPrinted(pod corev1.Pod) { fmt.Println(any(pod)) }

func storedFirst(pod corev1.Pod) {
	var v any = pod
	fmt.Println(v)
}

func objectInterface(obj runtime.Object, meta metav1.Object) []error {
	return []error{fmt.Errorf("%v", obj), fmt.Errorf("%v", meta)}
}

func unstructuredObject(u *unstructured.Unstructured, m map[string]any) {
	fmt.Println(u, m)
}

func names(obj metav1.Object, gvk schema.GroupVersionKind) string {
	return fmt.Sprintf("%s/%s %s", obj.GetNamespace(), obj.GetName(), gvk.String())
}

func promoted(v withStamp) string { return fmt.Sprint(v) }

func directValue(v withDirect) string { return fmt.Sprint(v) }

func unexported(v withUnexported) string { return fmt.Sprint(v) }

func embeddedUnexported(v withEmbeddedUnexported) string { return fmt.Sprint(v) }

func embeddedUnexportedPointer(v withEmbeddedUnexportedPointer) string { return fmt.Sprint(v) }

func unexportedStruct(v withUnexportedStruct) string { return fmt.Sprint(v) }

func recursiveHazard(v node) string { return fmt.Sprint(v) }

func recursiveClean(v ring) string { return fmt.Sprint(v) }

func recursiveTwice(v ring) []string { return []string{fmt.Sprint(v), fmt.Sprint(v)} }

// openCycle is declared before mutualRecursion on purpose: the scan shares one
// memo and reads the functions in source order, so a wrong result inside an
// open cycle (second reaches first, which reaches second again) shows only in
// the later mutualRecursion.
func openCycle(v second) string { return fmt.Sprint(v) }

func mutualRecursion(v first) string { return fmt.Sprint(v) }

func containers(a []corev1.Pod, b map[string]*corev1.Pod, c [2]corev1.Pod) []string {
	return []string{fmt.Sprint(a), fmt.Sprint(b), fmt.Sprint(c)}
}

func embedded(v withObjectMeta) string { return fmt.Sprint(v) }

func kubeconfigExtensions(c clientcmdapi.Cluster) error { return fmt.Errorf("%v", c) }

func allowedCall(pod corev1.Pod) { takesAny(pod) }

func notAllowedCall(pod corev1.Pod) { takesAny(pod) }

func allowedPrint(a, b clientcmdapi.Cluster) error { return fmt.Errorf("%v %v", a, b) }
