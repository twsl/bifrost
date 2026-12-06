// Package pluginlogs keeps a bounded, process-local record of log lines written
// by plugins. Built-in plugins receive the transport logger, so lines are
// attributed by prefix; edition plugins hand their logger to Wrap and every
// line is attributed to them.
package pluginlogs

import (
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
)

// DefaultLimit is the number of most recent lines kept per plugin.
const DefaultLimit = 500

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
	entries  map[string][]Entry
	prefixes []prefixRule
	limit    int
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
	return &Store{entries: make(map[string][]Entry), limit: limit}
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
func (s *Store) Add(plugin, level, message string) {
	if s == nil || plugin == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	entry := Entry{Plugin: plugin, Level: level, Message: message, Timestamp: time.Now()}
	lines := s.entries[plugin]
	if len(lines) >= s.limit {
		lines = append([]Entry(nil), lines[len(lines)-s.limit+1:]...)
	}
	s.entries[plugin] = append(lines, entry)
}

// Snapshot returns a deep copy of the captured lines, oldest first per plugin.
func (s *Store) Snapshot() map[string][]Entry {
	if s == nil {
		return map[string][]Entry{}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make(map[string][]Entry, len(s.entries))
	for plugin, lines := range s.entries {
		out[plugin] = append([]Entry(nil), lines...)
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
	for name := range s.entries {
		names = append(names, name)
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
}

// Wrap returns a logger that forwards to base and captures every line for
// plugin. Use it for an edition plugin whose logger the edition controls.
func Wrap(plugin string, base schemas.Logger) schemas.Logger {
	return &captureLogger{base: base, store: defaultStore, plugin: plugin}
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

func (l *captureLogger) record(level schemas.LogLevel, msg string, args ...any) {
	if l.store == nil {
		return
	}
	message := fmt.Sprintf(msg, args...)
	plugin := l.plugin
	if plugin == "" {
		plugin = l.store.pluginForMessage(message)
	}
	if plugin == "" {
		return
	}
	l.store.Add(plugin, string(level), message)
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
	l.record(schemas.LogLevelError, msg, args...)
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
