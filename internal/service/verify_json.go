// Copyright 2025-2026 HyperSWE
// SPDX-License-Identifier: Apache-2.0

package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// CheckVerifyJSON refuses JSON text of verify, a request or a report, that
// encoding/json would read without an error although it does not say one thing
// clearly (MTIX-368). The text must be exactly one object; no object in it, at
// any level, may have a field twice, because only the last one would count; and
// no field of the outer object may be null, because that would read as absent.
func CheckVerifyJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if fields == nil { // the JSON value null
		return errors.New("a JSON object is required")
	}
	for name, value := range fields {
		if string(value) == "null" {
			return fmt.Errorf("the field %q is null", name)
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber() // a number is not looked at, so a very large one is no error
	return refuseRepeatedFields(decoder)
}

// refuseRepeatedFields reads the next value of decoder and fails when an object
// in it has a field twice. The caller has read the same text with
// json.Unmarshal, which refuses bad syntax and limits the depth.
func refuseRepeatedFields(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	start, nested := token.(json.Delim)
	if !nested {
		return nil
	}
	seen := map[string]bool{}
	for decoder.More() {
		if start == '{' {
			token, err = decoder.Token()
			if err != nil {
				return err
			}
			name, _ := token.(string) // unescaped; the syntax allows only a string here
			if seen[foldFieldName(name)] {
				return fmt.Errorf("the field %q is given twice", name)
			}
			seen[foldFieldName(name)] = true
		}
		if err := refuseRepeatedFields(decoder); err != nil {
			return err
		}
	}
	_, closeErr := decoder.Token() // the closing bracket
	return closeErr
}

// foldFieldName gives all names the same text that encoding/json takes for one
// field: it ignores letter case, with Unicode's simple folding, so U+017F is an
// s and U+212A is a k.
func foldFieldName(name string) string {
	return strings.Map(func(r rune) rune {
		for {
			next := unicode.SimpleFold(r)
			if next <= r { // the orbit starts again at its smallest rune
				return next
			}
			r = next
		}
	}, name)
}
