package runtime

import "context"

// Prompter is the interaction port commands use for prompts and notices.
// internal/ui provides the TTY implementation; a second surface (MCP, tests)
// provides its own. Mutating commands never receive one - gates are flag-only.
type Prompter interface {
	Prompt(ctx context.Context, msg string) (string, error)
	PromptSecret(ctx context.Context, msg string) (string, error)
	ReadLine(ctx context.Context) (string, error)
	Notice(msg string)
	CanPrompt() bool
	// CanShowSignInPage reports whether a person can see the link to a sign-in
	// page: stdin or stderr is a terminal (on Windows, also the pipe of a Cygwin or
	// MSYS terminal) and --no-input is not set. CanPrompt is narrower: it needs
	// stdin, because a prompt reads it.
	CanShowSignInPage() bool
	NoInput() bool
}
