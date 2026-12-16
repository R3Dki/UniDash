package unidash

// Custom elements: layout elements a module brings in its module.json's "elements" (docs/modules.md, Custom
// elements). A template is built-in elements (and other templates) with {param.name} filled in where it's used; a
// script element is drawn by the module's elements.js on dashboards, and by its fallback in reports. Both are expanded
// when the module loads, so every reader of a layout (reports, checks, history keys, the browser) sees built-in
// elements and "script" ones only. web/layout-data.js's expand does the same for layouts a widget.js builds itself.

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// ElementDef is one of a module's custom elements.
type ElementDef struct {
	Description string           `json:"description,omitempty"`
	Params      map[string]any   `json:"params,omitempty"`   // name → default; null: every use must give it
	Layout      []map[string]any `json:"layout,omitempty"`   // a template's elements
	Script      bool             `json:"script,omitempty"`   // drawn by elements.js on dashboards
	Fallback    []map[string]any `json:"fallback,omitempty"` // a script element's, in reports
}

var (
	// customNameRe: a custom element's name has a dash, which built-in names never will, so the two can't clash.
	customNameRe = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)+$`)
	paramNameRe  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,39}$`)
	paramRe      = regexp.MustCompile(`\{param\.([A-Za-z0-9_]+)\}`)
	oneParamRe   = regexp.MustCompile(`^\{param\.([A-Za-z0-9_]+)\}$`)
)

const (
	maxCustomElements = 32   // a module's
	maxCustomNest     = 8    // custom elements inside custom elements
	maxExpanded       = 1000 // elements a layout may grow to, so templates using templates can't blow up
)

// expandElements checks the module's custom elements and puts them into its layouts and its widgets'.
func (m *Manifest) expandElements(bad func(key, format string, a ...any)) {
	if len(m.Elements) > maxCustomElements {
		bad("elements", "up to %d", maxCustomElements)
		return
	}
	for _, name := range slices.Sorted(maps.Keys(m.Elements)) {
		if err := checkElementDef(name, m.Elements[name]); err != nil {
			bad("elements."+name, "%v", err)
			return
		}
	}
	do := func(list *[]map[string]any, key string) {
		out, err := expandLayout(*list, m.Elements)
		if err != nil {
			bad(key, "%v", err)
			*list = nil // the error says it all: no follow-up errors about elements it doesn't know
			return
		}
		*list = out
	}
	do(&m.Layout, "layout")
	for i := range m.Widgets {
		do(&m.Widgets[i].Layout, fmt.Sprintf("widgets[%d].layout", i))
	}
}

// checkElementDef checks a custom element's declaration on its own; its uses are checked as they're expanded.
func checkElementDef(name string, d *ElementDef) error {
	switch {
	case d == nil:
		return errors.New("is an object with params and a layout, or script: true")
	case len(name) > 40 || !customNameRe.MatchString(name):
		return errors.New("a custom element's name is lowercase letters and digits with a dash, like temp-pair: built-in names never have one")
	case len(d.Params) > 32:
		return errors.New("params: up to 32")
	case d.Script && len(d.Layout) > 0:
		return errors.New("a script element has a fallback for reports, not a layout")
	case !d.Script && len(d.Layout) == 0:
		return errors.New("a template needs a layout (or script: true, drawn by elements.js)")
	case !d.Script && len(d.Fallback) > 0:
		return errors.New("fallback is for script elements: a template is drawn in reports as it is")
	}
	for p := range d.Params {
		if !paramNameRe.MatchString(p) || p == "element" || p == "when" {
			return fmt.Errorf("params: %q isn't a parameter name (letters, digits and _; not element or when)", p)
		}
	}
	var missing error
	walkStrings(func(s string) {
		for _, mm := range paramRe.FindAllStringSubmatch(s, -1) {
			if _, ok := d.Params[mm[1]]; !ok && missing == nil {
				missing = fmt.Errorf("{param.%s} isn't one of its params", mm[1])
			}
		}
	}, d.Layout, d.Fallback)
	return missing
}

// walkStrings calls fn with every text in v, however deep.
func walkStrings(fn func(string), v ...any) {
	var walk func(any)
	walk = func(x any) {
		switch y := x.(type) {
		case string:
			fn(y)
		case []any:
			for _, z := range y {
				walk(z)
			}
		case map[string]any:
			for _, z := range y {
				walk(z)
			}
		case []map[string]any:
			for _, z := range y {
				walk(z)
			}
		}
	}
	for _, x := range v {
		walk(x)
	}
}

