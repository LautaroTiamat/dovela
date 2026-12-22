package dovela

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/LautaroTiamat/dovela/env"
)

// minKeyRefresh is the shortest interval of withAPIKeyFiles and
// WithAPIKeyRevocations.
const minKeyRefresh = time.Second

// Revocation lists: how often they are fetched by default, and how long a
// fetch may take when the server is built and afterwards.
const (
	defaultRevocationRefresh = 10 * time.Second
	revocationStartTimeout   = 2 * time.Second
	revocationTimeout        = 5 * time.Second
)

// withAPIKeyFiles reads the API keys from files and applies their changes
// without a restart: keys are added, rotated and removed by rewriting the
// files (a Docker or Kubernetes secret). keysFile holds keys of withAPIKeys,
// comma separated, as API_KEYS_FILE does; namedKeysFile holds named keys, one
// entry name|scopes|expiry|key per line, as API_KEYS_NAMED_FILE does. Either
// may be empty: that list keeps the keys given in code. Settings.Options adds
// this option for API_KEYS_RELOAD.
//
// New reads the files in place of the keys of withAPIKeys and
// withNamedAPIKeys for the lists they hold, and fails if they cannot be read
// or break a rule of those options. Afterwards, when a request presents an
// API key, the files are checked at most once per interval (at least one
// second): when one changed (its contents, through symbolic
// links, so the swap of a Kubernetes secret volume counts), both are read and
// checked again with the same rules, and the new keys replace the old ones at
// once, for every later request. If they cannot be read, break a rule, equal
// the docs access key or hold no key at all, the server keeps its keys and
// logs an error that names no key; that version of the files is not tried
// again. Expiry and easy-to-guess warnings are logged again after a reload.
//
// A reload cannot give API keys to endpoints that started without any.
func withAPIKeyFiles(keysFile, namedKeysFile string, interval time.Duration) Option {
	return func(s *settings) {
		switch {
		case keysFile == "" && namedKeysFile == "":
			s.errs = append(s.errs, errors.New("dovela: API_KEYS_RELOAD needs API_KEYS_FILE, API_KEYS_NAMED_FILE, or both"))
		case interval < minKeyRefresh:
			s.errs = append(s.errs, errors.New("dovela: API_KEYS_RELOAD must be at least 1s"))
		default:
			s.keysFile, s.namedKeysFile, s.keyReload = keysFile, namedKeysFile, interval
		}
	}
}

// keyLists are the keys of both lists, as withAPIKeys and withNamedAPIKeys
// leave them in settings.
type keyLists struct {
	apiKeys   [][sha256.Size]byte
	weakKeys  []int
	namedKeys []namedKey
}

// keyReloader reloads the keys of withAPIKeyFiles when their files change.
// Like certReloader, it checks the files when a request needs the keys, at
// most once per interval: an idle server does no work, a busy one reads the
// files once per interval, and a server used only through Invoke reloads too.
type keyReloader struct {
	keysFile, namedFile string
	every               time.Duration
	log                 *slog.Logger
	// The lists given in code, kept for the files that do not replace them,
	// and the digest of the docs access key (nil without one), which no API
	// key may equal.
	base    keyLists
	docsKey *[sha256.Size]byte

	next atomic.Int64 // Unix nanoseconds of the next check

	mu     sync.Mutex // guards what follows, during a reload
	stamps [2]fileStamp
	warned time.Time // when a failure to read the files was last logged
}

// keyFiles are the contents of both files, read once: what is checked for
// changes is what gets loaded.
type keyFiles struct {
	keys, named []byte
	stamps      [2]fileStamp // the zero one for a file that is not configured
}

