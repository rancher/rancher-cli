package k3k

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/engine"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// pollInterval is the spacing of the wait's requests. A package variable so
// tests can shrink it.
var pollInterval = 5 * time.Second

// validationFailed is the reason of a Ready condition that is False because
// the controller refused the spec: a k3k Cluster named system, or a mode that
// the namespace's policy does not allow. The controller does not retry until the
// spec changes.
const validationFailed = "ValidationFailed"

// readyCondition returns the status, reason and message of the Ready
// condition, the only condition type that the k3k controller writes.
func readyCondition(obj *unstructured.Unstructured) (status, reason, message string, ok bool) {
	engine.EachCondition(obj.Object, func(typ, s, r, m string) bool {
		if typ != "Ready" {
			return true
		}
		status, reason, message, ok = s, r, m, true
		return false
	})
	return status, reason, message, ok
}

// waitReady waits until the k3k Cluster's Ready condition is True. It ends
// at once with an error when Ready is False with reason ValidationFailed,
// with the condition's message, and with a retryable error that gives the last
// state at the timeout. Every error says the k3k Cluster was created and
// gives the command that reads it.
func waitReady(ctx context.Context, client engine.ClusterClient, namespace, name, cluster string, w wait) error {
	k := clusterKind()
	read := clierr.NewCommand("get").Word(k.Word()).Arg(name).FlagValue("--cluster", cluster).FlagValue("--namespace", namespace)
	committed := clierr.CommittedContextDetails{Committed: true, ResourceKind: k.Name, ResourceName: namespace + "/" + name, Recovery: read.Field()}
	err := engine.WaitObject(ctx, client, engine.WaitParams{
		GVR:         k.GVR,
		Namespace:   namespace,
		Name:        name,
		Timeout:     w.timeout,
		Interval:    pollInterval,
		SpacingFrom: engine.SpacingFromReturn,
		Observe: func(_ context.Context, obj *unstructured.Unstructured, _ engine.WaitSource) (engine.WaitOutcome, error) {
			status, reason, message, ok := readyCondition(obj)
			switch {
			case ok && status == "True":
				return engine.WaitDone, nil
			case ok && status == "False" && reason == validationFailed:
				return engine.WaitContinue, clierr.New(clierr.CodeGeneric,
					fmt.Sprintf("the k3k controller refused k3k Cluster %s/%s: %s", namespace, name, message)).
					WithRetryable(false).WithHintCommand(read).WithDetails(committed)
			}
			return engine.WaitContinue, nil
		},
		RecordErr: func(ctx context.Context, err error) bool {
			_, hasStatus := clierr.HTTPStatus(err)
			return ctx.Err() == nil || hasStatus
		},
		OnAbort: func(err error) error { return engine.CommittedPartialSuccess(err, committed) },
		OnCancel: func(ctx context.Context, _ *unstructured.Unstructured, _ *clierr.Error) error {
			return ctx.Err()
		},
		OnTimeout: func(last *unstructured.Unstructured, lastErr *clierr.Error) error {
			msg := fmt.Sprintf("timed out after %s waiting for k3k Cluster %s/%s to be ready; last state: %s", w.text, namespace, name, lastState(last))
			if lastErr != nil {
				msg += fmt.Sprintf("; last error: %s: %s", lastErr.Code, lastErr.Message)
			}
			again := read.Flag("--wait").FlagValue("--timeout", w.text)
			return clierr.Retryable(clierr.CodeGeneric, msg).WithHintCommand(again).WithDetails(committed)
		},
	})
	if err == nil || ctx.Err() != nil {
		return err
	}
	if ce, ok := errors.AsType[*clierr.Error](err); ok {
		if _, done := ce.Details.(clierr.CommittedContextDetails); done {
			return err
		}
	}
	return engine.CommittedPartialSuccess(err, committed)
}

// lastState is the phase and the Ready condition of the last object that the
// wait read, for the timeout message.
func lastState(obj *unstructured.Unstructured) string {
	if obj == nil {
		return "no state seen yet"
	}
	phase, _, _ := unstructured.NestedString(obj.Object, "status", "phase")
	if phase == "" {
		phase = "<none>"
	}
	state := "phase " + phase
	status, reason, message, ok := readyCondition(obj)
	if !ok {
		return state + ", no Ready condition"
	}
	state += ", Ready " + status
	if reason != "" {
		state += " (" + reason + ")"
	}
	if message != "" {
		state += ": " + message
	}
	return state
}
