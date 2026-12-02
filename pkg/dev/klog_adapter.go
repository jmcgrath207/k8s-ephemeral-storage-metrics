package dev

import (
	"fmt"

	"github.com/go-logr/logr"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"k8s.io/klog/v2"
)

// klogSink routes klog (client-go) log output through the app's global
// zerolog logger so every line the exporter emits is structured JSON.
// Without this, klog writes plain-text lines to stderr that mixed with the
// JSON stream and broke log aggregators expecting a single format (#237).
//
// Level mapping: klog Info (V=0) -> zerolog info, verbosity V>0 -> zerolog
// debug, klog Error -> zerolog error. Enabled honors the global zerolog
// level set by SetLogger.
type klogSink struct {
	name   string
	values []any
}

// Init implements logr.LogSink. Call-site info is not used: the global
// zerolog logger already attaches caller info via LineInfoHook.
func (s *klogSink) Init(logr.RuntimeInfo) {}

// Enabled reports whether the given klog verbosity is emitted. V-levels
// above 0 map to debug; logr guarantees Info is only called when Enabled
// returned true.
func (s *klogSink) Enabled(level int) bool {
	global := zerolog.GlobalLevel()
	if level > 0 {
		return global <= zerolog.DebugLevel
	}
	return global <= zerolog.InfoLevel
}

// Info implements logr.LogSink for klog Info and V-level calls.
func (s *klogSink) Info(level int, msg string, keysAndValues ...any) {
	evt := s.event(level)
	if evt == nil {
		return
	}
	s.fields(evt, keysAndValues)
	evt.Msg(msg)
}

// Error implements logr.LogSink for klog Error calls.
func (s *klogSink) Error(err error, msg string, keysAndValues ...any) {
	evt := log.Error()
	s.fields(evt, keysAndValues)
	if err != nil {
		evt = evt.Err(err)
	}
	evt.Msg(msg)
}

// WithValues implements logr.LogSink: returns a copy that prepends the
// given key/value pairs to every subsequent log call.
func (s *klogSink) WithValues(keysAndValues ...any) logr.LogSink {
	newValues := make([]any, 0, len(s.values)+len(keysAndValues))
	newValues = append(newValues, s.values...)
	newValues = append(newValues, keysAndValues...)
	return &klogSink{name: s.name, values: newValues}
}

// WithName implements logr.LogSink: returns a copy with the name appended
// (dot-separated), emitted as a "logger" field on every log call.
func (s *klogSink) WithName(name string) logr.LogSink {
	joined := name
	if s.name != "" {
		joined = s.name + "." + name
	}
	return &klogSink{name: joined, values: s.values}
}

func (s *klogSink) event(level int) *zerolog.Event {
	if !s.Enabled(level) {
		return nil
	}
	if level > 0 {
		return log.Debug()
	}
	return log.Info()
}

func (s *klogSink) fields(evt *zerolog.Event, keysAndValues []any) {
	if s.name != "" {
		evt = evt.Str("logger", s.name)
	}
	for i := 0; i < len(s.values); i += 2 {
		if i+1 < len(s.values) {
			evt = evt.Interface(keyString(s.values[i]), s.values[i+1])
		} else {
			evt = evt.Interface(fmt.Sprintf("EXTRA_KEY_%v", s.values[i]), "missing value")
		}
	}
	for i := 0; i < len(keysAndValues); i += 2 {
		if i+1 < len(keysAndValues) {
			evt = evt.Interface(keyString(keysAndValues[i]), keysAndValues[i+1])
		} else {
			evt = evt.Interface(fmt.Sprintf("EXTRA_KEY_%v", keysAndValues[i]), "missing value")
		}
	}
}

func keyString(key any) string {
	if k, ok := key.(string); ok {
		return k
	}
	return fmt.Sprintf("%v", key)
}

// setKlogLogger wires klog (and therefore client-go) through klogSink.
// Called from SetLogger so the unification applies at startup.
func setKlogLogger() {
	klog.SetLogger(logr.New(&klogSink{}))
}
