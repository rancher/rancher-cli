package kubeobjectformat

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
)

func windowsFormat(pod corev1.Pod) { fmt.Println(pod) }
