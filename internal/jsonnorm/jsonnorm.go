// Package jsonnorm compares and converts JSON the way Ortyx stores it: key order and formatting never matter, and
// numbers compare by value (2, 2.0 and 2e0 are the same).
package jsonnorm

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
)

// Object parses a JSON object. An empty or blank string is an empty object.
func Object(text string) (map[string]any, error) {
	if strings.TrimSpace(text) == "" {
		return map[string]any{}, nil
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	object, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected a JSON object, got %T", value)
	}
	return object, nil
}

// Canonical returns value as compact JSON with sorted keys and normalised numbers.
func Canonical(value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var parsed any
	if err := decoder.Decode(&parsed); err != nil {
		return "", err
	}
	out, err := json.Marshal(normalise(parsed))
	return string(out), err
}

// Equal reports whether two values are the same JSON.
func Equal(a, b any) bool {
	left, errA := Canonical(a)
	right, errB := Canonical(b)
	return errA == nil && errB == nil && left == right
}

// EqualText reports whether two JSON texts are the same JSON. Empty text equals {}.
func EqualText(a, b string) bool {
	left, errA := Object(a)
	right, errB := Object(b)
	return errA == nil && errB == nil && Equal(left, right)
}

func normalise(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			typed[key] = normalise(child)
		}
	case []any:
		for i, child := range typed {
			typed[i] = normalise(child)
		}
	case json.Number:
		number, ok := new(big.Float).SetPrec(200).SetString(typed.String())
		if !ok {
			return typed
		}
		if number.IsInt() {
			integer, _ := number.Int(nil)
			return json.Number(integer.String())
		}
		return json.Number(number.Text('g', -1))
	}
	return value
}
