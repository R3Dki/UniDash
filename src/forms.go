package unidash

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
)

// Form is one of a module's "forms": a dialog that edits a row of one of its records tables, field by field, opened by
// a layout's button ({"form": "<name>", "key": "{id}"}); web/ui-form.js draws it and web/form-data.js says what its
// fields mean. Its top fields' keys are the table's columns.
type Form struct {
	Table  string                    `json:"table"`
	Title  string                    `json:"title,omitempty"`
	Prefix string                    `json:"prefix,omitempty"` // a new row's key starts with it
	Fields []map[string]any          `json:"fields"`
	Defs   map[string]map[string]any `json:"defs,omitempty"` // fields a "ref" names, so a field can hold itself
	New    map[string]any            `json:"new,omitempty"`  // a new row's values
}

var formTypes = map[string]bool{"text": true, "number": true, "bool": true, "select": true, "days": true, "monthDays": true, "time": true,
	"date": true, "datetime": true, "duration": true, "list": true, "group": true, "choice": true, "ref": true, "map": true, "matchers": true,
	"value": true, "place": true, "json": true}

var formFroms = map[string]bool{"feeds": true, "actions": true, "chains": true}

// formKeyRe is a field's key: a column at the top (keyRe, which this takes), a key of the JSON inside one below.
var formKeyRe = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

// checkForm says what's wrong with a form: its table, and each field's kind and what that kind needs.
func (m *Manifest) checkForm(name string, f Form, bad func(key, format string, a ...any)) {
	k := "forms." + name
	if !keyRe.MatchString(name) {
		bad(k, "bad form name %q: lowercase letters, digits and _", name)
	}
	rt, ok := m.Records[f.Table]
	switch {
	case !ok:
		bad(k+".table", "%q isn't one of the module's records tables", f.Table)
	case rt.Write == "":
		bad(k+".table", "%s has no write action, so nobody but the module may change it", f.Table)
	}
	if len(f.Fields) == 0 {
		bad(k+".fields", "a form needs fields")
	}
	for d, def := range f.Defs {
		if !keyRe.MatchString(d) {
			bad(k+".defs."+d, "bad name: lowercase letters, digits and _")
		}
		checkField(def, k+".defs."+d, f.Defs, false, bad)
	}
	for i, fl := range f.Fields {
		checkField(fl, fmt.Sprintf("%s.fields[%d]", k, i), f.Defs, true, bad)
	}
	for _, s := range placeSearches(f) { // the place field presses it for what it finds, and reads the answer as data
		if !slices.ContainsFunc(m.Actions, func(a Action) bool { return a.Name == s && a.Returns == "json" }) {
			bad(k, "a place field's search %q isn't one of the module's actions that returns json", s)
		}
	}
	if ok {
		for _, c := range formKeys(map[string]any{"type": "group", "fields": anyList(f.Fields)}, f.Defs, 0) {
			if _, has := rt.Columns[c]; !has || c == rt.Key {
				bad(k+".fields", "%q isn't a column of %s it may write (the key column is the row's key)", c, f.Table)
			}
		}
	}
}

func anyList(l []map[string]any) []any {
	out := make([]any, len(l))
	for i, x := range l {
		out[i] = x
	}
	return out
}

// checkField checks one field: keyed says it sits in an object, where a field other than an inline group or choice
// needs a key.
func checkField(f map[string]any, k string, defs map[string]map[string]any, keyed bool, bad func(key, format string, a ...any)) {
	typ := cmpOrS(optS(f, "type"), "text")
	if !formTypes[typ] {
		bad(k+".type", "%q isn't a kind of field", typ)
		return
	}
	key, hasKey := f["key"].(string)
	if hasKey && !formKeyRe.MatchString(key) {
		bad(k+".key", "bad key %q: letters, digits and _", key)
	}
	if keyed && !hasKey && typ != "group" && typ != "choice" {
		bad(k+".key", "a %s field needs a key", typ)
	}
	switch typ {
	case "ref":
		if _, ok := defs[optS(f, "ref")]; !ok {
			bad(k+".ref", "%q isn't one of the form's defs", optS(f, "ref"))
		}
	case "select":
		if from := optS(f, "from"); from != "" && !formFroms[from] {
			bad(k+".from", "feeds, actions or chains, not %q", from)
		}
	case "group":
		fs, _ := f["fields"].([]any)
		for i, x := range fs {
			if m, ok := x.(map[string]any); ok {
				checkField(m, fmt.Sprintf("%s.fields[%d]", k, i), defs, true, bad)
			} else {
				bad(fmt.Sprintf("%s.fields[%d]", k, i), "a field is an object")
			}
		}
	case "list":
		if it, ok := f["item"].(map[string]any); ok {
			checkField(it, k+".item", defs, false, bad)
		} else if f["item"] != nil {
			bad(k+".item", "a field")
		}
	case "choice":
		vs, _ := f["variants"].([]any)
		if len(vs) == 0 {
			bad(k+".variants", "a choice needs variants")
		}
		for i, x := range vs {
			v, _ := x.(map[string]any)
			vk := fmt.Sprintf("%s.variants[%d]", k, i)
			if v == nil {
				bad(vk, "a variant is an object")
				continue
			}
			if s, ok := v["key"].(string); ok && !formKeyRe.MatchString(s) {
				bad(vk+".key", "bad key %q", s)
			}
			if fl, ok := v["field"].(map[string]any); ok {
				checkField(fl, vk+".field", defs, false, bad)
			}
			fs, _ := v["fields"].([]any)
			for j, y := range fs {
				if m, ok := y.(map[string]any); ok {
					checkField(m, fmt.Sprintf("%s.fields[%d]", vk, j), defs, true, bad)
				}
			}
		}
	}
}

// formKeys are the keys a field sets in the object it's in, as form-data.js's keysOf: its own, or an inline group's or
// choice's fields'.
func formKeys(f map[string]any, defs map[string]map[string]any, depth int) []string {
	for n := 0; optS(f, "type") == "ref" && n < 20; n++ {
		d := maps.Clone(defs[optS(f, "ref")])
		if d == nil {
			return nil
		}
		if key, ok := f["key"]; ok {
			d["key"] = key
		} else {
			delete(d, "key")
		}
		f = d
	}
	if key, ok := f["key"].(string); ok {
		return []string{key}
	}
	if depth > 20 {
		return nil
	}
	var out []string
	fields := func(l any) {
		fs, _ := l.([]any)
		for _, x := range fs {
			if m, ok := x.(map[string]any); ok {
				out = append(out, formKeys(m, defs, depth+1)...)
			}
		}
	}
	switch optS(f, "type") {
	case "group":
		fields(f["fields"])
	case "choice":
		vs, _ := f["variants"].([]any)
		for _, x := range vs {
			if v, ok := x.(map[string]any); ok {
				if s, ok := v["key"].(string); ok {
					out = append(out, s)
				}
				fields(v["fields"])
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// placeSearches are the actions a form's place fields search with, wherever they are in its fields and defs.
func placeSearches(f Form) []string {
	var out []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if s, ok := x["search"].(string); ok && x["type"] == "place" {
				out = append(out, s)
			}
			for _, y := range x {
				walk(y)
			}
		case []any:
			for _, y := range x {
				walk(y)
			}
		}
	}
	walk(anyList(f.Fields))
	for _, d := range f.Defs {
		walk(d)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func cmpOrS(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
