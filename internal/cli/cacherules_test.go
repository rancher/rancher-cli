package cli

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rancher/rancher-cli/internal/clierr"
	"github.com/rancher/rancher-cli/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"sigs.k8s.io/yaml"
)

// The forms of entry x's URL the rows use. {url} and {host} are the stub's
// address. rulesUsable is the form an earlier build's records were written
// under: x is usable then, and a hand edit gives it its form for the change.
const (
	rulesRawAt  = "{url}/pq@x"
	rulesUsable = "{url}/pq"
	// rulesCluster is the cluster every cached token is made for.
	rulesCluster = "c-x"
	// rulesOther is a second server: the stub has one address, so a record at
	// another server is one no request reaches.
	rulesOther = "https://198.51.100.9"
	// rulesAuthConfig is the auth config of an "ownerAuth" record.
	rulesAuthConfig = "localProvider"
)

// rulesMisreadHost finds what no output holds for the entry of canaryURLMisread:
// the host read from it (admin:1234), the login name a recovery sequence
// builds from it, and the text after it. The stub's own address may hold any
// digits, so the port alone is no sign.
var rulesMisreadHost = regexp.MustCompile(`\badmin\b|admin:1234|recover-admin|CaNaRy|@x`)

// ruleWorld is the config a row starts from: usable entry y at the stub, with
// a login of owner e2e-admin and the current server, and entry x.
type ruleWorld struct {
	// x is x's URL form when the change runs; empty for no entry x.
	x string
	// owned records owner e2e-admin on x.
	owned bool
	// noY leaves y out.
	noY bool
	// login gives x the stored login the own-credential records are made from;
	// y holds none then.
	login bool
	// pointer is the current server: empty for y (x when there is no y), "none"
	// for an empty pointer.
	pointer string
	// xCA saves the stub's CA on x.
	xCA bool
	// entries are more entries at the stub's server.
	entries []ruleEntry
	// plugins names the entries that are plugin login entries, with token reuse
	// on: "y", or "xy". Empty means every entry is a user entry and token reuse
	// is off. A server record lists only plugin login entries, so a row that
	// makes one needs "y"; "x" joins it where the row is about a record that
	// lists x. A plugin login entry is named with config.ExecLoginPrefix before
	// its letter (name).
	plugins string
}

// name is the name the world gives the entry n ("x", "y" or "w"): its letter
// for a user entry, and the letter after config.ExecLoginPrefix for a plugin
// login entry, as every plugin login's name starts with it. The entry w at the
// other server is a plugin login entry whenever token reuse is on.
func (w ruleWorld) name(n string) string {
	if w.plugins != "" && (n == "w" || strings.Contains(w.plugins, n)) {
		return config.ExecLoginPrefix + n
	}
	return n
}

// ruleEntry is an entry of a world: a name, a URL form and the owner it records.
type ruleEntry struct{ name, url, owner string }

// ruleRec is one cached token a row makes.
type ruleRec struct {
	// kind is the call: "server" (a --name that identifies no entry), "owner"
	// (a --user-id), "own" (--name x), "ownY" (--name y) or "ownerAuth" (a
	// --user-id, with the auth config rulesAuthConfig).
	kind string
	// how is "call" (the plugin made it, so it is served), "earlier" (written
	// while x was usable and listing it, as an earlier build did), "kept" (an
	// earlier record that a later call replaced, which moved it to its kept key)
	// or "hand" (written under the config as it is, for a call the stub cannot
	// answer).
	how string
	// other puts the record at another server, bound to an entry w there that
	// is usable when it is written and has an @ after the host when the change
	// runs.
	other bool
	// sameName gives the record the name token-cch01, as tokens of two servers
	// can have, and hand writes it as an earlier build's record, with no call.
	sameName bool
	hand     bool
	// handFirst writes the first record by hand and a replacement of a "kept"
	// record by a call: a server record that lists two plugin login entries is
	// the record of a sign-in, which a test without a terminal cannot make.
	handFirst bool
}

// ruleWant is what a row requires. before and after are "S" (the exec plugin
// serves the token: a repeat of the call sends no request) or "M" (it does
// not); before is "L" for a record whose call the stub cannot answer: the
// exec plugin's lookup of its key serves it. source is where the token can
// still be revoked after the change:
// "rec(E)" (recorded on E as
// manual), "DEL(E)" (one DELETE with its own bearer, in the change itself
// or, with "@LA", in a later logout --all), "live" (the record stays under its lookup
// key), "kept" (the record stays under a kept key), "moved" (the plugin's
// read moved the record to tokens-not-in-use.yaml under a kept key, with the
// reason in reason) or "once" (named only in the change's own result).
// listed names where the token shows: R (the change's result), St (config
// status), LT (auth list-tokens) and LA (a later logout --all).
type ruleWant struct {
	before, after string
	source        string
	reason        config.NotInUseReason
	listed        string
}

type ruleRow struct {
	id    string
	world ruleWorld
	recs  []ruleRec
	// act is the change; nil for none (the hand edit alone).
	act  []string
	want ruleWant
	// stdin is the standard input of act.
	stdin string
	// change makes the change instead of act, for a case no command of a test
	// without a terminal makes: the config write that case makes, through the
	// function that makes it where it is exported.
	change func(r *ruleRun)
	// actFn builds the change from the run, when it names something only the run
	// knows (a shown key).
	actFn func(r *ruleRun) []string
	// editAs is the form the hand edit gives x as the change, for a row whose
	// change is the upgrade or the edit itself.
	editAs string
	// asIs writes the earlier records under the world as it is, with no hand
	// edit of x after them.
	asIs bool
	// all applies the want to every token of the row, not only the first.
	all bool
	// custom replaces the checks of the columns by the row's own extra checks:
	// the rows that repeat another row with the misread form of x's URL assert
	// only that nothing names or reaches the host read from it, and a row of
	// two tokens of one name asserts them together.
	custom bool
	// extra runs the checks only this row has, after the shared ones.
	extra func(t *testing.T, r *ruleRun)
}

// ruleRun is one row being run.
type ruleRun struct {
	t    *testing.T
	f    repairFixture
	row  ruleRow
	toks []string
	// secrets is the bearer of each token a "call" record holds, by the
	// record's index among them.
	secrets []string
	keys    map[string]string
	actArgv []string
	// act is the result of the change; la of the logout --all that follows;
	// status of config status after the change; lt of auth list-tokens.
	act, la, status, lt string
	actReqs, laReqs     []repairRequest
	// readErrs is the error of the plugin's read of each record's key, by
	// the record's index.
	readErrs []error
	// moved is the content of tokens-not-in-use.yaml after that read, for a
	// row whose source is "moved".
	moved map[string]notInUseRecord
}

