package logger

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

func TestLoggerAddsCorrelationID(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	FromContext(WithCorrelationID(context.Background(), "c1")).Info("hi")
	if !strings.Contains(buf.String(), `"correlationId":"c1"`) {
		t.Errorf("got %s", buf.String())
	}
	buf.Reset()
	FromContext(context.Background()).Info("hi")
	if strings.Contains(buf.String(), "correlationId") {
		t.Errorf("unexpected id: %s", buf.String())
	}
}

func TestNewLevel(t *testing.T) {
	old := slog.Default()
	t.Cleanup(func() { slog.SetDefault(old) })
	if New("debug").Enabled(context.Background(), slog.LevelDebug) == false {
		t.Error("debug off")
	}
	if New("bogus").Enabled(context.Background(), slog.LevelDebug) {
		t.Error("bogus should be info")
	}
}
