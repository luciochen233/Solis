package server

import (
	"database/sql"
	"embed"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"log"
	"path"
	"sort"
	"strings"
	"time"

	"Solis/internal/db"
	"Solis/internal/i18n"
)

//go:embed all:templates
var templateFS embed.FS

//go:embed all:static
var staticFS embed.FS

// templateSets holds one parsed set per language and page: templateSets["zh"]["items.html"].
// Every set has its own T, bound to that language, so a page renders in the
// language render chose for the request (see langFor).
var templateSets map[string]map[string]*template.Template

// translators holds every language Solis has, by code ("en", "zh").
var translators map[string]*i18n.Translator

// defaultLang is the configured [server] language.
var defaultLang = "en"

// Files of templates/ that are not pages of their own.
var (
	// standalonePages render by their own name, without base.html.
	standalonePages = map[string]bool{"login.html": true}
	// sharedFiles are parsed into every page's set (besides templates/partials/*.html).
	sharedFiles = []string{"label_dialog.html", "qr_dialog.html"}
)

// itemStatuses are the five stored statuses, in display order.
var itemStatuses = []string{"In Use", "In Storage", "Borrowed", "Lost", "Disposed"}

var statusClasses = map[string]string{
	"In Use":     "s-success",
	"In Storage": "s-info",
	"Borrowed":   "s-warning",
	"Lost":       "s-danger",
	"Disposed":   "s-neutral",
}

var statusKeys = map[string]string{
	"In Use":     "status.in_use",
	"In Storage": "status.in_storage",
	"Borrowed":   "status.borrowed",
	"Lost":       "status.lost",
	"Disposed":   "status.disposed",
}

// statusClass maps a stored status to its state class (.pill / .word / .dot).
func statusClass(status string) string {
	if c, ok := statusClasses[status]; ok {
		return c
	}
	return "s-neutral"
}

// statusKey maps a stored status to its i18n key; an unknown status is
// returned as it is (T then shows it unchanged).
func statusKey(status string) string {
	if k, ok := statusKeys[status]; ok {
		return k
	}
	return status
}

// templateFuncs lets a file of this package add template funcs of its own
// from an init() (brandcolors.go does): templateFuncs["inkFor"] = inkFor.
// They are merged into every set; a name here never replaces a built-in one.
var templateFuncs = template.FuncMap{}

// baseFuncs are the template funcs that do not depend on the language.
func baseFuncs() template.FuncMap {
	funcs := builtinFuncs()
	for k, v := range templateFuncs {
		if _, taken := funcs[k]; !taken {
			funcs[k] = v
		}
	}
	return funcs
}

func builtinFuncs() template.FuncMap {
	return template.FuncMap{
		"asset":       assetURL,
		"statusClass": statusClass,
		"statusKey":   statusKey,
		"statuses":    func() []string { return itemStatuses },
		"safeJS": func(s string) template.JS {
			return template.JS(s)
		},
		"formatPrice": func(p any) string {
			switch v := p.(type) {
			case float64:
				return fmt.Sprintf("$%.2f", v)
			case sql.NullFloat64:
				if v.Valid {
					return fmt.Sprintf("$%.2f", v.Float64)
				}
			}
			return ""
		},
		"formatDate": func(d any) string {
			if d == nil {
				return ""
			}
			switch v := d.(type) {
			case string:
				if v == "" {
					return ""
				}
				t, err := time.Parse("2006-01-02 15:04:05", v)
				if err == nil {
					return t.Format("Jan 02, 2006")
				}
				t, err = time.Parse("2006-01-02", v)
				if err == nil {
					return t.Format("Jan 02, 2006")
				}
				return v
			case time.Time:
				if v.IsZero() {
					return ""
				}
				return v.Format("Jan 02, 2006")
			case sql.NullString:
				if v.Valid && v.String != "" {
					t, err := time.Parse("2006-01-02", v.String)
					if err == nil {
						return t.Format("Jan 02, 2006")
					}
					return v.String
				}
			}
			return ""
		},
		"dict": func(values ...interface{}) (map[string]interface{}, error) {
			if len(values)%2 != 0 {
				return nil, fmt.Errorf("invalid dict call")
			}
			dict := make(map[string]interface{}, len(values)/2)
			for i := 0; i < len(values); i += 2 {
				key, ok := values[i].(string)
				if !ok {
					return nil, fmt.Errorf("dict keys must be strings")
				}
				dict[key] = values[i+1]
			}
			return dict, nil
		},
		"mapURL":  MapURL,
		"ipPlace": func(r db.FoundReport) string { return IPPlace(&r) },
		"hasTag": func(itemTags []db.Tag, tagID int64) bool {
			for _, t := range itemTags {
				if t.ID == tagID {
					return true
				}
			}
			return false
		},
	}
}