func jsonOf(t *testing.T, stdout string) map[string]any {
	t.Helper()
	var env map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &env), "stdout: %s", stdout)
	data, _ := env["data"].(map[string]any)
	return data
}

// jsonHolds reports whether any string in the decoded JSON holds s.
func jsonHolds(t *testing.T, stdout, s string) bool {
	t.Helper()
	var v any
	require.NoError(t, json.Unmarshal([]byte(stdout), &v), "stdout: %s", stdout)
	var walk func(any) bool
	walk = func(v any) bool {
		switch x := v.(type) {
		case string:
			return strings.Contains(x, s)
		case []any:
			return slices.ContainsFunc(x, walk)
		case map[string]any:
			return slices.ContainsFunc(slices.Collect(maps.Values(x)), walk)
		}
		return false
	}
	return walk(v)
}

// itemsNamed is the items of data[field] by the name of their token ref.
func itemsNamed(t *testing.T, stdout, field string) map[string]map[string]any {
	t.Helper()
	out := map[string]map[string]any{}
	list, _ := jsonOf(t, stdout)[field].([]any)
	for _, n := range list {
		m, _ := n.(map[string]any)
		ref, _ := m["ref"].(map[string]any)
		if name, ok := ref["name"].(string); ok {
			out[name] = m
		}
	}
	return out
}

func (r *ruleRun) run(argv ...string) string {
	r.t.Helper()
	return r.f.run(r.t, "", argv...)
}

func (r *ruleRun) setX(url string) {
	r.t.Helper()
	cfg, err := config.Load(config.FilePath(r.f.dir))
	require.NoError(r.t, err)
	name := r.row.world.name("x")
	x := cfg.Entry(name)
	x.URL = r.f.fill(url)
	setEntry(cfg, name, x)
	require.NoError(r.t, cfg.Write())
}

func (r *ruleRun) callFor(kind string) []string {
	switch kind {
	case "owner":
		return []string{"auth", "get-token", "--server", "{url}", "--cluster", "c-x", "--user-id", "e2e-admin"}
	case "own":
		return []string{"auth", "get-token", "--server", "{url}", "--cluster", "c-x", "--name", r.row.world.name("x")}
	case "ownY":
		return []string{"auth", "get-token", "--server", "{url}", "--cluster", "c-x", "--name", r.row.world.name("y")}
	case "ownerAuth":
		return []string{"auth", "get-token", "--server", "{url}", "--cluster", "c-x", "--user-id", cacheListOwner, "--auth-provider", rulesAuthConfig}
	}
	return []string{"auth", "get-token", "--server", "{url}", "--cluster", "c-x", "--name", "prod-cluster"}
}

// tokenNameOf is the name of the token a bearer of the form ext/<name>:<secret>
// holds.
func tokenNameOf(bearer string) string {
	name, _, _ := strings.Cut(strings.TrimPrefix(bearer, "ext/"), ":")
	return name
}

