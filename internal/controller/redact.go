package controller

import (
	"context"
	"encoding"
	"fmt"
	"log/slog"
	"strings"
)

const redacted = "[redacted]"

// Redactor replaces secret values in text.
type Redactor struct {
	replacer *strings.Replacer
}

// NewRedactor returns a Redactor for the given secrets. Empty secrets are ignored.
func NewRedactor(secrets ...string) Redactor {
	var pairs []string
	for _, secret := range secrets {
		if secret != "" {
			pairs = append(pairs, secret, redacted)
		}
	}
	return Redactor{replacer: strings.NewReplacer(pairs...)}
}

// String returns s with every secret replaced.
func (r Redactor) String(s string) string {
	return r.replacer.Replace(s)
}

// NewRedactingHandler returns a handler that replaces secrets in the messages and attributes it passes to next,
// including the text of errors and of any value that prints a secret.
func NewRedactingHandler(next slog.Handler, redactor Redactor) slog.Handler {
	return &redactingHandler{next: next, redactor: redactor}
}

type redactingHandler struct {
	next     slog.Handler
	redactor Redactor
}

func (h *redactingHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *redactingHandler) Handle(ctx context.Context, record slog.Record) error {
	clean := slog.NewRecord(record.Time, record.Level, h.redactor.String(record.Message), record.PC)
	record.Attrs(func(attr slog.Attr) bool {
		clean.AddAttrs(h.attr(attr))
		return true
	})
	return h.next.Handle(ctx, clean)
}

func (h *redactingHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(attrs))
	for i, attr := range attrs {
		clean[i] = h.attr(attr)
	}
	return &redactingHandler{next: h.next.WithAttrs(clean), redactor: h.redactor}
}

func (h *redactingHandler) WithGroup(name string) slog.Handler {
	return &redactingHandler{next: h.next.WithGroup(name), redactor: h.redactor}
}

func (h *redactingHandler) attr(attr slog.Attr) slog.Attr {
	value := attr.Value.Resolve()
	switch value.Kind() {
	case slog.KindString:
		return slog.String(attr.Key, h.redactor.String(value.String()))
	case slog.KindGroup:
		group := value.Group()
		clean := make([]any, len(group))
		for i, member := range group {
			clean[i] = h.attr(member)
		}
		return slog.Group(attr.Key, clean...)
	case slog.KindAny:
		text := textOf(value.Any())
		if clean := h.redactor.String(text); clean != text {
			return slog.String(attr.Key, clean)
		}
	default:
	}
	return slog.Attr{Key: attr.Key, Value: value}
}

// textOf returns what slog's text handler prints for a value of kind Any.
func textOf(value any) string {
	if marshaler, ok := value.(encoding.TextMarshaler); ok {
		if text, err := marshaler.MarshalText(); err == nil {
			return string(text)
		}
	}
	if bytes, ok := value.([]byte); ok {
		return string(bytes)
	}
	return fmt.Sprintf("%+v", value)
}
