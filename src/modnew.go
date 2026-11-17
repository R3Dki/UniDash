package unidash

// unidash module new writes a small working module of one kind, for an author to change: module.json, run, README.md
// and test.json, ready for "unidash module dev", "check" and "test" (docs/modules.md, the guide).

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

func moduleNewCmd(args []string) {
	fl := flag.NewFlagSet("module new", flag.ExitOnError)
	kind := fl.String("kind", "data", "data (prints readings), log (log lines), action (a button), source (a server source) or push (readings devices push)")
	parent := fl.String("dir", ".", "the folder to make the module's folder in")
	names := flagsAnywhere(fl, args)
	if len(names) != 1 {
		log.Fatal("usage: unidash module new NAME [-kind data|log|action|source|push] [-dir PATH]")
	}
	dir := filepath.Join(*parent, names[0])
	if err := newModule(dir, *kind); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Made %s (-kind %s). Try it with:\n  unidash module dev %s\n", dir, *kind, dir)
}

// flagsAnywhere parses fl's flags from args, also after the positional arguments it returns, so commands read like
// "unidash module dev ./hello -port 8090".
func flagsAnywhere(fl *flag.FlagSet, args []string) (pos []string) {
	for {
		fl.Parse(args)
		args = fl.Args()
		if len(args) == 0 {
			return pos
		}
		pos, args = append(pos, args[0]), args[1:]
	}
}

// newModule writes a module of kind into dir, which must not exist yet; its base name is the module's id.
func newModule(dir, kind string) error {
	id := filepath.Base(dir)
	if !nameRe.MatchString(id) || id == "agent" {
		return fmt.Errorf("%q: a module's name is lowercase letters, digits and dashes, up to 64, and not agent", id)
	}
	files := scaffolds[kind]
	if files == nil {
		return fmt.Errorf("-kind is data, log, action, source or push, not %q", kind)
	}
	if _, err := os.Stat(dir); err == nil {
		return fmt.Errorf("%s already exists", dir)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	title := strings.ToUpper(id[:1]) + strings.ReplaceAll(id[1:], "-", " ")
	for name, body := range files {
		mode := os.FileMode(0o644)
		if name == "run" {
			mode = 0o755
		}
		body = strings.NewReplacer("{{id}}", id, "{{title}}", title).Replace(body)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), mode); err != nil {
			return err
		}
	}
	return nil
}

// scaffoldReadme is every kind's README.md.
const scaffoldReadme = `# {{title}}

{{what}}

- module.json: what it is, its settings, what it saves and how its widget looks (its "layout").
- run: the program; every line it prints is a message.
- test.json: what "unidash module test" checks.

Try it while you change it, in a throwaway UniDash that reloads on every save:

    unidash module dev .

Check and test it, as CI would:

    unidash module check .
    unidash module test .

See docs/modules.md in UniDash for everything a module can do.
`

func readme(what string) string { return strings.Replace(scaffoldReadme, "{{what}}", what, 1) }