// tokenOf is the name of the token an ExecCredential holds.
func tokenOf(t *testing.T, stdout string) string {
	t.Helper()
	var cred struct {
		Status struct {
			Token string `json:"token"`
		} `json:"status"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &cred), "stdout: %s", stdout)
	name := strings.TrimPrefix(cred.Status.Token, "ext/")
	name, _, _ = strings.Cut(name, ":")
	return name
}

func (r *ruleRun) seedWorld(xURL string) {
	t, f, w := r.t, r.f, r.row.world
	owner := func(e config.Server) config.Server {
		if w.owned {
			e.User = config.UserByID(cacheListOwner)
		}
		if w.xCA {
			e.CA = f.fill("{pem}")
		}
		return e
	}
	switch {
	case w.login:
		writeSecretStored(t, f.dir, secretStored{name: "x", url: rulesUsable, stubCA: true, token: true}, f.fill)
		require.NoError(t, config.NewFileStore(f.dir).SetToken(config.ServerRef{Name: "x", URL: f.srvURL + "/pq"}, secretBearer))
		cfg, err := config.Load(config.FilePath(f.dir))
		require.NoError(t, err)
		if !w.noY {
			// y records the owner of the tokens the stub creates and holds no login.
			y := cfg.Entry("x")
			y.URL, y.TokenRef, y.User, y.Provenance, y.CacheBindingID = f.srvURL, nil, config.UserByID(cacheListOwner), "", "yy"
			setEntry(cfg, "y", y)
		}
		r.addEntries(cfg)
		require.NoError(t, cfg.Write())
	case w.noY:
		cfg := &config.Config{Profiles: map[string]config.Server{}}
		if xURL != "" {
			setEntry(cfg, "x", owner(config.Server{URL: f.fill(xURL), CacheBindingID: "xx"}))
			cfg.DefaultProfile = "x"
		}
		cfg.SetPath(config.FilePath(f.dir))
		require.NoError(t, cfg.Write())
	default:
		writeSecretStored(t, f.dir, secretStored{name: "y", url: "{url}", stubCA: true, token: true}, f.fill)
		require.NoError(t, config.NewFileStore(f.dir).SetToken(config.ServerRef{Name: "y", URL: f.srvURL}, secretBearer))
		cfg, err := config.Load(config.FilePath(f.dir))
		require.NoError(t, err)
		y := cfg.Entry("y")
		y.User = config.UserByID(cacheListOwner)
		setEntry(cfg, "y", y)
		if xURL != "" {
			setEntry(cfg, "x", owner(config.Server{URL: f.fill(xURL), CacheBindingID: "xx"}))
		}
		r.addEntries(cfg)
		require.NoError(t, cfg.Write())
	}
	if w.pointer != "" {
		cfg, err := config.Load(config.FilePath(f.dir))
		require.NoError(t, err)
		cfg.DefaultProfile = map[string]string{"none": ""}[w.pointer]
		require.NoError(t, cfg.Write())
	}
	if w.plugins != "" {
		r.usePluginEntries(w.plugins)
	}
}

// usePluginEntries makes the entries named in names ("x", "y") plugin login
// entries, under the names the world gives them, and turns token reuse on: a
// record of a call whose --name identifies no entry lists only plugin login
// entries.
func (r *ruleRun) usePluginEntries(names string) {
	cfg, err := config.Load(config.FilePath(r.f.dir))
	require.NoError(r.t, err)
	entries := map[string]config.Server{}
	for n, e := range cfg.Entries() {
		if strings.Contains(names, n) {
			e.Provenance = clierr.ProvenanceExecLogin
			n = config.ExecLoginPrefix + n
		}
		entries[n] = e
	}
	for n := range strings.SplitSeq(names, "") {
		require.Contains(r.t, entries, config.ExecLoginPrefix+n, "no entry %s", n)
	}
	r.replaceEntries(true, entries)
}

// replaceEntries writes entries, by name, as every entry of the config, with
// token reuse set to reuse. An entry whose name gains or loses
// config.ExecLoginPrefix keeps its stored login: the token moves to the new
// name.
func (r *ruleRun) replaceEntries(reuse bool, entries map[string]config.Server) {
	t := r.t
	cfg, err := config.Load(config.FilePath(r.f.dir))
	require.NoError(t, err)
	store := config.NewFileStore(r.f.dir)
	for old := range cfg.Entries() {
		if _, ok := entries[old]; ok {
			continue
		}
		renamed := config.ExecLoginPrefix + old
		if base, ok := strings.CutPrefix(old, config.ExecLoginPrefix); ok {
			renamed = base
		}
		e, ok := entries[renamed]
		if !ok {
			continue
		}
		tok, err := store.GetToken(config.ServerRef{Name: old, URL: e.URL})
		if errors.Is(err, config.ErrNoToken) {
			continue
		}
		require.NoError(t, err)
		require.NoError(t, store.SetToken(config.ServerRef{Name: renamed, URL: e.URL}, tok))
		require.NoError(t, store.DeleteToken(config.ServerRef{Name: old, URL: e.URL}))
	}
	cfg.Profiles, cfg.PluginLogins = map[string]config.Server{}, nil
	for n, e := range entries {
		setEntry(cfg, n, e)
	}
	cfg.TokenReuse = reuse
	require.NoError(t, cfg.Write())
}

// addEntries adds the world's more entries to cfg.
func (r *ruleRun) addEntries(cfg *config.Config) {
	for i, e := range r.row.world.entries {
		setEntry(cfg, e.name, config.Server{URL: r.f.fill(e.url), User: config.UserByID(e.owner), CacheBindingID: "e" + string(rune('1'+i))})
	}
}

// recKey is the name and user a record's call has, its server and its key.
func (r *ruleRun) recKey(rec ruleRec) (name, user, server, key string) {
	name = "prod-cluster"
	server = r.f.srvURL
	if rec.other {
		server = rulesOther
	}
	if rec.kind == "ownerAuth" {
		return "", cacheListOwner, server, config.CacheKeyFor("", config.CanonicalServerIdentity(server), rulesCluster, cacheListOwner, rulesAuthConfig)
	}
	switch rec.kind {
	case "owner":
		name, user = "", cacheListOwner
	case "own":
		name = r.row.world.name("x")
	case "ownY":
		name = r.row.world.name("y")
	}
	return name, user, server, config.CacheKeyFor(name, config.CanonicalServerIdentity(server), rulesCluster, user, "")
}

// writeEarlier writes the record an earlier build wrote for rec, under the
// config as it is now, and returns the token's name.
func (r *ruleRun) writeEarlier(rec ruleRec, n int, token string) string {
	ref := &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: "token-cch0" + string(rune('0'+n))}
	if rec.sameName {
		ref.Name = "token-cch01"
	}
	return r.writeRecord(rec, ref, "ext/"+ref.Name+":"+token)
}

// writeRecord writes the record of rec, under the config as it is now, for the
// token ref names, whose bearer is secret.
func (r *ruleRun) writeRecord(rec ruleRec, ref *clierr.TokenRef, secret string) string {
	t, f := r.t, r.f
	loaded, err := config.Load(config.FilePath(f.dir))
	require.NoError(t, err)
	name, user, server, key := r.recKey(rec)
	cluster := rulesCluster
	auth := ""
	if rec.kind == "ownerAuth" {
		auth = rulesAuthConfig
	}
	binding := config.CacheBindingForSeedOf(config.CanonicalDir(f.dir), loaded, name, server, cluster, user, auth).WithCreatedToken(ref, cacheListOwner)
	require.NoError(t, config.NewFileStore(f.dir).SetCachedCred(key, secret, time.Now().Add(time.Hour), name, server, cluster, binding))
	return ref.Name
}

// credOf is the name and the secret of the token an ExecCredential holds.
func credOf(t *testing.T, stdout string) (name, secret string) {
	t.Helper()
	var cred struct {
		Status struct {
			Token string `json:"token"`
		} `json:"status"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &cred), "stdout: %s", stdout)
	name, secret, _ = strings.Cut(strings.TrimPrefix(cred.Status.Token, "ext/"), ":")
	return name, secret
}

// writeAfterCall makes the token of rec by a call that only y's plugin login
// can answer, so the stub knows the token and a DELETE of it succeeds, then
// writes the record as the config of the row has it: a record that lists
// every plugin login entry, which a call with two of them (a sign-in, needing
// a terminal) writes. For the call y is the only plugin login entry and every
// other entry a user entry, each under the name of its kind. It returns the
// token's name.
func (r *ruleRun) writeAfterCall(rec ruleRec) string {
	t := r.t
	cfg, err := config.Load(config.FilePath(r.f.dir))
	require.NoError(t, err)
	reuse := cfg.TokenReuse
	// before is each entry's name and provenance, by its letter.
	type kept struct {
		name       string
		provenance clierr.Provenance
	}
	before := map[string]kept{}
	call := map[string]config.Server{}
	for n, e := range cfg.Entries() {
		letter := strings.TrimPrefix(n, config.ExecLoginPrefix)
		before[letter] = kept{n, e.Provenance}
		e.Provenance = ""
		if letter == "y" {
			e.Provenance = clierr.ProvenanceExecLogin
			letter = config.ExecLoginPrefix + letter
		}
		call[letter] = e
	}
	r.replaceEntries(true, call)
	name, secret := credOf(t, r.run(r.callFor(rec.kind)...))
	cfg, err = config.Load(config.FilePath(r.f.dir))
	require.NoError(t, err)
	restored := map[string]config.Server{}
	for n, e := range cfg.Entries() {
		k := before[strings.TrimPrefix(n, config.ExecLoginPrefix)]
		e.Provenance = k.provenance
		restored[k.name] = e
	}
	r.replaceEntries(reuse, restored)
	return r.writeRecord(rec, &clierr.TokenRef{Kind: clierr.TokenKindExt, Name: name}, "ext/"+name+":"+secret)
}

// setW gives the entry w at the other server its URL: usable, or with an @
// after the host.
func (r *ruleRun) setW(url string) {
	r.t.Helper()
	cfg, err := config.Load(config.FilePath(r.f.dir))
	require.NoError(r.t, err)
	w := config.Server{URL: url, CacheBindingID: "ww"}
	if cfg.TokenReuse {
		w.Provenance = clierr.ProvenanceExecLogin
	}
	setEntry(cfg, r.row.world.name("w"), w)
	require.NoError(r.t, cfg.Write())
}

func (r *ruleRun) listTokens() string { return r.run("-o", "json", "auth", "list-tokens") }

