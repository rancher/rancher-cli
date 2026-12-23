package token

import (
	"context"
	"errors"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/rancher/rancher-cli/internal/runtime"
)

// newTokenChecks is how many times a run asks the server about the token it
// just created while the response is a 401 or Rancher's 404 for a missing
// cluster. A Rancher replica may not yet know a token created a moment
// before.
const newTokenChecks = 3

// replacement is one run's attempt to replace a cached token that the server
// refused. The run holds the replacement lock of the key until it ends. One
// attempt runs at a time.
type replacement struct {
	key string
	// old is the refused record the attempt replaces.
	old config.CachedCredDetail
	// entry is the name the run was called with.
	entry string
	// finished is set when the run reaches its final write of the key.
	finished bool
}

// replaceLockTakenError is the error of a run that finds another run
// requesting a new token for the key. It has no command that removes the
// record: that run is replacing it.
func replaceLockTakenError(entry string) error {
	msg := "another kubectl run is requesting a new token"
	if entry != "" {
		msg += " for " + clierr.ShellQuote(clierr.IDText(entry))
	}
	msg += "; run the command again"
	return withMarker(clierr.Retryable(clierr.CodeConflict, msg), errNoFixInKubeconfig)
}

// keyChangedError is the error of a run whose replacement found the key
// changed by another run and no record there to serve.
func keyChangedError(entry string) error {
	return keyChangedErrorDuring(entry, "a new one was requested")
}

// keyChangedWhileCheckedError is the error of a run that checked a cached
// token and found the key changed twice by other runs: it requested no new
// token.
func keyChangedWhileCheckedError(entry string) error {
	return keyChangedErrorDuring(entry, "it was checked")
}

func keyChangedErrorDuring(entry, during string) error {
	msg := "the cached token"
	if entry != "" {
		msg += " for " + clierr.ShellQuote(clierr.IDText(entry))
	}
	msg += " changed while " + during + "; run the command again"
	return withMarker(clierr.Retryable(clierr.CodeConflict, msg), errNoFixInKubeconfig)
}

// beginReplacement takes the replacement lock of key and reads the key
// again. The run holds the lock until release is called. The result is the
// attempt to run, a credential to serve when another run replaced the record
// first, or neither when the key has no record any more (the run is then
// an ordinary miss). A run that cannot take the lock fails: another run is
// making the attempt.
func (t tokenCmd) beginReplacement(ctx context.Context, key string, quiet bool, p runtime.Prompter, direct *execCluster, entry string) (att *replacement, release func(), served *runtime.Result, err error) {
	release, ok, lerr := config.TryAcquireReplaceLock(t.dir, key)
	if lerr != nil {
		return nil, nil, nil, flowErrorf("taking the lock to request a new token: %w", lerr)
	}
	if !ok {
		return nil, nil, nil, replaceLockTakenError(entry)
	}
	// One read: the record may have been replaced by an attempt that ended
	// between this run's read and its lock. If this read again finds a
	// replacement pending, this run makes the attempt and does not read a
	// third time.
	ans, hit, rerr := t.cachedResultQ(ctx, key, true, p, direct, entry)
	switch {
	case rerr != nil:
		release()
		return nil, nil, nil, rerr
	case hit && ans.Replace == nil:
		return nil, release, &ans.Result, nil
	case hit:
		return &replacement{key: key, old: *ans.Replace, entry: entry}, release, nil, nil
	}
	return nil, release, nil, nil
}

// endWithoutToken ends the attempt of a run that created no token: the
// refused record moves to tokens-not-in-use.yaml, or is deleted when nothing
// proves the CLI created its token, and the next run starts as a run with no
// cached token.
func (t tokenCmd) endWithoutToken(att *replacement, p runtime.Prompter) {
	att.finished = true
	if _, err := t.store.ReplaceRefusedCachedCred(att.key, config.ReplaceRequest{OldToken: att.old.Token}); err != nil {
		p.Notice("cache write failed: " + err.Error())
	}
}

