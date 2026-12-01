package unidash

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPlaceField(t *testing.T) {
	t.Parallel()
	base := `{"api": 1, "name": "Weather", "version": "1.0.0", "actions": [{"name": "edit", "label": "Edit", "hidden": true},
		{"name": "geocode", "label": "Find", "hidden": true, "returns": "json"}, {"name": "say", "label": "Say"}],
		"records": {"places": {"key": "id", "write": "edit", "columns": {"id": "text", "place": "json"}}}, "forms": {"place": %s}}`
	for _, c := range []struct{ form, want string }{
		{`{"table": "places", "fields": [{"key": "place", "type": "place", "search": "geocode"}]}`, ""},
		{`{"table": "places", "fields": [{"key": "place", "type": "place"}]}`, ""}, // coordinates and the browser's position only
		{`{"table": "places", "fields": [{"key": "place", "type": "place", "search": "find"}]}`, `search "find" isn't one of the module's actions that returns json`},
		{`{"table": "places", "fields": [{"key": "place", "type": "ref", "ref": "p"}], "defs": {"p": {"type": "place", "search": "say"}}}`, `search "say" isn't`},
	} {
		var m Manifest
		if err := json.Unmarshal([]byte(strings.Replace(base, "%s", c.form, 1)), &m); err != nil {
			t.Fatal(err)
		}
		err := m.check("weather")
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s: got %v, want %q", c.form, err, c.want)
		}
	}
}
