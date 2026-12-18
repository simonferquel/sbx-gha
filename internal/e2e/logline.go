package e2e

import (
	"strconv"
	"strings"
)

// Event is one line of the controller log, written by the standard slog text handler.
type Event struct {
	Message string
	Attrs   map[string]string
}

// ParseLine reads a line of the slog text format. It reports false for a line that is not one.
func ParseLine(line string) (Event, bool) {
	event := Event{Attrs: map[string]string{}}
	rest := strings.TrimSpace(line)
	for rest != "" {
		key, value, remainder, ok := nextPair(rest)
		if !ok {
			return Event{}, false
		}
		if key == "msg" {
			event.Message = value
		} else {
			event.Attrs[key] = value
		}
		rest = strings.TrimLeft(remainder, " ")
	}
	_, hasLevel := event.Attrs["level"]
	return event, hasLevel && event.Message != ""
}

func nextPair(text string) (key, value, remainder string, ok bool) {
	key, afterKey, found := strings.Cut(text, "=")
	if !found || key == "" || strings.ContainsAny(key, " \"") {
		return "", "", "", false
	}
	if !strings.HasPrefix(afterKey, `"`) {
		value, remainder, _ = strings.Cut(afterKey, " ")
		return key, value, remainder, true
	}
	end := closingQuote(afterKey)
	if end < 0 {
		return "", "", "", false
	}
	unquoted, err := strconv.Unquote(afterKey[:end+1])
	if err != nil {
		return "", "", "", false
	}
	return key, unquoted, afterKey[end+1:], true
}

func closingQuote(text string) int {
	for i := 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return -1
}

// RunnerStarted reports whether the event is the scaler's "runner started" line, the one that carries the
// runner ID. The provisioner logs a line of the same message for the sandbox, which carries no runner ID.
func (e Event) RunnerStarted() bool {
	_, hasID := e.Attrs["runnerID"]
	return e.Message == "runner started" && hasID
}