// checkNewToken asks the Rancher proxy whether it accepts the token this run
// just created, up to newTokenChecks times directProbeInterval apart while
// the response is a 401 or Rancher's 404 for a missing cluster. The response is
// empty when the token is accepted or the server proves nothing, and an
// error only when the caller cancelled.
func (t tokenCmd) checkNewToken(ctx context.Context, token string) (config.RefusedAnswer, error) {
	if t.recheck == nil {
		return "", nil
	}
	client, err := t.recheck.client(nil)
	if err != nil || client == nil {
		return "", nil
	}
	var answer config.RefusedAnswer
	for try := range newTokenChecks {
		if try > 0 {
			timer := time.NewTimer(directProbeInterval)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return "", ctx.Err()
			}
		}
		var verdict recheckVerdict
		verdict, answer = t.recheck.check(ctx, client, nil, token)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if verdict != recheckRefused {
			return "", nil
		}
	}
	return answer, nil
}

// newTokenCheckCancelled is the error for a caller cancellation while the
// run asked the server about its new token: the token is revoked with the
// bearer that created it, and the run reports what became of it.
func (t tokenCmd) newTokenCheckCancelled(ctx context.Context, cause error, tok Token, signIn *clusterSignIn, warnings []string) error {
	if tok.fresh == nil {
		return withMarker(clierr.New(clierr.CodeGeneric, "cancelled while asking the server about the new credential").WithCause(cause), errNoFixInKubeconfig)
	}
	cctx, cancel := cleanupContext(ctx)
	out := tok.fresh.cleanup(cctx)
	cancel()
	err := cancelledWhile("asking the server about the new credential", cause, tok.fresh, out)
	if signIn != nil {
		return signIn.withSignInFate(err, warnings)
	}
	return err
}

// replaceInput is what the end of a replacement attempt knows about the
// token the run created.
type replaceInput struct {
	key                       string
	token                     Token
	expiry                    time.Time
	name, serverID, clusterID string
	// answer is the server's response for the new token, empty when it
	// accepted it.
	answer     config.RefusedAnswer
	legacyShim bool
	// markReady is set when an Authorized Cluster Endpoint accepted the
	// new token.
	markReady bool
	direct    *execCluster
}

// replaceOutcome is what the run serves after its replacement.
type replaceOutcome int

const (
	// replaceServeNew: the token the run created is served.
	replaceServeNew replaceOutcome = iota
	// replaceServeWinner: another run left a record at the key, and the
	// result has it.
	replaceServeWinner
)

// notCachedNotice is the notice for a new token that cannot be cached, empty
// for none; cacheable is false for such a token.
func notCachedNotice(tok Token, expiry time.Time, legacyShim bool) (notice string, cacheable bool) {
	switch {
	case expiry.IsZero() && !legacyShim:
		return "not caching: the new token has no expiry", false
	case tok.noDiskCache:
		return "not caching: the credential helper serves this token from memory only", false
	}
	return "", true
}

