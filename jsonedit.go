package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Editing another program's JSON settings: one key is set, everything else stays as it was, in its order. A file
// that is not plain JSON (comments, trailing commas) is left alone: errNotPlainJSON, and the person is shown what
// to add.

var errNotPlainJSON = errors.New("the file is not plain JSON")

// node is a JSON value that remembers the order of an object's keys and how each scalar was written.
type node struct {
	kind byte // 'o' object, 'a' array, 's' scalar
	keys []string
	vals []*node
	raw  json.RawMessage
}

func parseNode(raw []byte) (*node, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	n, err := readNode(dec)
	if err != nil {
		return nil, errNotPlainJSON
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errNotPlainJSON
	}
	return n, nil
}

func readNode(dec *json.Decoder) (*node, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			n := &node{kind: 'o'}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return nil, err
				}
				name, ok := key.(string)
				if !ok {
					return nil, errNotPlainJSON
				}
				value, err := readNode(dec)
				if err != nil {
					return nil, err
				}
				n.keys, n.vals = append(n.keys, name), append(n.vals, value)
			}
			_, err := dec.Token()
			return n, err
		case '[':
			n := &node{kind: 'a'}
			for dec.More() {
				value, err := readNode(dec)
				if err != nil {
					return nil, err
				}
				n.vals = append(n.vals, value)
			}
			_, err := dec.Token()
			return n, err
		}
		return nil, errNotPlainJSON
	default:
		raw, err := marshalPlain(t)
		return &node{kind: 's', raw: raw}, err
	}
}

func marshalPlain(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func nodeOf(v any) *node {
	raw, _ := marshalPlain(v)
	n, _ := parseNode(raw)
	return n
}

func (n *node) get(key string) *node {
	if n == nil || n.kind != 'o' {
		return nil
	}
	for i, k := range n.keys {
		if k == key {
			return n.vals[i]
		}
	}
	return nil
}

func (n *node) set(key string, value *node) {
	for i, k := range n.keys {
		if k == key {
			n.vals[i] = value
			return
		}
	}
	n.keys, n.vals = append(n.keys, key), append(n.vals, value)
}

func (n *node) drop(key string) bool {
	for i, k := range n.keys {
		if k == key {
			n.keys = append(n.keys[:i], n.keys[i+1:]...)
			n.vals = append(n.vals[:i], n.vals[i+1:]...)
			return true
		}
	}
	return false
}

// text reads a scalar that is a string; "" for anything else.
func (n *node) text() string {
	var s string
	if n != nil && n.kind == 's' && json.Unmarshal(n.raw, &s) == nil {
		return s
	}
	return ""
}

func (n *node) write(b *strings.Builder, indent, prefix string) {
	switch n.kind {
	case 's':
		b.Write(n.raw)
	case 'o', 'a':
		open, shut := "{", "}"
		if n.kind == 'a' {
			open, shut = "[", "]"
		}
		if len(n.vals) == 0 {
			b.WriteString(open + shut)
			return
		}
		b.WriteString(open + "\n")
		for i, value := range n.vals {
			b.WriteString(prefix + indent)
			if n.kind == 'o' {
				key, _ := marshalPlain(n.keys[i])
				b.Write(key)
				b.WriteString(": ")
			}
			value.write(b, indent, prefix+indent)
			if i < len(n.vals)-1 {
				b.WriteString(",")
			}
			b.WriteString("\n")
		}
		b.WriteString(prefix + shut)
	}
}

// indentOf reads how a JSON file is indented: what stands before its first key. Two spaces when it says nothing.
func indentOf(raw []byte) string {
	for _, line := range strings.Split(string(raw), "\n")[1:] {
		trimmed := strings.TrimLeft(line, " \t")
		if trimmed != "" && len(trimmed) < len(line) {
			return line[:len(line)-len(trimmed)]
		}
	}
	return "  "
}

// editJSONFile sets `value` at `path` (object keys) in a JSON file, which is made when it is not there, and
// written through a temporary file beside it. It answers false when the file already said exactly that.
func editJSONFile(file string, path []string, value any) (bool, error) {
	raw, err := os.ReadFile(file)
	if err != nil && !os.IsNotExist(err) {
		return false, err
	}
	indent, mode := "  ", os.FileMode(0o600)
	root := &node{kind: 'o'}
	if len(bytes.TrimSpace(raw)) > 0 {
		if root, err = parseNode(raw); err != nil {
			return false, err
		}
		if root.kind != 'o' {
			return false, errNotPlainJSON
		}
		indent = indentOf(raw)
		if info, err := os.Stat(file); err == nil {
			mode = info.Mode().Perm()
		}
	}
	at := root
	for _, key := range path[:len(path)-1] {
		next := at.get(key)
		if next == nil {
			next = &node{kind: 'o'}
			at.set(key, next)
		} else if next.kind != 'o' {
			return false, fmt.Errorf("%q is not an object in %s", key, file)
		}
		at = next
	}
	wanted := nodeOf(value)
	var before, after strings.Builder
	if old := at.get(path[len(path)-1]); old != nil {
		old.write(&before, "", "")
		wanted.write(&after, "", "")
		if before.String() == after.String() {
			return false, nil
		}
	}
	at.set(path[len(path)-1], wanted)
	var out strings.Builder
	root.write(&out, indent, "")
	out.WriteString("\n")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return false, err
	}
	tmp := file + ".lobstr-tmp"
	if err := os.WriteFile(tmp, []byte(out.String()), mode); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, file); err != nil {
		os.Remove(tmp)
		return false, err
	}
	return true, nil
}

// readJSONPath reads the node at `path` in a JSON file; nil when the file, or the path, is not there.
func readJSONPath(file string, path []string) *node {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	at, err := parseNode(raw)
	if err != nil {
		return nil
	}
	for _, key := range path {
		if at = at.get(key); at == nil {
			return nil
		}
	}
	return at
}