// ltKeys is the shown key of each cached token in an auth list-tokens result.
func (r *ruleRun) ltKeys(stdout string) map[string]string {
	out := map[string]string{}
	var env struct {
		Data []struct {
			Key      string `json:"key"`
			TokenRef struct {
				Name string `json:"name"`
			} `json:"tokenRef"`
		} `json:"data"`
	}
	require.NoError(r.t, json.Unmarshal([]byte(stdout), &env), "stdout: %s", stdout)
	for _, row := range env.Data {
		out[row.TokenRef.Name] = row.Key
	}
	return out
}

// makeRecords makes the row's records and returns the tokens' names.
func (r *ruleRun) makeRecords() {
	row := r.row
	needsEdit := false
	hasOther := false
	for _, rec := range row.recs {
		needsEdit = needsEdit || (rec.how != "call" && !row.asIs)
		hasOther = hasOther || rec.other
	}
	xURL := row.world.x
	seedAs := xURL
	if xURL != "" && (needsEdit || row.world.login || row.editAs != "") {
		seedAs = rulesUsable
	}
	r.seedWorld(seedAs)
	if hasOther {
		r.setW(rulesOther + "/p")
	}
	var pending []ruleRec
	for i, rec := range row.recs {
		switch rec.how {
		case "call":
			name, secret := credOf(r.t, r.run(r.callFor(rec.kind)...))
			r.toks = append(r.toks, name)
			r.secrets = append(r.secrets, "ext/"+name+":"+secret)
		case "hand":
			r.toks = append(r.toks, r.writeEarlier(rec, i+1, "secret"))
		case "earlier", "kept":
			// An earlier record is the one the plugin writes while x is usable
			// and listed; the stub holds the token, so a revoke of it is
			// confirmed. A record the plugin cannot make here (an own credential
			// of x with no login, another server, a list of two
			// plugin login entries) is written by hand.
			switch {
			case rec.handFirst:
				r.toks = append(r.toks, r.writeAfterCall(rec))
			case rec.kind == "own" || rec.other || row.asIs || rec.hand:
				r.toks = append(r.toks, r.writeEarlier(rec, i+1, "secret"))
			default:
				r.toks = append(r.toks, tokenOf(r.t, r.run(r.callFor(rec.kind)...)))
			}
			if rec.how == "kept" {
				pending = append(pending, rec)
			}
		}
	}
	if seedAs != xURL && row.editAs == "" {
		r.setX(xURL)
	}
	if hasOther && needsEdit {
		r.setW(rulesOther + "/p@w")
	}
	for _, rec := range pending {
		if rec.other || rec.hand {
			rec.sameName = false
			r.writeEarlier(rec, 9, "replacement")
			continue
		}
		r.run(r.callFor(rec.kind)...)
	}
}

// read is the plugin's read of each record's lookup key, which moves a
// record that is not served and names no unusable entry to
// tokens-not-in-use.yaml when it holds a token the CLI created, and deletes
// it otherwise.
func (r *ruleRun) read() {
	cfg, err := config.Load(config.FilePath(r.f.dir))
	require.NoError(r.t, err)
	anchor := config.NewCacheAnchor(config.CanonicalDir(r.f.dir)).WithConfig(cfg)
	store := config.NewFileStore(r.f.dir)
	for _, rec := range r.row.recs {
		_, _, _, key := r.recKey(rec)
		_, _, err := store.GetCachedCred(key, anchor)
		r.readErrs = append(r.readErrs, err)
	}
}

// lookup is the token the exec plugin's lookup of the record's key serves,
// empty for a miss.
func (r *ruleRun) lookup(rec ruleRec) string {
	cfg, err := config.Load(config.FilePath(r.f.dir))
	require.NoError(r.t, err)
	anchor := config.NewCacheAnchor(config.CanonicalDir(r.f.dir)).WithConfig(cfg)
	_, _, _, key := r.recKey(rec)
	tok, _, err := config.NewFileStore(r.f.dir).GetCachedCred(key, anchor)
	if err != nil {
		return ""
	}
	return tok
}

// notInUse is the token name and the stored reason of each record in
// tokens-not-in-use.yaml, by key.
func (r *ruleRun) notInUse() map[string]notInUseRecord {
	b, err := os.ReadFile(filepath.Join(r.f.dir, config.TokensNotInUseFile))
	require.NoError(r.t, err, "a moved record is in tokens-not-in-use.yaml")
	var recs map[string]struct {
		TokenRef *clierr.TokenRef      `json:"tokenRef"`
		Reason   config.NotInUseReason `json:"reason"`
	}
	require.NoError(r.t, yaml.Unmarshal(b, &recs))
	out := map[string]notInUseRecord{}
	for k, c := range recs {
		if c.TokenRef != nil {
			out[k] = notInUseRecord{token: c.TokenRef.Name, reason: c.Reason}
		}
	}
	return out
}

// notInUseRecord is a record of tokens-not-in-use.yaml: its token's name
// and the reason stored with it.
type notInUseRecord struct {
	token  string
	reason config.NotInUseReason
}

func (r *ruleRun) beforeCheck() {
	t, want := r.t, r.row.want
	switch want.before {
	case "L":
		assert.Equal(t, r.toks[0], tokenNameOf(r.lookup(r.row.recs[0])), "the lookup of the record's key serves it")
	case "S":
		mark := r.f.mark()
		out := r.run(r.callFor(r.row.recs[0].kind)...)
		assert.Empty(t, r.f.requestsSince(mark), "a served record sends no request")
		assert.Equal(t, r.toks[0], tokenOf(t, out))
	case "M":
		lt := r.ltKeys(r.listTokens())
		for _, tok := range r.checked() {
			assert.Contains(t, lt, tok, "the record is in the cache file, not pruned")
		}
	}
	r.keys = r.ltKeys(r.listTokens())
}

func (r *ruleRun) checked() []string {
	if r.row.all {
		return r.toks
	}
	return r.toks[:1]
}

// isOwner reports whether the token's record is of the owner kind.
func (r *ruleRun) isOwner(tok string) bool {
	for i, name := range r.toks {
		if name == tok && r.row.recs[i].kind == "owner" {
			return true
		}
	}
	return false
}

func deletesOf(reqs []repairRequest) []repairRequest {
	var out []repairRequest
	for _, q := range reqs {
		if q.Method == "DELETE" {
			out = append(out, q)
		}
	}
	return out
}

