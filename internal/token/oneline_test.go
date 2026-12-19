package token

import "github.com/rancher/rancher-cli/internal/clierr"

// oneLine is msg, the message of a plugin refusal, with each line break
// written as "; ": the message as the json and yaml envelopes carry it, which
// reads clause by clause.
func oneLine(msg string) string { return clierr.FlattenBreak(msg) }