// finishReplacement is the one write that ends an attempt: it moves the
// refused record out of the way and, for a token that can be cached, writes
// the new record in the same write. An accepted token is served. A token the
// server refused too is kept as a refused record when it can be revoked
// later, is never served, and fails the run.
func (t tokenCmd) finishReplacement(ctx context.Context, att *replacement, in replaceInput, p runtime.Prompter) (replaceOutcome, runtime.Result, error) {
	att.finished = true
	tok := in.token
	refused := in.answer != ""
	notice, cacheable := notCachedNotice(tok, in.expiry, in.legacyShim)
	// A refused token is kept only when the create response identified it.
	// The record keeps it revocable and listed.
	if refused && (tok.fresh == nil || tok.fresh.create.Outcome != CreateKnown || tok.fresh.create.Ref == nil) {
		cacheable = false
	}
	req := config.ReplaceRequest{OldToken: att.old.Token}
	if cacheable {
		b, verdict := bindingToWrite(tok, in.serverID, p)
		switch verdict {
		case bindingWritable:
			req.NewToken, req.RefusedAnswer = tok.Token, in.answer
			req.Expiry, req.Name, req.ServerHost, req.Cluster, req.Binding = in.expiry, in.name, in.serverID, in.clusterID, b
			notice = ""
		case bindingRefused:
			notice = ""
		case bindingStoreChanged:
			// Nothing is written: the old record stays as it is.
			return t.replacementNotWritten(ctx, att, in, p)
		}
	}
	res, err := t.store.ReplaceRefusedCachedCred(in.key, req)
	if err != nil {
		if paused, ok := errors.AsType[*config.CacheWritesPausedError](err); ok {
			t.resumeCacheWrites(paused.Entry, p)
		} else {
			p.Notice("cache write failed: " + err.Error())
		}
		return t.replacementNotWritten(ctx, att, in, p)
	}
	switch res {
	case config.ReplaceKeyChanged:
		t.revokeNewToken(ctx, tok, p)
		return t.winnerOfKey(ctx, att, in, p)
	case config.ReplaceWritten:
		if refused {
			return replaceServeNew, runtime.Result{}, t.refusedNewTokenError(att, in, nil)
		}
		if in.markReady && in.direct != nil {
			if _, merr := t.store.MarkCachedCredReady(in.key, tok.Token, in.direct.fingerprint); merr != nil {
				p.Notice("cache readiness write failed: " + merr.Error())
			}
		}
		return replaceServeNew, runtime.Result{}, nil
	}
	// The record moved, or none was there, and no new record was written.
	if refused {
		out := t.revokeNewToken(ctx, tok, p)
		return replaceServeNew, runtime.Result{}, revokedNewTokenError(att, in, out)
	}
	if notice != "" {
		p.Notice(notice)
	}
	return replaceServeNew, runtime.Result{}, nil
}

// replacementNotWritten is the end of an attempt whose final write was not
// made: the old record stays as it was, an accepted new token is served
// without being cached, and a refused one is revoked and fails the run.
func (t tokenCmd) replacementNotWritten(ctx context.Context, att *replacement, in replaceInput, p runtime.Prompter) (replaceOutcome, runtime.Result, error) {
	if in.answer == "" {
		return replaceServeNew, runtime.Result{}, nil
	}
	out := t.revokeNewToken(ctx, in.token, p)
	return replaceServeNew, runtime.Result{}, t.refusedNewTokenError(att, in, out)
}

// winnerOfKey reads the key again after another run changed it and decides on
// the record that is there as any hit is decided: a current record is served,
// a due one is checked once. This run makes no second attempt.
func (t tokenCmd) winnerOfKey(ctx context.Context, att *replacement, in replaceInput, p runtime.Prompter) (replaceOutcome, runtime.Result, error) {
	ans, hit, err := t.cachedResultQ(ctx, in.key, true, p, in.direct, in.name)
	switch {
	case err != nil:
		return replaceServeNew, runtime.Result{}, err
	case hit && ans.Replace == nil:
		return replaceServeWinner, ans.Result, nil
	case hit:
		return replaceServeNew, runtime.Result{}, t.refusedRunError(t.anchor, in.key, in.name, *ans.Replace)
	}
	return replaceServeNew, runtime.Result{}, keyChangedError(in.name)
}

// revokeNewToken revokes the token this run created, with the bearer that
// created it, and reports a failed revoke. A token this run did not create,
// the stored login itself, is never revoked.
func (t tokenCmd) revokeNewToken(ctx context.Context, tok Token, p runtime.Prompter) *RevokeOutcome {
	if tok.fresh == nil {
		return nil
	}
	cctx, cancel := cleanupContext(ctx)
	out := tok.fresh.cleanup(cctx)
	cancel()
	switch out.Result {
	case ResultRevoked, ResultAlreadyGone, ResultNotAttempted:
	default:
		msg := "the token it created could not be revoked"
		if leftover := tok.fresh.leftover(); leftover != "" {
			msg += "; " + leftover
		}
		p.Notice(msg)
	}
	return &out
}