// assertDeleted asserts that the requests hold exactly one DELETE of the token,
// sent with the token's own bearer.
func assertDeleted(t *testing.T, reqs []repairRequest, tok string) {
	t.Helper()
	var n int
	for _, q := range deletesOf(reqs) {
		if strings.HasSuffix(q.Path, "/tokens/"+tok) {
			n++
			assert.True(t, strings.HasPrefix(q.Auth, "Bearer ext/"+tok+":"), "the DELETE of %s carries its own bearer: %q", tok, q.Auth)
		}
	}
	assert.Equal(t, 1, n, "one DELETE of %s: %v", tok, reqs)
}

func (r *ruleRun) doAct() {
	row := r.row
	argv := row.act
	if row.actFn != nil {
		argv = row.actFn(r)
	}
	switch {
	case row.change != nil:
		row.change(r)
		return
	case row.editAs != "":
		r.setX(row.editAs)
		return
	case argv == nil:
		return
	}
	// The letters x and y as words of the change are entry names: each takes
	// the name the world gives the entry.
	argv = slices.Clone(argv)
	for i, a := range argv {
		if a == "x" || a == "y" {
			argv[i] = row.world.name(a)
		}
	}
	r.actArgv = argv
	mark := r.f.mark()
	r.act = r.f.run(r.t, row.stdin, append([]string{"-o", "json"}, argv...)...)
	r.actReqs = r.f.requestsSince(mark)
	if argv[0] == "auth" && argv[1] == "set-server-ca" {
		// Rule 3: set-server-ca sends no DELETE, and no request that carries a
		// bearer; the version check it sends has none.
		for _, q := range r.actReqs {
			assert.NotEqual(r.t, "DELETE", q.Method, "set-server-ca sends no DELETE: %v", r.actReqs)
			assert.Empty(r.t, q.Auth, "set-server-ca sends no bearer: %v", q)
		}
	}
}

func (r *ruleRun) isLogoutAll() bool {
	a := r.actArgv
	return len(a) >= 3 && a[0] == "auth" && a[1] == "logout" && a[2] == "--all"
}

func (r *ruleRun) check() {
	t, row := r.t, r.row
	r.makeRecords()
	r.beforeCheck()
	r.doAct()
	r.read()
	if row.want.source == "moved" {
		r.moved = r.notInUse()
	}
	r.lt = r.listTokens()
	r.status = r.run("-o", "json", "config", "status")
	if r.isLogoutAll() {
		r.la, r.laReqs = r.act, r.actReqs
	}
	if !row.custom {
		r.checkAfter()
	}
	if !r.isLogoutAll() {
		mark := r.f.mark()
		r.la = r.run("-o", "json", "auth", "logout", "--all")
		r.laReqs = r.f.requestsSince(mark)
	}
	if !row.custom {
		r.checkSource()
		r.checkListed()
	}
	r.checkRules()
	if row.extra != nil {
		row.extra(t, r)
	}
}

// checkAfter repeats the first record's call after the change and the read.
func (r *ruleRun) checkAfter() {
	t, row := r.t, r.row
	if len(row.recs) == 0 || row.recs[0].other || row.want.after == "" {
		return
	}
	mark := r.f.mark()
	stdout, _, _ := runWithStdin(t, fillAll(r.f.fill, r.callFor(row.recs[0].kind)), "")
	reqs := r.f.requestsSince(mark)
	switch row.want.after {
	case "S":
		assert.Empty(t, reqs, "a record still served sends no request")
		assert.Contains(t, stdout, r.toks[0])
	case "M":
		assert.NotContains(t, stdout, r.toks[0], "a record no longer served is not returned")
	}
}

func (r *ruleRun) checkSource() {
	t, row := r.t, r.row
	src := row.want.source
	for _, tok := range r.checked() {
		switch {
		case strings.HasPrefix(src, "rec("):
			n, ok := itemsNamed(t, r.act, "notRevoked")[tok]
			require.True(t, ok, "%s is listed in the result: %s", tok, r.act)
			assert.Equal(t, row.world.name(strings.TrimSuffix(strings.TrimPrefix(src, "rec("), ")")), n["entry"])
			assert.Equal(t, "manual", n["retry"])
			assert.Empty(t, deletesOf(r.actReqs), "nothing is sent")
		case strings.HasPrefix(src, "DEL(") && strings.HasSuffix(src, "@LA"):
			assertDeleted(t, r.laReqs, tok)
			assert.Contains(t, itemsNamed(t, r.la, "revoked"), tok)
		case strings.HasPrefix(src, "DEL("):
			assertDeleted(t, r.actReqs, tok)
			assert.Contains(t, itemsNamed(t, r.act, "revoked"), tok)
		case src == "live":
			assert.Contains(t, r.ltKeys(r.lt), tok, "the record stays in the cache")
			assert.False(t, strings.HasPrefix(r.ltKeys(r.lt)[tok], config.KeptTokenKeyPrefix), "under its own key")
		case src == "kept":
			assert.True(t, strings.HasPrefix(r.ltKeys(r.lt)[tok], config.KeptTokenKeyPrefix), "kept under a kept key: %v", r.ltKeys(r.lt))
		case src == "moved":
			key := r.ltKeys(r.lt)[tok]
			require.True(t, strings.HasPrefix(key, config.KeptTokenKeyPrefix), "moved under a kept key: %v", r.ltKeys(r.lt))
			moved, ok := r.moved[key]
			require.True(t, ok, "%s is in tokens-not-in-use.yaml: %v", key, r.moved)
			assert.Equal(t, tok, moved.token)
			assert.Equal(t, row.want.reason, moved.reason, "the reason stored with %s", tok)
			i := slices.Index(r.toks, tok)
			removed, ok := errors.AsType[*config.CacheRecordRemovedError](r.readErrs[i])
			require.True(t, ok, "the plugin's read moved the record: %v", r.readErrs[i])
			assert.True(t, removed.Moved, "the plugin's read moved the record, not deleted it")
			assert.Equal(t, key, removed.Key)
		case src == "once":
			assert.Contains(t, itemsNamed(t, r.act, "notRevoked"), tok)
		}
	}
}

func (r *ruleRun) checkListed() {
	t, row := r.t, r.row
	listed := strings.Fields(row.want.listed)
	has := func(s string) bool { return slices.Contains(listed, s) }
	for _, tok := range r.checked() {
		inAct := r.act != "" && jsonHolds(t, r.act, tok)
		inLA := jsonHolds(t, r.la, tok)
		if !r.isLogoutAll() {
			assert.Equal(t, has("R"), inAct, "%s in the change's result (want %q): %s", tok, row.want.listed, r.act)
		}
		assert.Equal(t, has("St"), jsonHolds(t, r.status, tok), "%s in config status (want %q): %s", tok, row.want.listed, r.status)
		assert.Equal(t, has("LT"), jsonHolds(t, r.lt, tok), "%s in auth list-tokens (want %q): %s", tok, row.want.listed, r.lt)
		assert.Equal(t, has("LA"), inLA, "%s in logout --all (want %q): %s", tok, row.want.listed, r.la)
	}
}

