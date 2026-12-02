package dev

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"k8s.io/klog/v2"
)

// captureZerolog swaps the global zerolog logger for one writing to a
// buffer, runs fn, and returns the captured output. The original logger
// and global level are restored afterwards.
func captureZerolog(t *testing.T, globalLevel zerolog.Level, fn func()) string {
	t.Helper()
	origLogger := log.Logger
	origLevel := zerolog.GlobalLevel()
	var buf bytes.Buffer
	log.Logger = zerolog.New(&buf)
	zerolog.SetGlobalLevel(globalLevel)
	t.Cleanup(func() {
		log.Logger = origLogger
		zerolog.SetGlobalLevel(origLevel)
	})
	fn()
	return buf.String()
}

// decodeLines parses the captured buffer into a slice of JSON log records.
func decodeLines(t *testing.T, out string) []map[string]any {
	t.Helper()
	var records []map[string]any
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal(line, &rec); err != nil {
			t.Fatalf("captured line is not JSON: %q: %v", line, err)
		}
		records = append(records, rec)
	}
	return records
}

func TestKlogSinkInfoEmitsJSON(t *testing.T) {
	out := captureZerolog(t, zerolog.InfoLevel, func() {
		s := &klogSink{}
		s.Init(logr.RuntimeInfo{})
		s.Info(0, "waited before sending request", "delay", "1.1s", "reason", "client-side throttling")
	})

	records := decodeLines(t, out)
	if len(records) != 1 {
		t.Fatalf("want 1 record, got %d: %q", len(records), out)
	}
	rec := records[0]
	if rec["level"] != "info" {
		t.Errorf("level = %v, want info", rec["level"])
	}
	if rec["message"] != "waited before sending request" {
		t.Errorf("message = %v", rec["message"])
	}
	if rec["delay"] != "1.1s" {
		t.Errorf("delay = %v, want 1.1s", rec["delay"])
	}
	if rec["reason"] != "client-side throttling" {
		t.Errorf("reason = %v, want client-side throttling", rec["reason"])
	}
}

func TestKlogSinkVerbosityMapsToDebug(t *testing.T) {
	// At debug level, V(1) messages are emitted as debug.
	out := captureZerolog(t, zerolog.DebugLevel, func() {
		s := &klogSink{}
		s.Info(1, "verbose detail", "key", "value")
	})
	records := decodeLines(t, out)
	if len(records) != 1 {
		t.Fatalf("want 1 record, got %d: %q", len(records), out)
	}
	if records[0]["level"] != "debug" {
		t.Errorf("level = %v, want debug", records[0]["level"])
	}

	// At info level, V(1) messages are suppressed.
	out = captureZerolog(t, zerolog.InfoLevel, func() {
		s := &klogSink{}
		s.Info(1, "verbose detail", "key", "value")
	})
	if out != "" {
		t.Errorf("V(1) at info level should emit nothing, got %q", out)
	}
}

func TestKlogSinkErrorEmitsJSON(t *testing.T) {
	out := captureZerolog(t, zerolog.InfoLevel, func() {
		s := &klogSink{}
		s.Error(errors.New("connection refused"), "request failed", "verb", "GET")
	})
	records := decodeLines(t, out)
	if len(records) != 1 {
		t.Fatalf("want 1 record, got %d: %q", len(records), out)
	}
	rec := records[0]
	if rec["level"] != "error" {
		t.Errorf("level = %v, want error", rec["level"])
	}
	if rec["message"] != "request failed" {
		t.Errorf("message = %v", rec["message"])
	}
	if rec["verb"] != "GET" {
		t.Errorf("verb = %v, want GET", rec["verb"])
	}
	errField, ok := rec["error"].(string)
	if !ok || errField != "connection refused" {
		t.Errorf("error = %v, want connection refused", rec["error"])
	}
}

func TestKlogSinkWithNameAndValues(t *testing.T) {
	out := captureZerolog(t, zerolog.InfoLevel, func() {
		base := &klogSink{}
		s := base.WithName("client-go").WithValues("component", "request")
		s.Info(0, "message", "key", "value")
	})
	records := decodeLines(t, out)
	if len(records) != 1 {
		t.Fatalf("want 1 record, got %d: %q", len(records), out)
	}
	rec := records[0]
	if rec["logger"] != "client-go" {
		t.Errorf("logger = %v, want client-go", rec["logger"])
	}
	if rec["component"] != "request" {
		t.Errorf("component = %v, want request", rec["component"])
	}
	if rec["key"] != "value" {
		t.Errorf("key = %v, want value", rec["key"])
	}

	// The base sink is not mutated by WithName/WithValues.
	out = captureZerolog(t, zerolog.InfoLevel, func() {
		base := &klogSink{}
		base.WithValues("component", "request")
		base.Info(0, "message")
	})
	records = decodeLines(t, out)
	if len(records) != 1 {
		t.Fatalf("want 1 record, got %d", len(records))
	}
	if _, exists := records[0]["component"]; exists {
		t.Errorf("base sink should not carry WithValues state: %v", records[0])
	}
}

func TestKlogSinkOddKeyValues(t *testing.T) {
	// A trailing key without a value must not panic and must surface as
	// an EXTRA_KEY field.
	out := captureZerolog(t, zerolog.InfoLevel, func() {
		s := &klogSink{}
		s.Info(0, "message", "only-key")
	})
	records := decodeLines(t, out)
	if len(records) != 1 {
		t.Fatalf("want 1 record, got %d: %q", len(records), out)
	}
	if _, exists := records[0]["EXTRA_KEY_only-key"]; !exists {
		t.Errorf("missing EXTRA_KEY field: %v", records[0])
	}
}

func TestSetKlogLoggerRoutesKlogThroughZerolog(t *testing.T) {
	// End-to-end: wire klog through the sink and emit via klog's public
	// API; the output must be JSON, not klog plain-text.
	out := captureZerolog(t, zerolog.InfoLevel, func() {
		setKlogLogger()
		klog.InfoS("waited before sending request", "delay", "1.1s")
	})
	records := decodeLines(t, out)
	if len(records) != 1 {
		t.Fatalf("want 1 record, got %d: %q", len(records), out)
	}
	if records[0]["message"] != "waited before sending request" {
		t.Errorf("message = %v", records[0]["message"])
	}
	if records[0]["level"] != "info" {
		t.Errorf("level = %v, want info", records[0]["level"])
	}
}