// refusedNewTokenError is the error of a run whose new token the server
// refused too. out is what became of the token, nil when it was kept as a
// refused record.
func (t tokenCmd) refusedNewTokenError(att *replacement, in replaceInput, out *RevokeOutcome) error {
	if in.token.fresh == nil {
		return storedLoginRefusedError(in.token, in.answer)
	}
	identity := ""
	if t.recheck != nil {
		identity = t.recheck.identity
	}
	detail := config.CachedCredDetail{RefusedAt: config.CacheNow(), RefusedAnswer: in.answer}
	err := refusedTokenError(t.anchor, identity, in.key, att.entry, detail)
	if out != nil {
		if ce, ok := errors.AsType[*clierr.Error](err); ok {
			return withMarker(ce.WithDetails(fateDetails(in.token.fresh, *out)), errNoFixInKubeconfig)
		}
	}
	return err
}

// revokedNewTokenError is the error of a run whose new token the server
// refused and that could not be cached: no record of it is at the key.
// The error has no command that removes one. out is what became of the
// token; the error gives the sign-in command when the entry the token was
// created from has one.
func revokedNewTokenError(att *replacement, in replaceInput, out *RevokeOutcome) error {
	if in.token.fresh == nil {
		return storedLoginRefusedError(in.token, in.answer)
	}
	msg := "the server refused the new token"
	if att.entry != "" {
		msg += " for " + clierr.ShellQuote(clierr.IDText(att.entry))
	}
	if in.answer.Listed() {
		msg += " (" + string(in.answer) + ")"
	}
	msg += "; nothing is cached, and " + revokedClause("the token", in.token.fresh.create.Ref, *out)
	msg = withRefusedNextStep(msg, in.token, in.answer)
	err := clierr.New(clierr.CodeAuth, msg).WithDetails(fateDetails(in.token.fresh, *out))
	return withMarker(err, errNoFixInKubeconfig)
}

// storedLoginRefusedError is the error of a run whose new token is the stored
// login token itself and the server refused it: nothing is left at the key
// to remove, and the token is not revoked.
func storedLoginRefusedError(tok Token, answer config.RefusedAnswer) error {
	msg := "the server refused the stored login credential"
	if tok.storedName != "" {
		msg += " for " + clierr.ShellQuote(clierr.IDText(tok.storedName))
	}
	if answer.Listed() {
		msg += " (" + string(answer) + ")"
	}
	return withMarker(clierr.New(clierr.CodeAuth, storedLoginNextStep(msg, tok, answer)), errNoFixInKubeconfig)
}

// storedLoginNextStep ends msg, the text of an error for a stored login
// credential the server refused, with what to do next. It is
// withRefusedNextStep when that gives a cluster check or a sign-in command.
// An entry with no sign-in command is one that auth login refuses. A second
// run reads the same stored login and is refused again. The text gives the
// command that removes the entry.
func storedLoginNextStep(msg string, tok Token, answer config.RefusedAnswer) string {
	if _, ok := config.RefusedLoginHint(tok.storedName, tok.storedEntry); ok || answer == config.AnswerNoCluster {
		return withRefusedNextStep(msg, tok, answer)
	}
	if removal := config.PluginLoginRemoval(tok.storedName); tok.storedName != "" && removal.OK() {
		return clierr.Text(msg, clierr.Lead("; to remove it, run: "), removal)
	}
	return msg + "; remove the stored login and sign in again"
}

// withRefusedNextStep ends msg, the text of an error for a new token the
// server refused, with what to do next. When the response says the cluster
// does not exist, a sign-in does not help, and the text says to check the
// cluster. Otherwise it gives the sign-in command of the entry the token came
// from and, when the entry has none, says that running the command again
// signs in.
func withRefusedNextStep(msg string, tok Token, answer config.RefusedAnswer) string {
	if answer == config.AnswerNoCluster {
		return msg + "; check that the cluster exists and that you can access it"
	}
	if cmd, ok := config.RefusedLoginHint(tok.storedName, tok.storedEntry); ok {
		return clierr.Text(msg, clierr.Lead("; to sign in again, run: "), cmd)
	}
	return msg + "; run the command again to sign in"
}