// checkRules asserts the rules every row meets, whatever it wants.
func (r *ruleRun) checkRules() {
	t, row := r.t, r.row
	for _, tok := range r.checked() {
		if row.custom {
			// The record of the stub's server does not name the host the
			// misread URL reads as, as at every build; the rows of this form
			// assert only that nothing names or reaches that host.
			break
		}
		revoked := (r.act != "" && itemsNamed(t, r.act, "revoked")[tok] != nil) || itemsNamed(t, r.la, "revoked")[tok] != nil
		listed := itemsNamed(t, r.la, "notRevoked")[tok] != nil || (r.act != "" && itemsNamed(t, r.act, "notRevoked")[tok] != nil) ||
			jsonHolds(t, r.status, tok) || jsonHolds(t, r.lt, tok)
		if row.want.source != "once" {
			// Rule 1: a token is revoked, or listed in a source that holds it
			// until it is revoked.
			assert.True(t, revoked || listed, "%s is revoked or listed", tok)
		}
		if row.want.source != "once" && !revoked {
			// Until revoked: the token logout --all did not revoke is in its
			// notRevoked. With an entry, config status or auth list-tokens
			// still lists it after that run. A record no entry holds is deleted
			// by the run; the result names its token once, as a manual
			// revoke, and that is the only place it is named afterwards.
			n := itemsNamed(t, r.la, "notRevoked")[tok]
			require.NotNil(t, n, "a token logout --all did not revoke is in its notRevoked: %s", r.la)
			if entry, _ := n["entry"].(string); entry == "" {
				assert.Equal(t, "manual", n["retry"], "%s has no entry: its revoke is manual", tok)
				continue
			}
			status, tokens := r.run("-o", "json", "config", "status"), r.run("-o", "json", "auth", "list-tokens")
			assert.True(t, jsonHolds(t, status, tok) || jsonHolds(t, tokens, tok), "%s is still listed after logout --all", tok)
		}
		if r.isOwner(tok) && row.want.after == "S" {
			// An owner token that is still served is revoked by logout --all
			// with its own bearer, through an entry that records its owner.
			assertDeleted(t, r.laReqs, tok)
			assert.Contains(t, itemsNamed(t, r.la, "revoked"), tok, "an owner token is revoked by logout --all")
		}
		// Rule 2: a record still served is not deleted by a config change.
		if row.want.after == "S" && r.act != "" {
			// Compared with the key auth list-tokens showed and with the key the
			// record is stored under: a delete may show the key another way.
			var stored string
			for i, name := range r.toks {
				if name == tok {
					_, _, _, stored = r.recKey(row.recs[i])
				}
			}
			deleted, _ := jsonOf(t, r.act)["deletedCache"].([]any)
			for _, k := range deleted {
				assert.NotEqual(t, r.keys[tok], k, "%s is served and its record is not deleted", tok)
				assert.NotEqual(t, stored, k, "%s is served and its record is not deleted under its stored key", tok)
			}
		}
	}
	if row.world.x == canaryURLMisread {
		// The host read from the URL is not named, and no request goes to it.
		for _, out := range []string{r.act, r.la, r.status, r.lt} {
			for _, text := range outputTexts(t, withoutRunPath, strings.ReplaceAll(out, cacheListOwner, "owner")) {
				assert.NotRegexp(t, rulesMisreadHost, withoutPorts(text))
			}
		}
	}
}

func runRulesRow(t *testing.T, row ruleRow) {
	t.Helper()
	t.Run(row.id, func(t *testing.T) {
		r := &ruleRun{t: t, f: newRepairFixture(t), row: row}
		r.check()
	})
}

