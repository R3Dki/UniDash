package unidash

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// TestBundledThemes: every theme in web/themes has a button in Dashboard settings → Style under the name its sheet
// gives, saves on a dashboard, draws in reports by name (Paper without cards, as it shows on the page), and has a
// wallpaper only from the shaders that come with UniDash.
func TestBundledThemes(t *testing.T) {
	files, err := webFiles.ReadDir("web/themes")
	if err != nil || len(files) == 0 {
		t.Fatalf("no bundled themes: %v", err)
	}
	app, _ := webFiles.ReadFile("web/app.js")
	shaders, _ := webFiles.ReadFile("web/shaders.js")
	var builtIn, listed []string // shaders.js's BUILT_IN, and app.js's SHADERS that the settings and themes may name
	for _, m := range regexp.MustCompile(`(?m)^  (\w+): (?:\w+ \+ )*` + "`").FindAllSubmatch(shaders, -1) {
		builtIn = append(builtIn, string(m[1]))
	}
	if m := regexp.MustCompile(`const SHADERS = \[([^\]]+)\]`).FindSubmatch(app); m != nil {
		for _, s := range strings.Split(string(m[1]), ",") {
			listed = append(listed, strings.Trim(strings.TrimSpace(s), "'"))
		}
	}
	if len(builtIn) < 12 || !slices.Equal(builtIn, listed) {
		t.Errorf("app.js's SHADERS %v aren't shaders.js's built-in ones %v", listed, builtIn)
	}
	for _, f := range files {
		css, _ := webFiles.ReadFile("web/themes/" + f.Name())
		m := themeNameRe.FindSubmatch(css)
		if m == nil {
			t.Errorf("%s has no Name:", f.Name())
			continue
		}
		name := strings.TrimSpace(string(m[1]))
		if !strings.Contains(string(app), "{ name: '"+name+"', file: '"+f.Name()+"'") {
			t.Errorf("%s (%s) has no button in app.js's THEMES", f.Name(), name)
		}
		theme := map[string]string{"sheet": string(css), "sheetName": name}
		if err := checkDashboard(&Dashboard{Slug: "d", Name: "D", Theme: theme}); err != nil {
			t.Errorf("%s doesn't save: %v", name, err)
		}
		if flat := themeOf(map[string]string{}, name).flat; flat != (name == "Paper") {
			t.Errorf("%s: reports draw cards %v", name, !flat)
		}
		if m := regexp.MustCompile(`--shader: *([\w-]+)`).FindSubmatch(css); m != nil && !slices.Contains(builtIn, string(m[1])) {
			t.Errorf("%s's wallpaper %s isn't a built-in shader", name, m[1])
		}
	}
	if bundledTheme("Midnight") == nil || bundledTheme("Nope") != nil || bundledTheme("") != nil {
		t.Error("Midnight is UniDash's own look, and only bundled themes are found by name")
	}
	reports, _ := webFiles.ReadFile("web/reports.js")
	line := regexp.MustCompile(`const THEMES = .*`).Find(reports)
	for _, m := range regexp.MustCompile(`\['([\w ]+)', '`).FindAllSubmatch(line, -1) {
		if bundledTheme(string(m[1])) == nil {
			t.Errorf("the reports form offers %s, which isn't a bundled theme", m[1])
		}
	}
}
