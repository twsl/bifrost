package pluginlogs

import (
	"testing"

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
