package e2e

import (
	"fmt"
	"maps"
	"strconv"
	"strings"
)

// Sample is one series of the Prometheus text exposition format.
type Sample struct {
	Name   string
	Labels map[string]string
	Value  float64
}

// Samples is the content of one scrape.
type Samples []Sample

// ParseExposition reads the Prometheus text exposition format: comment lines are skipped, a sample line is
// name, optional labels in braces, a value and an optional timestamp.
func ParseExposition(text string) (Samples, error) {
	var samples Samples
	for number, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		sample, err := parseSample(line)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", number+1, err)
		}
		samples = append(samples, sample)
	}
	return samples, nil
}

// Value returns the value of the series with exactly that name and label set.
func (s Samples) Value(name string, labels map[string]string) (float64, bool) {
	for _, sample := range s {
		if sample.Name == name && maps.Equal(sample.Labels, labels) {
			return sample.Value, true
		}
	}
	return 0, false
}

func parseSample(line string) (Sample, error) {
	nameEnd := strings.IndexAny(line, "{ \t")
	if nameEnd <= 0 {
		return Sample{}, fmt.Errorf("no value in %q", line)
	}
	sample := Sample{Name: line[:nameEnd], Labels: map[string]string{}}
	rest := line[nameEnd:]
	if rest[0] == '{' {
		var err error
		if rest, err = parseLabels(rest[1:], sample.Labels); err != nil {
			return Sample{}, err
		}
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 || len(fields) > 2 {
		return Sample{}, fmt.Errorf("want a value and an optional timestamp after the series, got %q", rest)
	}
	value, err := strconv.ParseFloat(fields[0], 64)
	if err != nil {
		return Sample{}, fmt.Errorf("value: %w", err)
	}
	sample.Value = value
	return sample, nil
}

// parseLabels reads `name="value",...}` and returns what follows the closing brace.
func parseLabels(text string, into map[string]string) (string, error) {
	for {
		text = strings.TrimLeft(text, " ")
		if strings.HasPrefix(text, "}") {
			return text[1:], nil
		}
		name, afterName, found := strings.Cut(text, `="`)
		if !found || name == "" {
			return "", fmt.Errorf("malformed label in %q", text)
		}
		value, afterValue, err := readLabelValue(afterName)
		if err != nil {
			return "", err
		}
		into[strings.TrimSpace(name)] = value
		text = strings.TrimPrefix(strings.TrimLeft(afterValue, " "), ",")
	}
}

func readLabelValue(text string) (value, remainder string, err error) {
	var out strings.Builder
	for i := 0; i < len(text); i++ {
		switch text[i] {
		case '"':
			return out.String(), text[i+1:], nil
		case '\\':
			i++
			if i == len(text) {
				return "", "", fmt.Errorf("unterminated escape in a label value")
			}
			switch text[i] {
			case 'n':
				out.WriteByte('\n')
			case '\\', '"':
				out.WriteByte(text[i])
			default:
				return "", "", fmt.Errorf("unknown escape \\%c in a label value", text[i])
			}
		default:
			out.WriteByte(text[i])
		}
	}
	return "", "", fmt.Errorf("unterminated label value")
}