// expandLayout is list with its custom elements expanded: a template's layout with the use's params filled in (one
// element as it is, several in a col), a script element as {"element": "script", "name", "params", "items": its
// fallback}. A use's "when" goes on what it becomes. It never changes list.
func expandLayout(list []map[string]any, defs map[string]*ElementDef) ([]map[string]any, error) {
	if len(defs) == 0 {
		return list, nil
	}
	n := 0
	return expandIn(list, defs, nil, &n)
}

func expandIn(list []map[string]any, defs map[string]*ElementDef, stack []string, n *int) ([]map[string]any, error) {
	out := make([]map[string]any, 0, len(list))
	for _, el := range list {
		if *n++; *n > maxExpanded {
			return nil, fmt.Errorf("its custom elements make more than %d elements", maxExpanded)
		}
		name := optS(el, "element")
		d := defs[name]
		if d == nil || name == "" {
			if !containerElements[name] {
				out = append(out, el)
				continue
			}
			items, err := expandItems(el["items"], defs, stack, n)
			if err != nil {
				return nil, err
			}
			c := maps.Clone(el)
			if items != nil {
				c["items"] = items
			}
			out = append(out, c)
			continue
		}
		if slices.Contains(stack, name) {
			return nil, fmt.Errorf("%s uses itself (%s)", name, strings.Join(append(stack, name), " → "))
		}
		if len(stack) >= maxCustomNest {
			return nil, fmt.Errorf("custom elements nest up to %d deep", maxCustomNest)
		}
		vals := make(map[string]any, len(d.Params))
		for k, v := range el {
			if k == "element" || k == "when" {
				continue
			}
			if _, ok := d.Params[k]; !ok {
				return nil, fmt.Errorf("%s: %q isn't one of its params", name, k)
			}
			vals[k] = v
		}
		for _, k := range slices.Sorted(maps.Keys(d.Params)) {
			if _, ok := vals[k]; !ok {
				if d.Params[k] == nil {
					return nil, fmt.Errorf("%s needs %q", name, k)
				}
				vals[k] = d.Params[k]
			}
		}
		when, hasWhen := el["when"]
		inner := append(slices.Clip(stack), name)
		var got map[string]any
		if d.Script {
			got = map[string]any{"element": "script", "name": name, "params": vals}
			if d.Fallback != nil {
				fb, err := expandIn(fillParams(d.Fallback, vals), defs, inner, n)
				if err != nil {
					return nil, err
				}
				got["items"] = toAny(fb)
			}
		} else {
			body, err := expandIn(fillParams(d.Layout, vals), defs, inner, n)
			if err != nil {
				return nil, err
			}
			if _, has := body[0]["when"]; len(body) == 1 && !(hasWhen && has) {
				got = maps.Clone(body[0])
			} else {
				got = map[string]any{"element": "col", "items": toAny(body)}
			}
		}
		if hasWhen {
			got["when"] = when
		}
		out = append(out, got)
	}
	return out, nil
}

// expandItems expands a container's items, nil when it has none.
func expandItems(items any, defs map[string]*ElementDef, stack []string, n *int) ([]any, error) {
	list, ok := items.([]any)
	if !ok {
		return nil, nil
	}
	els := make([]map[string]any, 0, len(list))
	for _, it := range list {
		m, ok := it.(map[string]any)
		if !ok {
			return nil, errors.New("items are elements")
		}
		els = append(els, m)
	}
	got, err := expandIn(els, defs, stack, n)
	return toAny(got), err
}

func toAny(list []map[string]any) []any {
	out := make([]any, len(list))
	for i, m := range list {
		out[i] = m
	}
	return out
}

// fillParams is a template's elements with each {param.name} filled in: a text that's one alone takes the value as
// it is (a number, a list), others take it as text.
func fillParams(list []map[string]any, vals map[string]any) []map[string]any {
	out := make([]map[string]any, len(list))
	for i, el := range list {
		out[i], _ = fillParam(el, vals).(map[string]any)
	}
	return out
}

func fillParam(v any, vals map[string]any) any {
	switch x := v.(type) {
	case string:
		if !strings.Contains(x, "{param.") {
			return x
		}
		if mm := oneParamRe.FindStringSubmatch(x); mm != nil {
			if p, ok := vals[mm[1]]; ok {
				return p
			}
		}
		return paramRe.ReplaceAllStringFunc(x, func(s string) string {
			p, ok := vals[s[7:len(s)-1]]
			switch {
			case !ok:
				return s
			case p == nil:
				return ""
			}
			return fmtRaw(p)
		})
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = fillParam(x[i], vals)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, y := range x {
			out[k] = fillParam(y, vals)
		}
		return out
	}
	return v
}
