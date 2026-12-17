package controller

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const secret = "s3cr3t-value"

type printsSecret struct{}

func (printsSecret) String() string { return "token=" + secret }

type marshalsSecret struct{}

func (marshalsSecret) MarshalText() ([]byte, error) { return []byte("token=" + secret), nil }

func TestRedactingHandlerScrubsMessageAttributesErrorsAndGroups(t *testing.T) {
	var out bytes.Buffer
	handler := NewRedactingHandler(slog.NewTextHandler(&out, nil), NewRedactor(secret))
	logger := slog.New(handler).With("bound", secret)

	logger.Warn("failed with "+secret,
		"text", "x "+secret,
		"err", fmt.Errorf("request failed: %w", errors.New("body "+secret)),
		"stringer", printsSecret{},
		"bytes", []byte("raw "+secret),
		"marshaler", marshalsSecret{},
		slog.Group("nested", slog.String("inner", secret)),
	)
	logger.WithGroup("grouped").Info("later", "value", secret)

	logs := out.String()
	if strings.Contains(logs, secret) {
		t.Fatalf("logs contain the secret:\n%s", logs)
	}
	if got := strings.Count(logs, redacted); got < 10 {
		t.Fatalf("found %d redactions, want at least 10:\n%s", got, logs)
	}
}

func TestRedactingHandlerLeavesOtherValuesUntouched(t *testing.T) {
	var out bytes.Buffer
	logger := slog.New(NewRedactingHandler(slog.NewTextHandler(&out, nil), NewRedactor(secret, "")))

	logger.Info("pool started", "pool", "go", "max", 5, "err", errors.New("plain failure"))

	for _, want := range []string{"pool started", "pool=go", "max=5", `err="plain failure"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("logs lack %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), redacted) {
		t.Errorf("logs contain a redaction although no secret was logged:\n%s", out.String())
	}
}
