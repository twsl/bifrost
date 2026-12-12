// Package pluginlogs keeps a bounded, process-local record of log lines written
// by plugins. Built-in plugins receive the transport logger, so lines are
// attributed by prefix; edition plugins hand their logger to Wrap and every
// line is attributed to them.
//
// Bounds: each plugin keeps at most DefaultLimit (500) lines in a fixed-size
// ring buffer, and each captured message is truncated to at most
// MaxMessageBytes (4096) bytes on a rune boundary. One plugin therefore
// retains at most ~500*4096 bytes of message text plus fixed per-entry
// overhead, and the plugin count is bounded by the prefixes and plugin names
// registered with the store. Capture is in-memory only and never persisted.
package pluginlogs

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/maximhq/bifrost/core/schemas"
)

// DefaultLimit is the number of most recent lines kept per plugin.
const DefaultLimit = 500

// MaxMessageBytes is the maximum number of bytes of a captured message that
// are retained. Longer messages are truncated on a rune boundary, so a stored
// message is never longer than this and never ends mid-rune.
const MaxMessageBytes = 4096

// Entry is one captured log line.
type Entry struct {
	Plugin    string    `json:"plugin"`
	Level     string    `json:"level"`
	Message   string    `json:"message"`
	Timestamp time.Time `json:"timestamp"`
}

type prefixRule struct {
	prefix string
	plugin string
}

// Store holds captured lines keyed by plugin name. A single mutex guards both
// the lines and the attribution rules, so a read sees a consistent snapshot.
type Store struct {
	mu       sync.RWMutex
	entries  map[string]*ringBuffer
	prefixes []prefixRule
	limit    int
}

// ringBuffer is a fixed-size circular buffer of entries. Adding a line at
// steady state (buffer full) overwrites the oldest entry in O(1); the buffer
// never grows past its capacity.
type ringBuffer struct {
	buf   []Entry
	head  int // index of the oldest entry when count > 0
	count int
}

func newRingBuffer(limit int) *ringBuffer {
	return &ringBuffer{buf: make([]Entry, limit)}
}

// add records entry, overwriting the oldest entry when the buffer is full.
func (r *ringBuffer) add(entry Entry) {
	if r.count < len(r.buf) {
		r.buf[(r.head+r.count)%len(r.buf)] = entry
		r.count++
		return
	}
	r.buf[r.head] = entry
	r.head++
	if r.head == len(r.buf) {
		r.head = 0
	}
}

// snapshot returns the entries oldest first. The caller must hold the store
// lock (read or write).
func (r *ringBuffer) snapshot() []Entry {
	out := make([]Entry, r.count)
	if r.head+r.count <= len(r.buf) {
		copy(out, r.buf[r.head:r.head+r.count])
		return out
	}
	n := copy(out, r.buf[r.head:])
	copy(out[n:], r.buf[:r.count-n])
	return out
}

// truncateMessage cuts msg to at most MaxMessageBytes bytes, backing off to a
// rune boundary so the result stays valid UTF-8.
func truncateMessage(msg string) string {
	if len(msg) <= MaxMessageBytes {
		return msg
	}
	cut := msg[:MaxMessageBytes]
	for len(cut) > 0 {
		r, size := utf8.DecodeLastRuneInString(cut)
		if r != utf8.RuneError || size > 1 {
			break
		}
		// The cut landed inside a rune (or on an invalid byte): drop the
		// partial trailing bytes and re-check the new last rune.
		cut = cut[:len(cut)-size]
	}
	return cut
}

var (
	defaultOnce  sync.Once
	defaultStore *Store
)

// New builds an empty store. A non-positive limit uses DefaultLimit.
func New(limit int) *Store {
	if limit <= 0 {
		limit = DefaultLimit
	}
	return &Store{entries: make(map[string]*ringBuffer), limit: limit}
}

// Default returns the process-wide store. Configure installs it once at boot.
func Default() *Store {
	return defaultStore
}

// Configure installs the process-wide store. Later calls are no-ops so a test
// or a second composition root cannot swap the store a plugin already holds.
func Configure(s *Store) {
	if s == nil {
		return
	}
	defaultOnce.Do(func() { defaultStore = s })
}

// RegisterPrefix attributes lines whose formatted message starts with prefix
// to plugin. Rules are checked in registration order, so register the most
// specific prefix first.
func (s *Store) RegisterPrefix(prefix, plugin string) {
	if s == nil || prefix == "" || plugin == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prefixes = append(s.prefixes, prefixRule{prefix: prefix, plugin: plugin})
}

// Add records one line for plugin, dropping the oldest lines past the limit.
// The message is truncated to MaxMessageBytes. At steady state (the plugin's
// ring buffer is full) the add overwrites the oldest entry in place, so it
// does not copy the retained lines.
func (s *Store) Add(plugin, level, message string) {
	if s == nil || plugin == "" {
		return
	}
	message = truncateMessage(message)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limit <= 0 {
		s.limit = DefaultLimit
	}
	ring := s.entries[plugin]
	if ring == nil {
		ring = newRingBuffer(s.limit)
		s.entries[plugin] = ring
	}
	ring.add(Entry{Plugin: plugin, Level: level, Message: message, Timestamp: time.Now()})
}

// Snapshot returns a deep copy of the captured lines, oldest first per plugin.
func (s *Store) Snapshot() map[string][]Entry {
	if s == nil {
		return map[string][]Entry{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string][]Entry, len(s.entries))
	for plugin, ring := range s.entries {
		out[plugin] = ring.snapshot()
	}
	return out
}