// loadKeyFiles reads the files of withAPIKeyFiles in place of the lists of
// withAPIKeys and withNamedAPIKeys, and returns their reloader: nil without
// withAPIKeyFiles or when the files cannot be used, which is added to s.errs.
func (s *settings) loadKeyFiles() *keyReloader {
	if s.keyReload <= 0 {
		return nil
	}
	r := &keyReloader{
		keysFile: s.keysFile, namedFile: s.namedKeysFile, every: s.keyReload, log: s.logger,
		base: keyLists{apiKeys: s.apiKeys, weakKeys: s.weakKeys, namedKeys: s.namedKeys},
	}
	if s.docs != nil && s.docs.AccessKey != "" {
		d := sha256.Sum256([]byte(s.docs.AccessKey))
		r.docsKey = &d
	}
	f, err := r.read()
	var l keyLists
	if err == nil {
		l, err = r.load(f)
	}
	if err != nil {
		s.errs = append(s.errs, fmt.Errorf("dovela: API key files: %w", err))
		return nil
	}
	s.apiKeys, s.weakKeys, s.namedKeys = l.apiKeys, l.weakKeys, l.namedKeys
	r.stamps = f.stamps
	r.next.Store(time.Now().Add(r.every).UnixNano())
	return r
}

// read returns the contents of the files. It follows symbolic links.
func (r *keyReloader) read() (f keyFiles, err error) {
	if r.keysFile != "" {
		if f.keys, err = os.ReadFile(r.keysFile); err != nil {
			return keyFiles{}, err
		}
		f.stamps[0] = stampOfBytes(f.keys)
	}
	if r.namedFile != "" {
		if f.named, err = os.ReadFile(r.namedFile); err != nil {
			return keyFiles{}, err
		}
		f.stamps[1] = stampOfBytes(f.named)
	}
	return f, nil
}

// load reads the keys of f as package env reads API_KEYS_FILE and
// API_KEYS_NAMED_FILE, and checks them with the rules of New. Its errors
// never hold a key.
func (r *keyReloader) load(f keyFiles) (keyLists, error) {
	var v struct {
		Keys  []string `env:"API_KEYS" secret:"true"`
		Named []string `env:"API_KEYS_NAMED" secret:"true"`
	}
	files := map[string][]byte{}
	if r.keysFile != "" {
		files["API_KEYS_FILE"] = f.keys
	}
	if r.namedFile != "" {
		files["API_KEYS_NAMED_FILE"] = f.named
	}
	lookup := func(name string) (string, bool) { _, ok := files[name]; return name, ok }
	if err := env.Load(&v, env.WithLookup(lookup), env.WithReadFile(func(name string) ([]byte, error) { return files[name], nil })); err != nil {
		return keyLists{}, err
	}
	st := settings{apiKeys: r.base.apiKeys, weakKeys: r.base.weakKeys, namedKeys: r.base.namedKeys}
	if r.keysFile != "" {
		withAPIKeys(v.Keys...)(&st)
	}
	if r.namedFile != "" {
		withNamedKeySpecs(v.Named)(&st)
	}
	if err := checkKeyLists(&st); err != nil {
		st.errs = append(st.errs, err)
	}
	if d := r.docsKey; d != nil && (slices.Contains(st.apiKeys, *d) || slices.ContainsFunc(st.namedKeys, func(k namedKey) bool { return k.digest == *d })) {
		st.errs = append(st.errs, errors.New("dovela: an API key equals the docs access key; they must differ"))
	}
	if err := errors.Join(st.errs...); err != nil {
		return keyLists{}, err
	}
	return keyLists{apiKeys: st.apiKeys, weakKeys: st.weakKeys, namedKeys: st.namedKeys}, nil
}

// poll reloads the keys of s when the interval has passed since the last
// check. One request checks; the others go on with the current keys.
func (r *keyReloader) poll(s *Server) {
	now := time.Now().UnixNano()
	if n := r.next.Load(); now >= n && r.next.CompareAndSwap(n, now+int64(r.every)) {
		r.reload(s)
	}
}