// langFuncs are the funcs bound to one language.
//
//	{{T "key"}}                     the string
//	{{TF "key" 3 "Box"}}            fmt.Sprintf of the string ("%d items in %s")
//	{{Tn "move.title" 3}}           plural: "move.title_one" when n is 1 (if defined), else "move.title" with n first
//	{{TMap "js." "move."}}          every key with one of these prefixes, as a map (JSON inside a
//	                                <script type="application/json" data-i18n> block, for Solis.t)
func langFuncs(tr *i18n.Translator) template.FuncMap {
	return template.FuncMap{
		"T":  tr.T,
		"TF": tr.Tf,
		"Tn": func(key string, n int, args ...any) string {
			if n == 1 && tr.Has(key+"_one") {
				return fmt.Sprintf(tr.T(key+"_one"), args...)
			}
			return fmt.Sprintf(tr.T(key), append([]any{n}, args...)...)
		},
		"TMap": func(prefixes ...string) map[string]string {
			out := map[string]string{}
			for _, k := range tr.Keys() {
				for _, p := range prefixes {
					if strings.HasPrefix(k, p) {
						out[k] = tr.T(k)
						break
					}
				}
			}
			return out
		},
	}
}

// pageFiles lists the templates/*.html files that are pages (everything but
// base.html, the shared files and the standalone pages), plus the standalone ones.
func pageFiles() (layout, standalone []string) {
	entries, _ := fs.ReadDir(templateFS, "templates")
	shared := map[string]bool{"base.html": true}
	for _, f := range sharedFiles {
		shared[f] = true
	}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || path.Ext(name) != ".html" || shared[name] {
			continue
		}
		if standalonePages[name] {
			standalone = append(standalone, name)
		} else {
			layout = append(layout, name)
		}
	}
	sort.Strings(layout)
	return layout, standalone
}

func partialFiles() []string {
	matches, _ := fs.Glob(templateFS, "templates/partials/*.html")
	sort.Strings(matches)
	return matches
}

// initTemplates parses every page once per language. The translator passed in
// is the configured language (the default for admin pages); the others are
// loaded here. It panics on a template that does not parse, as before.
func initTemplates(translator *i18n.Translator) {
	defaultLang = translator.Lang()
	translators = map[string]*i18n.Translator{defaultLang: translator}
	for _, lang := range i18n.Languages() {
		if translators[lang] != nil {
			continue
		}
		tr, err := i18n.New(lang)
		if err != nil {
			log.Printf("Warning: locale %q does not load: %v", lang, err)
			continue
		}
		translators[lang] = tr
	}

	layout, standalone := pageFiles()
	partials := partialFiles()
	templateSets = map[string]map[string]*template.Template{}
	for lang, tr := range translators {
		funcs := baseFuncs()
		for k, v := range langFuncs(tr) {
			funcs[k] = v
		}
		sets := map[string]*template.Template{}
		for _, page := range layout {
			files := append([]string{"templates/base.html"}, partials...)
			for _, f := range sharedFiles {
				files = append(files, "templates/"+f)
			}
			files = append(files, "templates/"+page)
			sets[page] = template.Must(template.New("").Funcs(funcs).ParseFS(templateFS, files...))
		}
		for _, page := range standalone {
			files := append(append([]string{}, partials...), "templates/"+page)
			sets[page] = template.Must(template.New("").Funcs(funcs).ParseFS(templateFS, files...))
		}
		templateSets[lang] = sets
	}
}

// translatorFor returns the translator of a language, falling back to the default.
func translatorFor(lang string) *i18n.Translator {
	if tr, ok := translators[lang]; ok {
		return tr
	}
	if tr, ok := translators[defaultLang]; ok {
		return tr
	}
	// Templates not initialised (a test that never renders): load on demand.
	tr, err := i18n.New(defaultLang)
	if err != nil {
		tr, _ = i18n.New("en")
	}
	return tr
}

// renderTemplate executes a page in a language into w.
func renderTemplate(w io.Writer, lang, name string, data any) error {
	sets, ok := templateSets[lang]
	if !ok {
		sets = templateSets[defaultLang]
	}
	t, ok := sets[name]
	if !ok {
		return fmt.Errorf("template %q not found", name)
	}
	if standalonePages[name] {
		return t.ExecuteTemplate(w, name, data)
	}
	return t.ExecuteTemplate(w, "base.html", data)
}
