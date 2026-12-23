// Package ui provides the single injected prompter/notifier for interactive
// commands. Prompts and notices go to Err; a control or format character in
// a message or a label never reaches the terminal, under every output format:
// a notice passes output.PrintableLines, and a prompt label is written as
// clierr.LineText writes it and then passes output.PrintableLines. Stdout is
// owned by the pipeline for machine output (e.g. the exec-credential JSON).
// Prompting is refused unless attached to a TTY and not running under
// --no-input.
package ui

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"golang.org/x/term"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/output"
)

// ErrNoInput is returned by Prompt/PromptSecret when interaction is disallowed
// (no TTY, or --no-input). Callers map it to the appropriate clierr.Error.
var ErrNoInput = errors.New("input required but prompting is disabled (no terminal, or --no-input)")

// Prompter carries the resolved streams and interactivity flags. mu guards
// every write to err: a background goroutine (e.g. the OAuth loopback
// callback handler) can call Notice concurrently with the main goroutine's
// own prompts/notices to the same writer.
type Prompter struct {
	mu      sync.Mutex
	err     io.Writer
	in      io.Reader
	noInput bool
	isTTY   bool
	// errTTY is set when stderr, where every notice goes, is a terminal.
	errTTY bool
	// cygwinTTY reports whether stdin or stderr is the pipe of a Cygwin or MSYS
	// terminal, which a Go program cannot read as a terminal. It is asked only
	// when the answer can change CanShowSignInPage; nil is false.
	cygwinTTY func() bool
	// rewrite maps a notice before it is written; nil writes it as given.
	rewrite func(string) string
}

// New builds a Prompter from resolved streams and flags.
func New(errw io.Writer, in io.Reader, noInput, isTTY bool) *Prompter {
	return &Prompter{err: errw, in: in, noInput: noInput, isTTY: isTTY}
}

// WithNoticeRewrite makes every notice pass through f before it is
// written: the invocation's form of the remedy commands it holds. It
// returns p, for use at construction.
func (p *Prompter) WithNoticeRewrite(f func(string) string) *Prompter {
	p.rewrite = f
	return p
}

// WithErrTerminal records whether stderr is a terminal, which decides
// CanShowSignInPage. It returns p, for use at construction; New leaves it
// false.
func (p *Prompter) WithErrTerminal(errTTY bool) *Prompter {
	p.errTTY = errTTY
	return p
}

// WithCygwinTerminal sets the function that reports whether stdin or stderr is
// the pipe of a Cygwin or MSYS terminal. It counts for CanShowSignInPage only:
// a prompt cannot read from such a pipe. CanShowSignInPage calls it only when
// --no-input is not set and neither stdin nor stderr is a terminal. It returns
// p, for use at construction; New leaves it false.
func (p *Prompter) WithCygwinTerminal(cygwinTTY func() bool) *Prompter {
	p.cygwinTTY = cygwinTTY
	return p
}

// Discard is a Prompter currently used only by tests: prompts fail, notices
// vanish. Kept deliberately despite no production callers - it is the test
// suite's standard fixture.
func Discard() *Prompter {
	return &Prompter{err: io.Discard, in: strings.NewReader(""), noInput: true}
}

// CanPrompt is the single source of truth for whether prompting is allowed.
func (p *Prompter) CanPrompt() bool { return p.isTTY && !p.noInput }

// CanShowSignInPage reports whether a person can see the link to a sign-in
// page (SAML, OAuth): stdin or stderr is a terminal, or the pipe of a Cygwin
// or MSYS terminal, and --no-input is not set. A browser sign-in reads
// nothing and does not need stdin. kubectl gives the exec plugin no stdin when
// its own is not a terminal, while the plugin's stderr is kubectl's.
func (p *Prompter) CanShowSignInPage() bool {
	if p.noInput {
		return false
	}
	return p.isTTY || p.errTTY || (p.cygwinTTY != nil && p.cygwinTTY())
}

// NoInput reports whether interaction is disabled entirely (the --no-input
// flag). Distinct from CanPrompt and CanShowSignInPage, which also need a
// terminal.
func (p *Prompter) NoInput() bool { return p.noInput }

// noticeFilterNote is the line Notice writes after a notice from which a
// character a terminal cannot show was removed.
const noticeFilterNote = "characters a terminal cannot show were left out or replaced"