// TestCacheRecordsAcrossConfigChanges asserts, for each case of a config
// change against a kind of cached record, what the exec plugin serves before
// and after, where the token can still be revoked, and where it is listed,
// and that every token is revoked or listed, no record that is still served is
// deleted by a config change, and set-server-ca sends no DELETE and no
// bearer. A server record lists only plugin login entries ("plugins" of the
// row's world); every other entry of a row is a user entry, which no record of
// a call that names no entry lists. A record bound to no entry is in no
// entry's scope, and logout --all revokes its token through the trust of its
// server: a token that revoke cannot delete is named once, as a manual revoke. For a logout --all row the change and the later logout --all are the
// same run: its result is listed as LA. Not parallel: it sets the process
// environment.
//
// A row's id names its case: the change, the kind of cached record and, for
// the "misread" rows, the URL https://admin:1234/...@x, which reads as a host
// the operator never named; those rows assert that nothing names or reaches
// that host. A server record that lists x is changed only by a hand edit of x.
func TestCacheRecordsAcrossConfigChanges(t *testing.T) {
	deleteX := []string{"auth", "delete-profile", "x"}
	logoutAll := []string{"auth", "logout", "--all"}
	server := func(how string) ruleRec { return ruleRec{kind: "server", how: how} }
	// serverHand is a server record that lists two plugin login entries, which
	// a call with no terminal cannot make.
	serverHand := func(how string) ruleRec { return ruleRec{kind: "server", how: how, handFirst: true} }
	owner := func(how string) ruleRec { return ruleRec{kind: "owner", how: how} }
	own := func(how string) ruleRec { return ruleRec{kind: "own", how: how} }
	ownY := ruleRec{kind: "ownY", how: "call"}
	loginY := []string{"-o", "json", "auth", "login", "y", "--token-stdin"}
	// moved is what a row wants for a record a config change leaves not in
	// use: the plugin's next read moves it with reason, config status and
	// auth list-tokens list it, and logout --all revokes its token.
	moved := func(reason config.NotInUseReason) ruleWant {
		return ruleWant{before: "S", after: "M", source: "moved", reason: reason, listed: "St LT LA"}
	}
	// failedLogin is a login to y whose first config write after its
	// credential commit fails: the undo puts y's credential back and keeps
	// the cache binding id the login gave y.
	failedLogin := func(r *ruleRun) {
		committed, failed := false, false
		restoreWrites := config.SetAfterWriteHookForTest(func(what string) {
			if what == "credentials.yaml" {
				committed = true
			}
		})
		restoreSteps := config.SetPersistWriteHookForTest(func(step string) error {
			if committed && !failed && step != "rollback" {
				failed = true
				return errors.New("the config write failed")
			}
			return nil
		})
		_, _, code := runWithStdin(r.t, fillAll(r.f.fill, loginY), secretBearer+"\n")
		restoreSteps()
		restoreWrites()
		require.NotZero(r.t, code, "the login fails")
		require.True(r.t, failed, "a config write after the commit failed")
	}
	// lateWrite is a call that loaded the config before a login to y and
	// writes its record after it, bound to the cache binding ids of its load.
	lateWrite := func(r *ruleRun) {
		loaded, err := config.Load(config.FilePath(r.f.dir))
		require.NoError(r.t, err)
		r.f.run(r.t, secretBearer+"\n", loginY...)
		rec := r.row.recs[0]
		name, user, server, key := r.recKey(rec)
		secret := r.secrets[0]
		binding := config.CacheBindingForSeedOf(config.CanonicalDir(r.f.dir), loaded, name, server, rulesCluster, user, "").
			WithCreatedToken(&clierr.TokenRef{Kind: clierr.TokenKindExt, Name: r.toks[0]}, cacheListOwner)
		require.NoError(r.t, config.NewFileStore(r.f.dir).SetCachedCred(key, secret, time.Now().Add(time.Hour), name, server, rulesCluster, binding))
	}
	// refresh is the plugin's sign-in again for the entry y after the server
	// refused its login: the entry's cache binding id moves.
	refresh := func(r *ruleRun) {
		cfg, err := config.Load(config.FilePath(r.f.dir))
		require.NoError(r.t, err)
		name := r.row.world.name("y")
		e := cfg.Entry(name)
		require.NoError(r.t, config.AdvanceCacheBinding(&e))
		setEntry(cfg, name, e)
		require.NoError(r.t, cfg.Write())
	}
	// recordAuthConfig is the plugin's record of the auth config of a
	// sign-in on the entry y, which records the owner and had no auth config.
	recordAuthConfig := func(r *ruleRun) {
		cfg, err := config.Load(config.FilePath(r.f.dir))
		require.NoError(r.t, err)
		name := r.row.world.name("y")
		_, wrote := config.CacheBindingFor(config.CanonicalDir(r.f.dir), cfg, name).ReadFrom(config.NewFileStore(r.f.dir)).RecordAuthConfig(r.f.dir, name, rulesAuthConfig)
		require.True(r.t, wrote, "the auth config is recorded on %s", name)
	}
	rows := []ruleRow{
		{id: "set-server-ca, every kind", world: ruleWorld{owned: true, plugins: "y", entries: []ruleEntry{{"z", "{url}", cacheListOwner}}}, recs: []ruleRec{server("call"), owner("call"), {kind: "ownY", how: "call"}}, all: true,
			actFn: func(r *ruleRun) []string {
				// The same CA through a file: the command saves it as a path, so
				// the CA changes and nothing else does.
				path := filepath.Join(r.t.TempDir(), "ca.pem")
				require.NoError(r.t, os.WriteFile(path, []byte(r.f.fill("{pem}")), 0o600))
				return []string{"auth", "set-server-ca", "z", "--cacert", path}
			},
			extra: func(t *testing.T, r *ruleRun) {
				t.Helper()
				assert.Equal(t, []any{"z"}, jsonOf(t, r.act)["changed"], "the CA of z changed: %s", r.act)
			},
			want: ruleWant{before: "S", after: "S", source: "live", listed: "LT LA"}},
		{id: "delete-profile of x, server record bound to the usable entry", world: ruleWorld{x: rulesRawAt, owned: true, plugins: "y"}, recs: []ruleRec{server("call")}, act: deleteX,
			want: ruleWant{before: "S", after: "S", source: "live", listed: "LT LA"}},
		{id: "logout of x, kept record naming x", world: ruleWorld{x: rulesRawAt, owned: true, plugins: "xy"}, recs: []ruleRec{serverHand("kept")}, act: []string{"auth", "logout", "x"},
			want: ruleWant{before: "M", source: "DEL(y)", listed: "R"}},
		{id: "delete-profile of x, own credential, no usable entry", world: ruleWorld{x: rulesRawAt, login: true, noY: true}, recs: []ruleRec{own("call")}, act: deleteX,
			want: ruleWant{before: "M", source: "once", listed: "R"},
			extra: func(t *testing.T, r *ruleRun) {
				t.Helper()
				assert.True(t, jsonHolds(t, r.act, "delete token '"+r.toks[0]+"' --dry-run"), "the route that previews its delete is in the result: %s", r.act)
				assert.Empty(t, deletesOf(r.actReqs), "nothing is sent")
			}},
		{id: "delete-profile of x, own credential, usable entry", world: ruleWorld{x: rulesRawAt, login: true}, recs: []ruleRec{own("call")}, act: deleteX,
			want: ruleWant{before: "M", source: "DEL(y)", listed: "R"}},
		{id: "set-token-reuse, record naming an unusable entry", world: ruleWorld{x: rulesRawAt, owned: true, plugins: "xy"}, recs: []ruleRec{serverHand("earlier")}, act: []string{"config", "set-token-reuse", "off"},
			want: ruleWant{before: "M", after: "M", source: "live", listed: "LT LA"}},
		{id: "logout of the usable entry, kept record naming x", world: ruleWorld{x: rulesRawAt, owned: true, plugins: "xy"}, recs: []ruleRec{serverHand("kept")}, act: []string{"auth", "logout", "y"},
			want: ruleWant{before: "M", source: "DEL(y)", listed: "R"}},
		{id: "logout of x, own credential, no usable entry", world: ruleWorld{x: rulesRawAt, login: true, noY: true}, recs: []ruleRec{own("call")}, act: []string{"auth", "logout", "x"},
			want: ruleWant{before: "M", after: "M", source: "rec(x)", listed: "R St LA"}},
		{id: "logout of x, own credential, usable entry", world: ruleWorld{x: rulesRawAt, login: true}, recs: []ruleRec{own("call")}, act: []string{"auth", "logout", "x"},
			want: ruleWant{before: "M", source: "DEL(y)", listed: "R"}},
		{id: "logout of x, server record bound to the usable entry", world: ruleWorld{x: rulesRawAt, owned: true, plugins: "y"}, recs: []ruleRec{server("call")}, act: []string{"auth", "logout", "x"},
			want: ruleWant{before: "S", after: "S", source: "live", listed: "LT LA"}},
		{id: "logout of a user entry, empty list at its server", world: ruleWorld{x: rulesRawAt, owned: true}, recs: []ruleRec{serverHand("earlier")}, act: []string{"auth", "logout", "y"},
			want: ruleWant{before: "S", after: "S", source: "live", listed: "LT LA"},
			extra: func(t *testing.T, r *ruleRun) {
				t.Helper()
				// No entry's logout selects a record bound to no entry; the logout
				// names it in leftCache, by the key auth delete-token takes.
				assert.Equal(t, []any{r.keys[r.toks[0]]}, jsonOf(t, r.act)["leftCache"], "the logout lists the record it left: %s", r.act)
			}},
		{id: "logout --all, kept record naming x", world: ruleWorld{x: rulesRawAt, owned: true, xCA: true, plugins: "xy"}, recs: []ruleRec{serverHand("kept")}, act: logoutAll,
			want: ruleWant{before: "M", source: "DEL(y)", listed: "LA"}},
		{id: "logout --all, own credential, no usable entry", world: ruleWorld{x: rulesRawAt, login: true, noY: true}, recs: []ruleRec{own("call")}, act: logoutAll,
			want: ruleWant{before: "M", after: "M", source: "rec(x)", listed: "St LA"},
			extra: func(t *testing.T, r *ruleRun) {
				t.Helper()
				// Each run lists it again, and sends nothing.
				mark := r.f.mark()
				again := r.run("-o", "json", "auth", "logout", "--all")
				assert.Contains(t, itemsNamed(t, again, "notRevoked"), r.toks[0])
				assert.Empty(t, deletesOf(r.f.requestsSince(mark)))
			}},
		{id: "delete-token by name, earlier record naming x", world: ruleWorld{x: rulesRawAt, owned: true, xCA: true, plugins: "xy"}, recs: []ruleRec{serverHand("earlier")}, act: []string{"auth", "delete-token", "prod-cluster"},
			want: ruleWant{before: "M", source: "DEL(y)", listed: "R"}},
		{id: "delete-token by shown kept key", world: ruleWorld{x: rulesRawAt, owned: true, xCA: true, plugins: "xy"}, recs: []ruleRec{serverHand("kept")},
			actFn: func(r *ruleRun) []string { return []string{"auth", "delete-token", r.keys[r.toks[0]]} },
			want:  ruleWant{before: "M", source: "DEL(y)", listed: "R"}},
		{id: "hand edit makes x unusable, server record", world: ruleWorld{x: rulesRawAt, owned: true, plugins: "xy"}, recs: []ruleRec{serverHand("earlier")}, editAs: rulesRawAt,
			want: ruleWant{before: "S", after: "M", source: "live", listed: "LT LA"}},
		{id: "plugin write over a record naming an unusable entry, owner record", world: ruleWorld{x: rulesRawAt, owned: true}, recs: []ruleRec{owner("kept")},
			want: ruleWant{before: "M", after: "M", source: "kept", listed: "LT LA"}},
		{id: "plugin write over a record naming an unusable entry, server record", world: ruleWorld{x: rulesRawAt, owned: true, plugins: "xy"}, recs: []ruleRec{serverHand("kept")},
			want: ruleWant{before: "M", after: "M", source: "kept", listed: "LT LA"}},
		{id: "login again to y, own credential of y", recs: []ruleRec{ownY},
			act: []string{"auth", "login", "y", "--token-stdin"}, stdin: secretBearer + "\n", want: moved(config.NotInUseLogin)},
		{id: "login to y that fails after its commit, own credential of y", recs: []ruleRec{ownY}, change: failedLogin,
			want: moved(config.NotInUseLogin)},
		{id: "login of another profile of the owner, owner record", recs: []ruleRec{owner("call")},
			act: []string{"auth", "login", "z", "--url", "{url}", "--token-stdin"}, stdin: secretBearer + "\n", want: moved(config.NotInUseConfigChanged)},
		{id: "sign-in again for the plugin login entry, server record", world: ruleWorld{owned: true, plugins: "y"}, recs: []ruleRec{server("call")},
			change: refresh, want: moved(config.NotInUseLogin)},
		{id: "call that loaded before a login writes after it, own credential of y", recs: []ruleRec{ownY}, change: lateWrite,
			want: moved(config.NotInUseLogin)},
		{id: "set-token-reuse off, server record bound to the usable entry", world: ruleWorld{owned: true, plugins: "y"}, recs: []ruleRec{server("call")},
			act: []string{"config", "set-token-reuse", "off"}, want: moved(config.NotInUseTokenReuse)},
		{id: "login of a profile the call names, server record", world: ruleWorld{owned: true, plugins: "y"}, recs: []ruleRec{server("call")},
			act: []string{"auth", "login", "prod-cluster", "--url", "{url}", "--token-stdin"}, stdin: secretBearer + "\n", want: moved(config.NotInUseConfigChanged)},
		{id: "auth config recorded on the usable entry, owner record with an auth config",
			recs: []ruleRec{{kind: "ownerAuth", how: "hand"}}, change: recordAuthConfig,
			want: ruleWant{before: "L", source: "moved", reason: config.NotInUseAuthConfigRecorded, listed: "St LT LA"}},
		{id: "logout --all, kept records of one name at two servers", world: ruleWorld{x: rulesRawAt, owned: true, plugins: "xy"}, act: logoutAll, custom: true,
			recs: []ruleRec{{kind: "server", how: "kept", hand: true, sameName: true}, {kind: "server", how: "kept", other: true, sameName: true}},
			extra: func(t *testing.T, r *ruleRun) {
				t.Helper()
				// Two kept records of one kind and name, at two servers, are two
				// items. The token at the stub's server is sent through y (the
				// stub does not know it, so the answer is unconfirmed); the one at
				// the other server has no usable entry and is listed, and nothing
				// is sent for it.
				var items int
				for _, field := range []string{"revoked", "notRevoked"} {
					list, _ := jsonOf(t, r.la)[field].([]any)
					for _, n := range list {
						ref, _ := n.(map[string]any)["ref"].(map[string]any)
						if ref["name"] == "token-cch01" {
							items++
						}
					}
				}
				assert.Equal(t, 2, items, "one item for each kept record: %s", r.la)
				var sent int
				for _, q := range deletesOf(r.laReqs) {
					if strings.HasSuffix(q.Path, "/tokens/token-cch01") {
						sent++
					}
				}
				assert.Equal(t, 1, sent, "one DELETE: %v", r.laReqs)
			}},
		{id: "delete-profile of x, own credential, misread URL", world: ruleWorld{x: canaryURLMisread, login: true}, recs: []ruleRec{own("call")}, act: deleteX, custom: true},
		{id: "logout of x, own credential, misread URL", world: ruleWorld{x: canaryURLMisread, login: true}, recs: []ruleRec{own("call")}, act: []string{"auth", "logout", "x"}, custom: true},
		{id: "logout --all, kept record, misread URL", world: ruleWorld{x: canaryURLMisread, owned: true, xCA: true, plugins: "xy"}, recs: []ruleRec{serverHand("kept")}, act: logoutAll, custom: true},
		{id: "delete-token by name, misread URL", world: ruleWorld{x: canaryURLMisread, owned: true, plugins: "xy"}, recs: []ruleRec{serverHand("earlier")}, act: []string{"auth", "delete-token", "prod-cluster"}, custom: true},
	}
	for _, row := range rows {
		runRulesRow(t, row)
	}
}
