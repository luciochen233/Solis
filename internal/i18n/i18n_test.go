package i18n

import (
	"strings"
	"testing"
)

// The areas a locale may be split into (DECISIONS.md: one per page agent).
// A new area is fine: add it here.
var knownAreas = map[string]bool{"shell": true, "home": true, "assets": true, "item": true, "found": true, "locations": true, "links": true}

// Every language loads, which means no key is defined twice (in one file or
// across a language's files).
func TestEveryLanguageLoadsWithoutDuplicateKeys(t *testing.T) {
	langs := Languages()
	if len(langs) < 2 {
		t.Fatalf("languages: %v, want en and zh at least", langs)
	}
	for _, lang := range langs {
		if _, err := New(lang); err != nil {
			t.Errorf("%s: %v", lang, err)
		}
	}
}

// en and zh have the same keys, file by file: an area's key lives in the
// same area in both languages.
func TestLanguagesHaveTheSameKeys(t *testing.T) {
	en, err := New("en")
	if err != nil {
		t.Fatal(err)
	}
	for _, lang := range Languages() {
		if lang == "en" {
			continue
		}
		other, err := New(lang)
		if err != nil {
			t.Fatal(err)
		}
		for _, k := range en.Keys() {
			if !other.Has(k) {
				t.Errorf("%s lacks %q (en has it in %s)", lang, k, en.Source(k))
				continue
			}
			want := strings.Replace(en.Source(k), "en", lang, 1)
			if got := other.Source(k); got != want {
				t.Errorf("%q is in %s for en but in %s for %s", k, en.Source(k), got, lang)
			}
		}
		for _, k := range other.Keys() {
			if !en.Has(k) {
				t.Errorf("en lacks %q (%s has it in %s)", k, lang, other.Source(k))
			}
		}
	}
}

func TestAreaFilesHaveKnownNames(t *testing.T) {
	for _, lang := range Languages() {
		files, _ := Files(lang)
		for _, f := range files {
			parts := strings.Split(strings.TrimSuffix(f, ".json"), ".")
			if len(parts) == 1 {
				continue
			}
			if len(parts) != 2 || !knownAreas[parts[1]] {
				t.Errorf("locale file %s: want <lang>.json or <lang>.<area>.json with a known area", f)
			}
		}
	}
}

func TestDecodeFlatRefusesDuplicates(t *testing.T) {
	if _, err := decodeFlat([]byte(`{"a": "1", "b": "2", "a": "3"}`)); err == nil {
		t.Error("a key twice in one file was accepted")
	}
	if _, err := decodeFlat([]byte(`{"a": 1}`)); err == nil {
		t.Error("a number value was accepted")
	}
	got, err := decodeFlat([]byte(`{"a": "1", "b": "two"}`))
	if err != nil || len(got) != 2 || got[1].value != "two" {
		t.Errorf("decodeFlat: %v %v", got, err)
	}
}

func TestFormatting(t *testing.T) {
	tr := &Translator{messages: map[string]string{"x": "%d items in %s"}}
	if got := tr.Tf("x", 3, "Box"); got != "3 items in Box" {
		t.Errorf("Tf: %q", got)
	}
	tr.messages["y"] = "Moved to %s from %s"
	if got := tr.TF("y", "A", "B"); got != "Moved to A from B" {
		t.Errorf("TF: %q", got)
	}
	if got := tr.T("missing.key"); got != "missing.key" {
		t.Errorf("T of a missing key: %q", got)
	}
}