// Notice writes an informational/warning line to Err (never Out): the
// message after the rewrite, with every control and format character removed
// except the newlines between its lines and this process's remedy markers
// (output.PrintableLines). When the message had clierr.RemovalMark before
// the rewrite (a builder's filter changed a value in it), or the filter in
// this function changed the rewritten message, Notice writes the line
// noticeFilterNote after it. The mark is read before the rewrite: for a
// config directory a terminal cannot show, the rewrite cuts the clause with
// the first command, which can have the mark.
func (p *Prompter) Notice(msg string) {
	marked := clierr.HasRemovalMark(msg)
	if p.rewrite != nil {
		msg = p.rewrite(msg)
	}
	clean := output.PrintableLines(msg)
	if marked || clean != msg {
		clean += "\n" + noticeFilterNote
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = fmt.Fprintln(p.err, clean)
}

// Prompt writes label to Err the way clierr.LineText writes it, then filters it
// as a notice is, and reads one line from In, honoring ctx.
func (p *Prompter) Prompt(ctx context.Context, label string) (string, error) {
	if !p.CanPrompt() {
		return "", ErrNoInput
	}
	p.writeLabel(label)
	return p.readLine(ctx)
}

// PromptSecret reads without echo when In is a terminal fd; otherwise reads a
// line (test buffers). Refuses when prompting is disallowed. Its label is
// written as Prompt's is.
func (p *Prompter) PromptSecret(ctx context.Context, label string) (string, error) {
	if !p.CanPrompt() {
		return "", ErrNoInput
	}
	p.writeLabel(label)
	if f, ok := p.in.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		return p.readPasswordTTY(ctx, int(f.Fd()))
	}
	return p.readLine(ctx)
}

// readPasswordTTY reads a password from fd with echo disabled, honoring ctx
// cancellation. term.ReadPassword blocks on the fd with no way to interrupt
// it directly, so the read runs in a goroutine; on cancellation the terminal
// echo state is restored before returning so the shell prompt that follows is
// not left silent. The goroutine may still be blocked on the fd after this
// function returns (interrupting the blocking read itself is not possible) -
// its eventual result is dropped into the buffered channel and never read
// again.
func (p *Prompter) readPasswordTTY(ctx context.Context, fd int) (string, error) {
	state, err := term.GetState(fd)
	if err != nil {
		return "", err
	}
	data, err := selectCancelable(ctx,
		func() ([]byte, error) { return term.ReadPassword(fd) },
		func() { _ = term.Restore(fd, state) },
	)
	p.writeErr("\n")
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// selectCancelable runs read in a goroutine and returns its result, or
// aborts on ctx cancellation after invoking onCancel (e.g. to restore
// terminal state). The goroutine may still be running read after
// selectCancelable returns on the cancellation path; its result is
// discarded into the buffered channel.
func selectCancelable[T any](ctx context.Context, read func() (T, error), onCancel func()) (T, error) {
	type res struct {
		v   T
		err error
	}
	ch := make(chan res, 1)
	go func() {
		v, err := read()
		ch <- res{v: v, err: err}
	}()
	select {
	case <-ctx.Done():
		onCancel()
		var zero T
		return zero, ctx.Err()
	case r := <-ch:
		return r.v, r.err
	}
}

// writeLabel writes a prompt label to err as clierr.LineText writes it: a
// clause that has a hidden character or an invalid byte is a double-quoted
// string with escapes, and the label cannot add a line.
func (p *Prompter) writeLabel(label string) {
	p.writeErr(clierr.LineText(label))
}

// writeErr writes s to err, through output.PrintableLines, under mu - held
// only for the write itself, never across a blocking read, so a concurrent
// Notice (e.g. from a background callback handler) is never blocked behind a
// pending prompt. It keeps the newlines it is given. A label comes through
// writeLabel, which writes it as clierr.LineText writes it; the line end the
// prompter writes after a read without echo is written as it is.
func (p *Prompter) writeErr(s string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, _ = fmt.Fprint(p.err, output.PrintableLines(s))
}

// ReadLine reads a single line from In, honoring ctx, with NO TTY/NoInput gating.
// It is for explicit programmatic input (e.g. --token-stdin) fed by a pipe or file
// redirect, which is not a terminal - distinct from PromptSecret (interactive,
// TTY-gated, no-echo). Returns io.EOF only when the read yields no bytes; data
// present on the final read is returned with no error. Every byte order mark
// (U+FEFF) at the start of the line is dropped on every call, not only on the
// first. Windows PowerShell 5.1 sends one mark before piped text, or two when its
// $OutputEncoding is `[System.Text.Encoding]::UTF8`. A mark anywhere else stays.
// Its one caller, auth login --token-stdin, reads one line, the token.
func (p *Prompter) ReadLine(ctx context.Context) (string, error) {
	line, err := p.readLine(ctx)
	return strings.TrimLeft(line, "\ufeff"), err
}

// readLine reads a single line in a goroutine and aborts on ctx cancellation.
// A cancelled read abandons the goroutine (the process is exiting).
// Creating a fresh Scanner per call is safe because callers read exactly once
// (either stdin OR prompt, never both) - a single ungated ReadLine is fine.
func (p *Prompter) readLine(ctx context.Context) (string, error) {
	type res struct {
		line string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		sc := bufio.NewScanner(p.in)
		if sc.Scan() {
			ch <- res{line: sc.Text()}
			return
		}
		if err := sc.Err(); err != nil {
			ch <- res{err: err}
			return
		}
		ch <- res{err: io.EOF}
	}()
	select {
	case <-ctx.Done():
		// A cancelled read (Ctrl-C at a prompt) leaves the prompt line
		// unterminated; end it so whatever renders next - the error text -
		// starts on its own line.
		p.mu.Lock()
		_, _ = fmt.Fprintln(p.err)
		p.mu.Unlock()
		return "", ctx.Err()
	case r := <-ch:
		return r.line, r.err
	}
}