// scaffolds are the files of each kind of module; {{id}} and {{title}} are filled in.
var scaffolds = map[string]map[string]string{
	"data": {
		"README.md": readme("Reports this machine's load average every few seconds, and keeps its history."),
		"module.json": `{
  "api": 1,
  "name": "{{title}}",
  "version": "0.1.0",
  "description": "This machine's load average.",
  "capabilities": ["read"],
  "size": [4, 3],
  "settings": [
    { "key": "every", "label": "Seconds between readings", "hint": "Default 5" }
  ],
  "table": { "load": "real", "load5": "real" },
  "layout": [
    { "element": "stat", "label": "Load", "value": "load", "digits": 2, "sub": "5 minutes: {load5|2}" },
    { "element": "chart", "series": [{ "key": "load", "label": "1 minute" }, { "key": "load5", "label": "5 minutes" }], "min": 0 }
  ]
}
`,
		"run": `#!/bin/sh
# Prints a message, one line of JSON, every few seconds, for as long as it runs. UniDash keeps the fields its
# "table" names, and draws the widget from its "layout".
every=${SETTING_EVERY:-5}
while :; do
	read -r one five _ </proc/loadavg
	printf '{"load":%s,"load5":%s}\n' "$one" "$five"
	sleep "$every"
done
`,
		"test.json": `{
  "cases": [
    { "name": "prints the load", "settings": { "every": "1" }, "for": "3s", "expect": { "fields": ["load", "load5"] } }
  ]
}
`,
	},
	"log": {
		"README.md": readme("Writes a log line every few seconds; UniDash keeps them in its log store, searchable."),
		"module.json": `{
  "api": 1,
  "name": "{{title}}",
  "version": "0.1.0",
  "description": "An example log: a line every few seconds.",
  "capabilities": ["read"],
  "size": [6, 4],
  "keep": 200,
  "settings": [
    { "key": "every", "label": "Seconds between lines", "hint": "Default 5" }
  ],
  "logs": { "labels": { "job": "" } },
  "layout": [
    { "element": "logs", "source": "job" }
  ]
}
`,
		"run": `#!/bin/sh
# Prints log lines as JSON: the text, its level and labels ("logs" in module.json says where each is). A plain line
# of text works too.
every=${SETTING_EVERY:-5}
n=0
while :; do
	n=$((n + 1))
	level=info
	[ $((n % 5)) -eq 0 ] && level=warn
	printf '{"line":"tick %d","level":"%s","labels":{"job":"{{id}}"}}\n' "$n" "$level"
	sleep "$every"
done
`,
		"test.json": `{
  "cases": [
    { "name": "writes lines", "settings": { "every": "1" }, "for": "3s", "expect": { "fields": ["line", "level"] } }
  ]
}
`,
	},
	"action": {
		"README.md": readme("Shows a greeting, with a button that runs its hello action. Declare the control capability once an action changes the machine."),
		"module.json": `{
  "api": 1,
  "name": "{{title}}",
  "version": "0.1.0",
  "description": "A greeting and a button.",
  "capabilities": ["read"],
  "interval": 30,
  "settings": [
    { "key": "greeting", "label": "Greeting", "hint": "Default Hello" }
  ],
  "actions": [
    { "name": "hello", "label": "Say hello" }
  ],
  "layout": [
    { "element": "text", "text": "{greeting}!", "size": "lg" },
    { "element": "text", "text": "Updated {time|time}", "muted": true },
    { "element": "button", "label": "Say hello", "action": "hello", "args": { "name": "UniDash" } }
  ]
}
`,
		"run": `#!/bin/sh
# Without arguments it prints one message and exits; UniDash runs it again every "interval" seconds.
# "run hello" is the hello action: its arguments come as ARG_<NAME>, and what it prints is shown to whoever
# pressed the button. A failing action exits non-zero, with the reason on stderr.
greeting=${SETTING_GREETING:-Hello}
case "$1" in
"")
	printf '{"greeting":"%s","time":%s}\n' "$greeting" "$(date +%s)"
	;;
hello)
	echo "$greeting, ${ARG_NAME:-world}!"
	;;
*)
	echo "no action $1" >&2
	exit 1
	;;
esac
`,
		"test.json": `{
  "cases": [
    { "name": "prints a greeting", "for": "2s", "expect": { "fields": ["greeting", "time"] } },
    { "name": "says hello", "action": "hello", "args": { "name": "test" }, "expect": { "output": "Hello, test!" } }
  ]
}
`,
	},
	"push": {
		"README.md": readme("A server source that devices push readings to, a temperature and humidity sensor say: each push is a message. Add it under Server settings, Server sources, and make its key with Push key."),
		"module.json": `{
  "api": 1,
  "name": "{{title}}",
  "version": "0.1.0",
  "description": "Readings a device pushes: temperature and humidity.",
  "runs": ["server"],
  "capabilities": ["read"],
  "push": "message",
  "interval": 3600,
  "table": { "temp": "real", "hum": "real" },
  "layout": [
    { "element": "stat", "label": "Temperature", "value": "temp", "digits": 1, "unit": "°C", "sub": "Humidity {hum|0} %" },
    { "element": "chart", "series": [{ "key": "temp", "label": "°C" }] }
  ]
}
`,
		"run": `#!/bin/sh
# With "push": "message" each push is a message as it is (a JSON body, or a GET's fields, numbers as numbers):
#   curl -H "Authorization: Bearer <key>" -d '{"temp": 21.5, "hum": 40}' <address>/api/push/<source>
#   curl "<address>/api/push/<source>?key=<key>&temp=21.5&hum=40"
# so the script has nothing to do. For a device with its own format, say "push": "stdin" instead and read the
# pushes here, one JSON line each, printing messages (see "Pushes from devices" in docs/modules.md).
exit 0
`,
		"test.json": `{
  "cases": [
    { "name": "takes a reading", "pushes": [{ "query": { "temp": "21.5", "hum": "40" } }],
      "expect": { "values": { "temp": 21.5, "hum": 40 } } }
  ]
}
`,
	},
	"source": {
		"README.md": readme("A server source: counts the files in a folder on the server. Add it once per folder under Server settings, Server sources; each keeps its own history."),
		"module.json": `{
  "api": 1,
  "name": "{{title}}",
  "version": "0.1.0",
  "description": "How many files a folder on the server has.",
  "runs": ["server"],
  "capabilities": ["read"],
  "interval": 10,
  "settings": [
    { "key": "path", "label": "Folder", "hint": "Default /tmp" }
  ],
  "table": { "path": "text", "files": "int" },
  "history": { "key": ["path"] },
  "layout": [
    { "element": "stat", "label": "{path}", "value": "files", "unit": "files" },
    { "element": "sparkline", "value": "files" }
  ]
}
`,
		"run": `#!/bin/sh
# Prints one message and exits; UniDash runs it again every "interval" seconds. Each server source made from it
# has its own settings, as SETTING_<KEY>.
dir=${SETTING_PATH:-/tmp}
if [ ! -d "$dir" ]; then
	echo "no folder $dir" >&2
	exit 1
fi
printf '{"path":"%s","files":%d}\n' "$dir" "$(ls -A "$dir" | wc -l)"
`,
		"test.json": `{
  "cases": [
    { "name": "counts files", "settings": { "path": "/" }, "for": "2s", "expect": { "fields": ["path", "files"] } }
  ]
}
`,
	},
}