// reload loads the files again if either changed, and swaps in the new keys.
func (r *keyReloader) reload(s *Server) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f, err := r.read()
	if err != nil {
		// A file missing for a moment (being replaced) is common: logged at
		// most once a minute, and checked again at the next interval.
		if now := time.Now(); now.Sub(r.warned) >= time.Minute {
			r.warned = now
			r.log.Error("dovela: checking the API key files failed; the current keys stay in use", "error", err.Error())
		}
		return
	}
	if f.stamps == r.stamps {
		return
	}
	// A version that fails is reported once, and read again when it changes.
	r.stamps = f.stamps
	l, err := r.load(f)
	if err == nil && len(l.apiKeys)+len(l.namedKeys) == 0 {
		err = errors.New("dovela: the API key files hold no key")
	}
	if err != nil {
		r.log.Error("dovela: reloading the API keys failed; the current keys stay in use", "error", err.Error())
		return
	}
	next := keyTable(l.apiKeys, l.namedKeys)
	added, removed, changed := keyChanges(s.keyring.Swap(next), next)
	r.log.Info("dovela: API keys reloaded", "keys", len(l.apiKeys), "named_keys", len(l.namedKeys),
		"added", someNames(added), "removed", someNames(removed), "changed", someNames(changed))
	keyWarnings(r.log, l.weakKeys, l.namedKeys)
}

// keyChanges compares the named keys of two tables: the names added, removed,
// and kept with another key.
func keyChanges(old, cur *keyring) (added, removed, changed []string) {
	before := map[string][sha256.Size]byte{}
	for _, k := range old.keys {
		if k.name != "" {
			before[k.name] = k.digest
		}
	}
	for _, k := range cur.keys {
		if k.name == "" {
			continue
		}
		d, ok := before[k.name]
		switch {
		case !ok:
			added = append(added, k.name)
		case d != k.digest:
			changed = append(changed, k.name)
		}
		delete(before, k.name)
	}
	for n := range before {
		removed = append(removed, n)
	}
	return added, removed, changed
}

// APIKeyRevocations lists the named API keys that are revoked, from a store
// that the replicas of a service share, so that a leaked key stops working
// everywhere without a restart. contrib/redisdovela keeps the list in Redis
// (REDIS_APIKEY_REVOCATION).
type APIKeyRevocations interface {
	// Revoked returns the names (the first field of API_KEYS_NAMED) of the revoked keys. Names
	// that no key has are ignored. It must return by the deadline of ctx,
	// and a bounded list.
	Revoked(ctx context.Context) ([]string, error)
}

// WithAPIKeyRevocations refuses the named API keys that src lists as revoked:
// a revoked key is answered 401 invalid_api_key exactly like an unknown key,
// after the same comparison with every key, and the access log says
// "revoked API key apikey:<name>". Only named keys (API_KEYS_NAMED) can be
// revoked; remove a key of API_KEYS from its list instead.
//
// The list is fetched when the server is built (for at most two seconds),
// then every refresh (0 means 10s, otherwise at least 1s) in the background
// while ListenAndServe or Serve runs, and, for a server used only through
// Invoke, when a request presents a key and the list is due. Requests never
// wait for it: a revocation takes effect within refresh. When a fetch fails,
// the last list fetched stays in use and the failure is logged at most once a
// minute; until a fetch succeeds, no key is revoked (the server fails open,
// so that an outage of the store does not lock every caller out).
func WithAPIKeyRevocations(src APIKeyRevocations, refresh time.Duration) Option {
	return func(s *settings) {
		switch {
		case src == nil:
			s.errs = append(s.errs, errors.New("dovela: WithAPIKeyRevocations requires a source"))
		case refresh != 0 && refresh < minKeyRefresh:
			s.errs = append(s.errs, errors.New("dovela: WithAPIKeyRevocations needs a refresh of at least 1s (0 is 10s)"))
		default:
			if refresh == 0 {
				refresh = defaultRevocationRefresh
			}
			s.revocations, s.revocationRefresh = src, refresh
		}
	}
}

// revocationList keeps the last list of WithAPIKeyRevocations.
type revocationList struct {
	src   APIKeyRevocations
	every time.Duration
	log   *slog.Logger

	names  atomic.Pointer[map[string]struct{}] // nil until a fetch succeeds
	next   atomic.Int64                        // Unix nanoseconds when a fetch is due
	busy   atomic.Bool                         // a fetch is running
	warned atomic.Int64                        // Unix nanoseconds of the last failure logged
}

func (s *settings) newRevocationList() *revocationList {
	if s.revocations == nil {
		return nil
	}
	return &revocationList{src: s.revocations, every: s.revocationRefresh, log: s.logger}
}