// Plugins returns the names of plugins with at least one captured line, sorted.
func (s *Store) Plugins() []string {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	names := make([]string, 0, len(s.entries))
	for name, ring := range s.entries {
		if ring.count > 0 {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

// pluginForMessage resolves a line's plugin from the registered prefixes.
func (s *Store) pluginForMessage(message string) string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, rule := range s.prefixes {
		if strings.HasPrefix(message, rule.prefix) {
			return rule.plugin
		}
	}
	return ""
}

// captureLogger forwards every call to base and records the formatted line.
type captureLogger struct {
	base   schemas.Logger
	store  *Store
	plugin string
	// lazyStore is set by Wrap when no default store existed at wrap time:
	// the logger then resolves Default() on each record, so wrapping before
	// Configure still captures once Configure installs the store. Until
	// then lines are forwarded but not captured.
	lazyStore bool
}

// resolvedStore returns the store this logger captures into, resolving the
// process-wide default at record time for a lazily wrapped logger.
func (l *captureLogger) resolvedStore() *Store {
	if l.store != nil {
		return l.store
	}
	if l.lazyStore {
		return Default()
	}
	return nil
}

// Wrap returns a logger that forwards to base and captures every line for
// plugin. Use it for an edition plugin whose logger the edition controls.
//
// The process-wide store is bound at wrap time when one is already
// configured. When Wrap runs before Configure, the logger instead resolves
// the default store lazily on each record, so it starts capturing as soon as
// Configure installs one; lines logged before that are forwarded only.
func Wrap(plugin string, base schemas.Logger) schemas.Logger {
	if defaultStore != nil {
		return &captureLogger{base: base, store: defaultStore, plugin: plugin}
	}
	return &captureLogger{base: base, plugin: plugin, lazyStore: true}
}

// WrapWith returns a logger that captures into the given store. It is the
// injectable form used by tests and by boot code that holds a store handle.
func WrapWith(plugin string, base schemas.Logger, store *Store) schemas.Logger {
	return &captureLogger{base: base, store: store, plugin: plugin}
}

// PrefixLogger returns a logger that forwards to base and captures only lines
// matching a registered prefix. It is installed as the transport logger so
// built-in plugins are observed without editing the transport.
func PrefixLogger(base schemas.Logger, store *Store) schemas.Logger {
	return &captureLogger{base: base, store: store}
}

// logLevelFatal is the level captured for Fatal calls. schemas defines no
// fatal constant, and Fatal lines must not be recorded as "error".
const logLevelFatal schemas.LogLevel = "fatal"

// record captures the line when it is attributable to a plugin.
//
// Fast path: with no format args the raw msg is used as-is — attribution is a
// prefix check on msg itself and the stored message is msg, with no Sprintf
// at all. That keeps the global transport logger (PrefixLogger) cheap for
// the overwhelmingly common no-args line that matches no prefix: one prefix
// scan and no formatting. With args the line must be formatted before its
// prefix can be checked, because a directive may itself produce the matched
// prefix; that Sprintf cost is accepted and documented here rather than
// pre-checked against the raw format string, which could both miss matches
// and invent them.
func (l *captureLogger) record(level schemas.LogLevel, msg string, args ...any) {
	store := l.resolvedStore()
	if store == nil {
		return
	}
	if l.plugin != "" {
		message := msg
		if len(args) > 0 {
			message = fmt.Sprintf(msg, args...)
		}
		store.Add(l.plugin, string(level), message)
		return
	}
	if len(args) == 0 {
		if plugin := store.pluginForMessage(msg); plugin != "" {
			store.Add(plugin, string(level), msg)
		}
		return
	}
	message := fmt.Sprintf(msg, args...)
	if plugin := store.pluginForMessage(message); plugin != "" {
		store.Add(plugin, string(level), message)
	}
}

func (l *captureLogger) Debug(msg string, args ...any) {
	l.record(schemas.LogLevelDebug, msg, args...)
	if l.base != nil {
		l.base.Debug(msg, args...)
	}
}

func (l *captureLogger) Info(msg string, args ...any) {
	l.record(schemas.LogLevelInfo, msg, args...)
	if l.base != nil {
		l.base.Info(msg, args...)
	}
}

func (l *captureLogger) Warn(msg string, args ...any) {
	l.record(schemas.LogLevelWarn, msg, args...)
	if l.base != nil {
		l.base.Warn(msg, args...)
	}
}

func (l *captureLogger) Error(msg string, args ...any) {
	l.record(schemas.LogLevelError, msg, args...)
	if l.base != nil {
		l.base.Error(msg, args...)
	}
}

func (l *captureLogger) Fatal(msg string, args ...any) {
	l.record(logLevelFatal, msg, args...)
	if l.base != nil {
		l.base.Fatal(msg, args...)
	}
}

func (l *captureLogger) SetLevel(level schemas.LogLevel) {
	if l.base != nil {
		l.base.SetLevel(level)
	}
}

func (l *captureLogger) SetOutputType(outputType schemas.LoggerOutputType) {
	if l.base != nil {
		l.base.SetOutputType(outputType)
	}
}

func (l *captureLogger) LogHTTPRequest(level schemas.LogLevel, msg string) schemas.LogEventBuilder {
	if l.base != nil {
		return l.base.LogHTTPRequest(level, msg)
	}
	return schemas.NoopLogEvent
}
