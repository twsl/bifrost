package pluginlogs

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type recordingLogger struct {
	lines []string
}

func (l *recordingLogger) Debug(msg string, args ...any) { l.lines = append(l.lines, msg) }
func (l *recordingLogger) Info(msg string, args ...any)  { l.lines = append(l.lines, msg) }
func (l *recordingLogger) Warn(msg string, args ...any)  { l.lines = append(l.lines, msg) }
func (l *recordingLogger) Error(msg string, args ...any) { l.lines = append(l.lines, msg) }
func (l *recordingLogger) Fatal(msg string, args ...any) { l.lines = append(l.lines, msg) }
func (l *recordingLogger) SetLevel(schemas.LogLevel)     {}
func (l *recordingLogger) SetOutputType(schemas.LoggerOutputType) {
}
func (l *recordingLogger) LogHTTPRequest(schemas.LogLevel, string) schemas.LogEventBuilder {
	return schemas.NoopLogEvent
}

func TestStoreKeepsOnlyTheMostRecentLines(t *testing.T) {
	s := New(3)
	for i := 0; i < 5; i++ {
		s.Add("governance", "info", "line")
	}
	lines := s.Snapshot()["governance"]
	require.Len(t, lines, 3)
	for _, line := range lines {
		assert.Equal(t, "line", line.Message)
	}
}

func TestSnapshotIsACopy(t *testing.T) {
	s := New(10)
	s.Add("governance", "info", "first")
	snapshot := s.Snapshot()
	snapshot["governance"][0].Message = "changed"
	assert.Equal(t, "first", s.Snapshot()["governance"][0].Message)
}

func TestWrapCapturesEveryLevelAndForwards(t *testing.T) {
	s := New(10)
	base := &recordingLogger{}
	logger := WrapWith("circuit-breaker", base, s)

	logger.Debug("debug %d", 1)
	logger.Info("info %s", "two")
	logger.Warn("warn")
	logger.Error("error")

	lines := s.Snapshot()["circuit-breaker"]
	require.Len(t, lines, 4)
	assert.Equal(t, []string{"debug 1", "info two", "warn", "error"}, []string{
		lines[0].Message, lines[1].Message, lines[2].Message, lines[3].Message,
	})
	assert.Equal(t, []string{"debug %d", "info %s", "warn", "error"}, base.lines)
	assert.Equal(t, "debug", lines[0].Level)
}

func TestPrefixLoggerAttributesOnlyMatchingLines(t *testing.T) {
	s := New(10)
	s.RegisterPrefix("models.dev pricing sync:", "models-dev-pricing")
	logger := PrefixLogger(&recordingLogger{}, s)

	logger.Info("models.dev pricing sync: 1 created")
	logger.Warn("unrelated gateway line")

	lines := s.Snapshot()
	require.Len(t, lines, 1)
	require.Len(t, lines["models-dev-pricing"], 1)
	assert.Equal(t, "models.dev pricing sync: 1 created", lines["models-dev-pricing"][0].Message)
	assert.Equal(t, []string{"models-dev-pricing"}, s.Plugins())
}

func TestEmptyStoreSnapshotsWithoutEntries(t *testing.T) {
	assert.Empty(t, New(1).Snapshot())
	assert.Empty(t, (*Store)(nil).Snapshot())
}

func TestStoreSteadyStateKeepsLastLinesInOrder(t *testing.T) {
	s := New(DefaultLimit)
	const extra = 100
	for i := 0; i < DefaultLimit+extra; i++ {
		s.Add("governance", "info", fmt.Sprintf("line-%04d", i))
	}
	lines := s.Snapshot()["governance"]
	require.Len(t, lines, DefaultLimit)
	for j, line := range lines {
		assert.Equal(t, fmt.Sprintf("line-%04d", extra+j), line.Message, "entry %d", j)
		assert.Equal(t, "governance", line.Plugin)
		assert.Equal(t, "info", line.Level)
	}

	// A small ring wrapped several times over keeps the last lines in order.
	small := New(3)
	for i := 0; i < 10; i++ {
		small.Add("p", "info", fmt.Sprintf("line-%d", i))
	}
	require.Equal(t, []string{"line-7", "line-8", "line-9"}, messagesOf(small.Snapshot()["p"]))
}

func messagesOf(entries []Entry) []string {
	out := make([]string, len(entries))
	for i, entry := range entries {
		out[i] = entry.Message
	}
	return out
}

func TestAddTruncatesOversizeMessageOnRuneBoundary(t *testing.T) {
	s := New(10)

	s.Add("ascii", "info", strings.Repeat("x", 10000))
	ascii := s.Snapshot()["ascii"]
	require.Len(t, ascii, 1)
	assert.Equal(t, strings.Repeat("x", MaxMessageBytes), ascii[0].Message)
	assert.LessOrEqual(t, len(ascii[0].Message), MaxMessageBytes)

	// A two-byte rune straddling the limit is dropped whole, not split.
	s.Add("two-byte", "info", strings.Repeat("a", MaxMessageBytes-1)+"é"+strings.Repeat("b", 100))
	twoByte := s.Snapshot()["two-byte"]
	require.Len(t, twoByte, 1)
	assert.Equal(t, strings.Repeat("a", MaxMessageBytes-1), twoByte[0].Message)
	assert.True(t, utf8.ValidString(twoByte[0].Message))

	// A three-byte rune straddling the limit is dropped whole as well.
	s.Add("three-byte", "info", strings.Repeat("a", MaxMessageBytes-2)+"€"+strings.Repeat("b", 100))
	threeByte := s.Snapshot()["three-byte"]
	require.Len(t, threeByte, 1)
	assert.Equal(t, strings.Repeat("a", MaxMessageBytes-2), threeByte[0].Message)
	assert.True(t, utf8.ValidString(threeByte[0].Message))

	// Messages at or under the limit are stored unchanged.
	s.Add("exact", "info", strings.Repeat("y", MaxMessageBytes))
	assert.Equal(t, strings.Repeat("y", MaxMessageBytes), s.Snapshot()["exact"][0].Message)
	s.Add("short", "info", "short")
	assert.Equal(t, "short", s.Snapshot()["short"][0].Message)
}