// revoked reports whether the named key name is revoked. Keys of withAPIKeys
// (no name) never are.
func (r *revocationList) revoked(name string) bool {
	if name == "" {
		return false
	}
	m := r.names.Load()
	if m == nil {
		return false
	}
	_, ok := (*m)[name]
	return ok
}

// due starts a fetch in the background when one is due and none is running.
// While the server serves, run keeps the list fresh and this does nothing;
// it serves the servers used only through Invoke.
func (r *revocationList) due() {
	if time.Now().UnixNano() < r.next.Load() || !r.busy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer r.busy.Store(false)
		r.fetch(context.Background(), revocationTimeout)
	}()
}

// run fetches the list every interval until the returned function is called,
// which waits for a fetch in progress (at most revocationTimeout).
func (r *revocationList) run(ctx context.Context) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(r.every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if r.busy.CompareAndSwap(false, true) {
					r.fetch(ctx, revocationTimeout)
					r.busy.Store(false)
				}
			}
		}
	}()
	return func() {
		cancel()
		select {
		case <-done:
		case <-time.After(revocationTimeout):
		}
	}
}

// fetch replaces the list with a new one from the source; on failure the
// last one stays.
func (r *revocationList) fetch(ctx context.Context, timeout time.Duration) {
	r.next.Store(time.Now().Add(r.every).UnixNano())
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	names, err := r.call(ctx)
	if err != nil {
		if errors.Is(ctx.Err(), context.Canceled) {
			return // the server stopped
		}
		if now, last := time.Now().UnixNano(), r.warned.Load(); now-last >= int64(time.Minute) && r.warned.CompareAndSwap(last, now) {
			msg := "dovela: fetching the revoked API keys failed; the last list fetched stays in use"
			if r.names.Load() == nil {
				msg = "dovela: fetching the revoked API keys failed; no key is revoked until a fetch succeeds"
			}
			r.log.Error(msg, "error", err.Error())
		}
		return
	}
	set := make(map[string]struct{}, len(names))
	for _, n := range names {
		if validKeyName(n) {
			set[n] = struct{}{}
		}
	}
	r.logChanges(r.names.Swap(&set), set)
}

// call is src.Revoked, with a panic turned into an error: it runs in the
// background, where a panic would end the process.
func (r *revocationList) call(ctx context.Context) (names []string, err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("dovela: APIKeyRevocations.Revoked panicked: %v", v)
		}
	}()
	return r.src.Revoked(ctx)
}

// logChanges logs the names revoked and restored since the last list, and
// the first list.
func (r *revocationList) logChanges(old *map[string]struct{}, cur map[string]struct{}) {
	var revoked, restored []string
	for n := range cur {
		if old == nil {
			revoked = append(revoked, n)
		} else if _, ok := (*old)[n]; !ok {
			revoked = append(revoked, n)
		}
	}
	if old != nil {
		for n := range *old {
			if _, ok := cur[n]; !ok {
				restored = append(restored, n)
			}
		}
		if len(revoked) == 0 && len(restored) == 0 {
			return
		}
	}
	r.log.Info("dovela: revoked API keys updated", "revoked", len(cur), "newly_revoked", someNames(revoked), "restored", someNames(restored))
}

// someNames sorts names and keeps the first 20, for a log record of bounded
// size. No names is an empty list, which logs as [] rather than null.
func someNames(names []string) []string {
	const most = 20
	if len(names) == 0 {
		return []string{}
	}
	slices.Sort(names)
	if len(names) > most {
		names = append(names[:most:most], "… "+strconv.Itoa(len(names)-most)+" more")
	}
	return names
}

// rotationWarnings logs the settings of key files and revocations that do
// nothing.
func (s *Server) rotationWarnings() {
	st := &s.settings
	if st.keyReloadUnused {
		st.logger.Warn("dovela: API_KEYS_RELOAD is set, but the API keys come from environment variables, which cannot change while the service runs; name files with API_KEYS_FILE or API_KEYS_NAMED_FILE")
	}
	if s.revocations != nil && len(st.namedKeys) == 0 && (s.keyFiles == nil || s.keyFiles.namedFile == "") {
		st.logger.Warn("dovela: API key revocations are on, but there are no named API keys: only named keys (API_KEYS_NAMED) can be revoked")
	}
}
