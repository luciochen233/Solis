// Package i18n holds the interface strings of Solis, one set per language.
//
// A language is the merge of locales/<lang>.json and every locales/<lang>.<area>.json
// (for example en.shell.json, en.home.json). Areas let several people (or agents)
// edit strings at the same time without touching the same file. A key may be
// defined only once per language, in one file: a second definition is an error,
// and so is the same key twice inside one file.
package i18n

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path"
	"sort"
	"strings"
)

//go:embed locales
var localesFS embed.FS

type Translator struct {
	lang     string
	messages map[string]string
	// source records the file each key came from (for error messages and tests).
	source map[string]string
}

// New loads a language: locales/<lang>.json merged with every locales/<lang>.*.json.
func New(lang string) (*Translator, error) {
	if lang == "" {
		lang = "en"
	}
	files, err := Files(lang)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("loading locale %s: no locales/%s.json or locales/%s.*.json", lang, lang, lang)
	}
	t := &Translator{lang: lang, messages: map[string]string{}, source: map[string]string{}}
	for _, name := range files {
		data, err := localesFS.ReadFile("locales/" + name)
		if err != nil {
			return nil, fmt.Errorf("loading locale %s: %w", lang, err)
		}
		entries, err := decodeFlat(data)
		if err != nil {
			return nil, fmt.Errorf("parsing locales/%s: %w", name, err)
		}
		for _, e := range entries {
			if prev, ok := t.source[e.key]; ok {
				return nil, fmt.Errorf("locale %s: key %q is defined in %s and again in %s", lang, e.key, prev, name)
			}
			t.messages[e.key] = e.value
			t.source[e.key] = name
		}
	}
	return t, nil
}

// Files lists the locale files that make up a language, base file first,
// then the area files in name order.
func Files(lang string) ([]string, error) {
	entries, err := fs.ReadDir(localesFS, "locales")
	if err != nil {
		return nil, err
	}
	var out []string
	base := lang + ".json"
	hasBase := false
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || path.Ext(name) != ".json" {
			continue
		}
		if name == base {
			hasBase = true
			continue
		}
		if strings.HasPrefix(name, lang+".") {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	if hasBase {
		out = append([]string{base}, out...)
	}
	return out, nil
}

// Languages lists every language that has a locale file, e.g. ["en", "zh"].
func Languages() []string {
	entries, err := fs.ReadDir(localesFS, "locales")
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || path.Ext(name) != ".json" {
			continue
		}
		lang := strings.SplitN(strings.TrimSuffix(name, ".json"), ".", 2)[0]
		if lang != "" && !seen[lang] {
			seen[lang] = true
			out = append(out, lang)
		}
	}
	sort.Strings(out)
	return out
}

type entry struct{ key, value string }

// decodeFlat reads one flat JSON object of string values, in file order,
// refusing a key that appears twice (encoding/json would keep the last one
// without a word).
func decodeFlat(data []byte) ([]entry, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, fmt.Errorf("want a JSON object of strings")
	}
	seen := map[string]bool{}
	var out []entry
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := tok.(string)
		if !ok {
			return nil, fmt.Errorf("want a key, got %v", tok)
		}
		var value string
		if err := dec.Decode(&value); err != nil {
			return nil, fmt.Errorf("key %q: %w", key, err)
		}
		if seen[key] {
			return nil, fmt.Errorf("key %q appears twice", key)
		}
		seen[key] = true
		out = append(out, entry{key, value})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after the object")
	}
	return out, nil
}

// T returns the string for key, or the key itself when there is none.
func (t *Translator) T(key string) string {
	if msg, ok := t.messages[key]; ok {
		return msg
	}
	return key
}

// TF returns the string for key with each %s replaced, in order, by args.
func (t *Translator) TF(key string, args ...string) string {
	msg := t.T(key)
	for _, arg := range args {
		msg = strings.Replace(msg, "%s", arg, 1)
	}
	return msg
}

// Tf formats the string for key with fmt.Sprintf: %d, %s and the rest work.
func (t *Translator) Tf(key string, args ...any) string {
	return fmt.Sprintf(t.T(key), args...)
}

// Has reports whether key is defined.
func (t *Translator) Has(key string) bool {
	_, ok := t.messages[key]
	return ok
}

// Keys returns every key, sorted.
func (t *Translator) Keys() []string {
	keys := make([]string, 0, len(t.messages))
	for k := range t.messages {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Source names the file key was defined in ("" if it is not defined).
func (t *Translator) Source(key string) string { return t.source[key] }

func (t *Translator) Lang() string {
	return t.lang
}
