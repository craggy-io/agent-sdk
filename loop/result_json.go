package loop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// A result too large for the context is cut to its head and tail, and the
// rest is paged by byte offset. That serves a log. It does not serve a
// record: the one field the agent called the tool for (an experiment's
// outcome) sits somewhere in the middle of megabytes of what the tool
// captured, and paging at guessed offsets reaches the captures, never the
// field. So a cut result that is JSON says what it is made of, and
// result_read takes the part wanted by its path, or the places a text is
// found.

// outlineKeys is the most keys or elements an outline names at one level.
const outlineKeys = 24

// jsonParts are the members of a JSON object, in the order they were
// written, or the elements of an array (named by their index).
type jsonPart struct {
	key string
	raw json.RawMessage
}

func jsonParts(raw []byte) (parts []jsonPart, array, ok bool) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	tok, err := dec.Token()
	if err != nil {
		return nil, false, false
	}
	open, _ := tok.(json.Delim)
	switch open {
	case '{':
		for dec.More() {
			k, err := dec.Token()
			if err != nil {
				return nil, false, false
			}
			var v json.RawMessage
			if err := dec.Decode(&v); err != nil {
				return nil, false, false
			}
			name, _ := k.(string)
			parts = append(parts, jsonPart{key: name, raw: v})
		}
		return parts, false, true
	case '[':
		for i := 0; dec.More(); i++ {
			var v json.RawMessage
			if err := dec.Decode(&v); err != nil {
				return nil, false, false
			}
			parts = append(parts, jsonPart{key: strconv.Itoa(i), raw: v})
		}
		return parts, true, true
	}
	return nil, false, false
}

func byteSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// jsonKind says what a JSON value is, with what an object or array holds.
func jsonKind(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "empty"
	}
	switch trimmed[0] {
	case '{', '[':
		parts, array, ok := jsonParts(trimmed)
		if !ok {
			return "value"
		}
		if array {
			if len(parts) == 0 {
				return "array of 0"
			}
			return fmt.Sprintf("array of %d, [0] is %s", len(parts), jsonShallow(parts[0].raw))
		}
		return "object {" + keyList(parts) + "}"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	case 'n':
		return "null"
	}
	return "number"
}

// jsonShallow is jsonKind without going into an array's elements.
func jsonShallow(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		if parts, _, ok := jsonParts(trimmed); ok {
			return "object {" + keyList(parts) + "}"
		}
	}
	if len(trimmed) > 0 && trimmed[0] == '[' {
		if parts, _, ok := jsonParts(trimmed); ok {
			return fmt.Sprintf("array of %d", len(parts))
		}
	}
	return jsonKind(raw)
}

func keyList(parts []jsonPart) string {
	names := make([]string, 0, len(parts))
	for i, p := range parts {
		if i == outlineKeys {
			names = append(names, fmt.Sprintf("… %d more", len(parts)-i))
			break
		}
		names = append(names, p.key)
	}
	return strings.Join(names, ", ")
}

// jsonOutline is what a JSON result is made of, a line for each member:
// its path, what it is and how large. Empty when text is not a JSON
// object or array.
func jsonOutline(text string) string {
	parts, array, ok := jsonParts([]byte(text))
	if !ok || len(parts) == 0 {
		return ""
	}
	var b strings.Builder
	if array {
		fmt.Fprintf(&b, "an array of %d:\n", len(parts))
	}
	for i, p := range parts {
		if i == outlineKeys {
			fmt.Fprintf(&b, "  … %d more\n", len(parts)-i)
			break
		}
		fmt.Fprintf(&b, "  %s: %s (%s)\n", p.key, jsonKind(p.raw), byteSize(len(p.raw)))
	}
	return strings.TrimRight(b.String(), "\n")
}

// jsonAt is the part of a JSON text at path: member names and array
// indexes joined by dots ("attempts.1.state"; "attempts[1].state" is read
// the same). A string is given as its text, anything else as JSON.
func jsonAt(text, path string) (string, error) {
	cur := json.RawMessage(text)
	walked := ""
	path = strings.NewReplacer("[", ".", "]", "").Replace(strings.TrimSpace(path))
	for _, seg := range strings.Split(strings.Trim(path, "."), ".") {
		if seg == "" {
			continue
		}
		parts, array, ok := jsonParts(bytes.TrimSpace(cur))
		if !ok {
			if walked == "" {
				return "", fmt.Errorf("the result is not a JSON object or array: page it by offset, or search it with find")
			}
			return "", fmt.Errorf("%s is a %s and has no %q", walked, jsonKind(cur), seg)
		}
		found := false
		for _, p := range parts {
			if p.key == seg {
				cur, found = p.raw, true
				break
			}
		}
		if !found {
			where := capWalked(walked)
			if array {
				return "", fmt.Errorf("%s is an array of %d and has no element %q", where, len(parts), seg)
			}
			return "", fmt.Errorf("%s has no %q: it holds %s", where, seg, keyList(parts))
		}
		if walked == "" {
			walked = seg
		} else {
			walked += "." + seg
		}
	}
	trimmed := bytes.TrimSpace(cur)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var s string
		if json.Unmarshal(trimmed, &s) == nil {
			return s, nil
		}
	}
	return string(trimmed), nil
}

func capWalked(walked string) string {
	if walked == "" {
		return "the result"
	}
	return walked
}

// findMatches is the most places findIn reports.
const findMatches = 12

// findIn says where needle is in text: each place's byte offset with the
// text around it, the first findMatches of them.
func findIn(text, needle string) string {
	if needle == "" {
		return "find needs a text to look for"
	}
	const around = 160
	var b strings.Builder
	n, from := 0, 0
	for {
		i := strings.Index(text[from:], needle)
		if i < 0 {
			break
		}
		at := from + i
		n++
		if n <= findMatches {
			lo, hi := at-around, at+len(needle)+around
			if lo < 0 {
				lo = 0
			}
			if hi > len(text) {
				hi = len(text)
			}
			fmt.Fprintf(&b, "offset %d: %s\n", at, strings.ToValidUTF8(strings.ReplaceAll(text[lo:hi], "\n", " "), ""))
		}
		from = at + len(needle)
	}
	if n == 0 {
		return fmt.Sprintf("%q is not in the result (%d bytes)", needle, len(text))
	}
	head := fmt.Sprintf("%q is in the result %d time(s)", needle, n)
	if n > findMatches {
		head += fmt.Sprintf("; the first %d", findMatches)
	}
	return head + ":\n" + strings.TrimRight(b.String(), "\n")
}