func TestNoArgsPrefixFastPathEquivalence(t *testing.T) {
	s := New(10)
	s.RegisterPrefix("models.dev pricing sync:", "models-dev-pricing")
	base := &recordingLogger{}
	logger := PrefixLogger(base, s)

	// No args: the raw message is prefix-checked and stored as-is.
	logger.Info("models.dev pricing sync: 1 created")
	logger.Info("models.dev pricing sync: 100% done")
	logger.Warn("unrelated gateway line")
	// With args the formatted text is checked, so a directive that produces
	// the prefix itself still matches.
	logger.Info("models.dev pricing sync: %d created", 3)
	logger.Info("%s pricing sync: 4 created", "models.dev")

	lines := s.Snapshot()["models-dev-pricing"]
	require.Equal(t, []string{
		"models.dev pricing sync: 1 created",
		"models.dev pricing sync: 100% done",
		"models.dev pricing sync: 3 created",
		"models.dev pricing sync: 4 created",
	}, messagesOf(lines))
	// Forwarding is untouched: the base logger sees every raw call.
	assert.Equal(t, []string{
		"models.dev pricing sync: 1 created",
		"models.dev pricing sync: 100% done",
		"unrelated gateway line",
		"models.dev pricing sync: %d created",
		"%s pricing sync: 4 created",
	}, base.lines)

	// An explicit plugin with no args also stores the raw message, with no
	// formatting applied.
	s2 := New(10)
	base2 := &recordingLogger{}
	explicit := WrapWith("explicit", base2, s2)
	explicit.Warn("plain %s text")
	require.Equal(t, []string{"plain %s text"}, messagesOf(s2.Snapshot()["explicit"]))
	assert.Equal(t, []string{"plain %s text"}, base2.lines)
}

func TestFatalRecordedAsFatalLevel(t *testing.T) {
	s := New(10)
	base := &recordingLogger{}
	logger := WrapWith("circuit-breaker", base, s)

	logger.Fatal("boom %d", 7)
	logger.Fatal("plain fatal")

	lines := s.Snapshot()["circuit-breaker"]
	require.Len(t, lines, 2)
	assert.Equal(t, "fatal", lines[0].Level)
	assert.Equal(t, "boom 7", lines[0].Message)
	assert.Equal(t, "fatal", lines[1].Level)
	assert.Equal(t, []string{"boom %d", "plain fatal"}, base.lines)
}

func TestWrapResolvesDefaultStoreLazily(t *testing.T) {
	// Assign defaultStore directly rather than via Configure so the test does
	// not consume the process-wide sync.Once.
	saved := defaultStore
	defer func() { defaultStore = saved }()
	defaultStore = nil

	s := New(10)
	base := &recordingLogger{}
	logger := Wrap("lazy-plugin", base)

	logger.Info("before configure")
	assert.Empty(t, s.Snapshot())

	defaultStore = s
	logger.Info("after configure")

	require.Equal(t, []string{"after configure"}, messagesOf(s.Snapshot()["lazy-plugin"]))
	assert.Equal(t, []string{"before configure", "after configure"}, base.lines)
}

func TestConcurrentAddAndSnapshot(t *testing.T) {
	const limit = 50
	s := New(limit)
	plugins := []string{"alpha", "beta", "gamma"}
	done := make(chan struct{})

	var readers sync.WaitGroup
	readers.Add(1)
	go func() {
		defer readers.Done()
		for {
			select {
			case <-done:
				return
			default:
				_ = s.Snapshot()
				_ = s.Plugins()
			}
		}
	}()

	var writers sync.WaitGroup
	for g := 0; g < 8; g++ {
		writers.Add(1)
		go func(g int) {
			defer writers.Done()
			plugin := plugins[g%len(plugins)]
			for i := 0; i < 200; i++ {
				s.Add(plugin, "info", fmt.Sprintf("g%d-%d", g, i))
			}
		}(g)
	}
	writers.Wait()
	close(done)
	readers.Wait()

	for _, plugin := range plugins {
		lines := s.Snapshot()[plugin]
		require.Len(t, lines, limit, plugin)
		for _, line := range lines {
			assert.Equal(t, plugin, line.Plugin)
			assert.NotEmpty(t, line.Message)
			assert.True(t, utf8.ValidString(line.Message))
		}
	}
}

func BenchmarkAddSteadyState(b *testing.B) {
	s := New(DefaultLimit)
	for i := 0; i < DefaultLimit; i++ {
		s.Add("governance", "info", "warmup")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.Add("governance", "info", "steady state line")
	}
}

func BenchmarkRecordPrefixNoMatch(b *testing.B) {
	s := New(10)
	s.RegisterPrefix("models.dev pricing sync:", "models-dev-pricing")
	logger := PrefixLogger(nil, s)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		logger.Info("unrelated gateway line with no registered prefix")
	}
}
