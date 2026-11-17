package unidash

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeLLM is a provider's API: it records each request and answers with the next step.
type fakeLLM struct {
	mu      sync.Mutex
	bodies  []map[string]any
	headers []http.Header
	steps   []func(w http.ResponseWriter)
}

func (f *fakeLLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	json.NewDecoder(r.Body).Decode(&body)
	f.mu.Lock()
	f.bodies, f.headers = append(f.bodies, body), append(f.headers, r.Header.Clone())
	if len(f.steps) == 0 {
		f.mu.Unlock()
		http.Error(w, `{"error":{"message":"no more steps"}}`, http.StatusInternalServerError)
		return
	}
	step := f.steps[0]
	f.steps = f.steps[1:]
	f.mu.Unlock()
	step(w)
}

// llmStream writes server-sent events, then [DONE] for OpenAI's shape.
func llmStream(done bool, events ...any) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range events {
			b, _ := json.Marshal(e)
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		if done {
			io.WriteString(w, "data: [DONE]\n\n")
		}
	}
}

type jsonObj = map[string]any

// antMessage is an Anthropic stream: a thinking block, then tool uses (name, input) or text.
func antMessage(text string, tools ...[2]string) []any {
	out := []any{jsonObj{"type": "message_start", "message": jsonObj{"usage": jsonObj{"input_tokens": 100, "cache_read_input_tokens": 20}}},
		jsonObj{"type": "content_block_start", "index": 0, "content_block": jsonObj{"type": "thinking", "thinking": ""}},
		jsonObj{"type": "content_block_delta", "index": 0, "delta": jsonObj{"type": "thinking_delta", "thinking": "Let me look."}},
		jsonObj{"type": "content_block_delta", "index": 0, "delta": jsonObj{"type": "signature_delta", "signature": "sig-1"}},
		jsonObj{"type": "content_block_stop", "index": 0}}
	stop := "end_turn"
	if text != "" {
		out = append(out, jsonObj{"type": "content_block_start", "index": 1, "content_block": jsonObj{"type": "text", "text": ""}},
			jsonObj{"type": "content_block_delta", "index": 1, "delta": jsonObj{"type": "text_delta", "text": text[:len(text)/2]}},
			jsonObj{"type": "content_block_delta", "index": 1, "delta": jsonObj{"type": "text_delta", "text": text[len(text)/2:]}})
	}
	for i, tl := range tools {
		n := i + 1
		out = append(out, jsonObj{"type": "content_block_start", "index": n, "content_block": jsonObj{"type": "tool_use", "id": fmt.Sprint("toolu_", n), "name": tl[0], "input": jsonObj{}}},
			jsonObj{"type": "content_block_delta", "index": n, "delta": jsonObj{"type": "input_json_delta", "partial_json": tl[1][:len(tl[1])/2]}},
			jsonObj{"type": "content_block_delta", "index": n, "delta": jsonObj{"type": "input_json_delta", "partial_json": tl[1][len(tl[1])/2:]}},
			jsonObj{"type": "content_block_stop", "index": n})
		stop = "tool_use"
	}
	return append(out, jsonObj{"type": "message_delta", "delta": jsonObj{"stop_reason": stop}, "usage": jsonObj{"output_tokens": 30}}, jsonObj{"type": "message_stop"})
}

type sseEvent struct {
	name string
	data map[string]any
}

// askAssistant sends a question as who and reads the answer's events.
func askAssistant(t *testing.T, url, who, conv, msg string) []sseEvent {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"conversation": conv, "message": msg, "context": map[string]any{"page": "/d/web", "dashboard": "web"}})
	req, _ := http.NewRequest("POST", url+"/api/assistant/chat", strings.NewReader(string(body)))
	req.AddCookie(&http.Cookie{Name: "session", Value: who})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("chat: %d %s", resp.StatusCode, b)
	}
	var out []sseEvent
	var name string
	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
			name = v
		} else if v, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
			var d map[string]any
			json.Unmarshal([]byte(v), &d)
			out = append(out, sseEvent{name, d})
		}
	}
	return out
}

func eventsNamed(evs []sseEvent, name string) (out []map[string]any) {
	for _, e := range evs {
		if e.name == name {
			out = append(out, e.data)
		}
	}
	return out
}

func callAs(t *testing.T, url, method, path, who, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url+path, strings.NewReader(body))
	req.AddCookie(&http.Cookie{Name: "session", Value: who})
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func assistantServer(t *testing.T, set AssistantSettings) (*Server, string) {
	s := testServer(t, func(st *State) {
		st.Users["admin"] = &User{Admin: true}
		st.Users["ann"] = &User{Edit: true, Modules: []string{"*"}, Dashboards: map[string]string{"web": "edit"}}
		st.Users["bob"] = &User{Modules: []string{"*"}, Dashboards: map[string]string{"web": "view"}}
		for _, u := range []string{"admin", "ann", "bob"} {
			st.Logins[hashToken(u)] = &Login{User: u}
		}
		st.Dashboards["web"] = &Dashboard{Slug: "web", Name: "Web", Saved: 1, Widgets: []*Widget{{ID: "w1", Feed: "query", W: 6, H: 4}}}
		st.Dashboards["secret"] = &Dashboard{Slug: "secret", Name: "Secret"}
		st.Assistant = set
	})
	ts := httptest.NewServer(s.handler())
	t.Cleanup(ts.Close)
	return s, ts.URL
}

// The Anthropic shape: tools run as the viewer, thinking goes back as it came, and proposals run only when approved,
// checked again then.
func TestAssistantAnthropic(t *testing.T) {
	fake := &fakeLLM{}
	llm := httptest.NewServer(fake)
	defer llm.Close()
	s, url := assistantServer(t, AssistantSettings{Provider: "anthropic", URL: llm.URL, Key: "test-key"})
	panel := func(id string) [2]string {
		return [2]string{"propose_panel", `{"dashboard":"web","widget":{"id":"` + id + `","title":"Errors","options":{"query":"{feed=\"x/y\"}"}},"title":"Add an errors panel"}`}
	}
	fake.steps = []func(http.ResponseWriter){
		llmStream(false, antMessage("", [2]string{"list_dashboards", `{}`})...),
		llmStream(false, antMessage("", panel("a1"), panel("a2"), [2]string{"propose_change", `{"method":"PUT","path":"/api/dashboards/web","body":{"name":"Web","widgets":[]},"title":"Empty it"}`})...),
		llmStream(false, antMessage("I proposed three changes.")...),
	}
	evs := askAssistant(t, url, "ann", "", "Add an errors panel")
	var text string
	for _, d := range eventsNamed(evs, "text") {
		text += d["text"].(string)
	}
	props := eventsNamed(evs, "proposal")
	if text != "I proposed three changes." || len(props) != 3 || len(eventsNamed(evs, "error")) > 0 {
		t.Fatalf("answer %q, %d proposals, events %v", text, len(props), evs)
	}
	conv := eventsNamed(evs, "conversation")[0]["id"].(string)
	p1, p2, p3 := props[0]["id"].(string), props[1]["id"].(string), props[2]["id"].(string)
	if props[0]["conversation"] != conv || p1 == p2 || !strings.HasPrefix(p1, "p") {
		t.Errorf("proposal %v: not of conversation %s, or ids that repeat", props[0], conv)
	}

	h := fake.headers[0]
	if h.Get("x-api-key") != "test-key" || h.Get("anthropic-version") != "2026-10-21" || fake.bodies[0]["fallbacks"] != nil {
		t.Errorf("headers %v, fallbacks %v", h, fake.bodies[0]["fallbacks"])
	}
	// The second request has the thinking block back as it came, and the dashboards ann may see, not the others.
	b, _ := json.Marshal(fake.bodies[1]["messages"])
	if !strings.Contains(string(b), `"signature":"sig-1"`) || !strings.Contains(string(b), `tool_result`) ||
		!strings.Contains(string(b), `\"slug\":\"web\"`) || strings.Contains(string(b), "secret") {
		t.Errorf("second request: %s", b)
	}
	if !strings.Contains(fmt.Sprint(fake.bodies[0]["messages"]), "[Context: ann, an editor") {
		t.Errorf("no context: %v", fake.bodies[0]["messages"])
	}

	if fake.bodies[0]["max_tokens"] != float64(16000) {
		t.Errorf("max_tokens %v", fake.bodies[0]["max_tokens"])
	}

	// A restart: another server on the same data folder carries on, with nothing of it in memory.
	s2 := newServer(context.Background(), s.st, map[string]*Module{}, "")
	ts2 := httptest.NewServer(s2.handler())
	defer ts2.Close()

	// Nothing changed yet.
	var n int
	s.st.view(func(st *State) { n = len(st.Dashboards["web"].Widgets) })
	if n != 1 {
		t.Fatalf("changed before approval: %d widgets", n)
	}
	answer := func(at, who, id string, approve bool) (int, string) {
		return callAs(t, at, "POST", "/api/assistant/proposals/"+id, who, fmt.Sprintf(`{"conversation":%q,"approve":%v}`, conv, approve))
	}
	if code, _ := answer(url, "bob", p1, true); code != 404 {
		t.Errorf("bob approved ann's proposal: %d", code)
	}
	if code, body := answer(ts2.URL, "ann", p1, true); code != 200 || !strings.Contains(body, `"approved"`) {
		t.Fatalf("approve: %d %s", code, body)
	}
	s.st.view(func(st *State) { n = len(st.Dashboards["web"].Widgets) })
	if n != 2 {
		t.Fatalf("after approval: %d widgets", n)
	}
	if code, _ := answer(url, "ann", p1, true); code != 409 {
		t.Errorf("approved twice: %d", code)
	}
	if code, body := answer(url, "ann", p2, true); code != 409 || !strings.Contains(body, "changed since") {
		t.Errorf("p2 was made from the old dashboard: %d %s", code, body)
	}
	// Permissions are checked when it runs: ann may only view it now.
	s.st.update(func(st *State) error {
		u := *st.Users["ann"]
		u.Dashboards = map[string]string{"web": "view"}
		st.Users["ann"] = &u
		return nil
	})
	if code, body := answer(ts2.URL, "ann", p3, true); code != 200 || !strings.Contains(body, `"failed"`) || !strings.Contains(body, `"status":403`) {
		t.Errorf("p3 ran without edit rights: %d %s", code, body)
	}
	s.st.view(func(st *State) { n = len(st.Dashboards["web"].Widgets) })
	if n != 2 {
		t.Errorf("p3 emptied it: %d widgets", n)
	}
	var via bool
	for _, e := range s.auditEntries(20, "1") {
		via = via || e.User == "ann" && e.Via == "assistant" && e.What == "Changed dashboard web" && e.OK
	}
	if !via {
		t.Errorf("no audit entry via the assistant: %+v", s.auditEntries(20, "1"))
	}

	// The next question tells the model what happened to them.
	fake.steps = append(fake.steps, llmStream(false, antMessage("Noted.")...))
	askAssistant(t, ts2.URL, "ann", conv, "And?")
	last, _ := json.Marshal(fake.bodies[len(fake.bodies)-1]["messages"])
	if !strings.Contains(string(last), "ann approved proposal "+p1) || !strings.Contains(string(last), p2+" (Add an errors panel) didn't run") ||
		!strings.Contains(string(last), "I proposed three changes.") {
		t.Errorf("notes: %s", last)
	}

	// Tokens: 3 × (120 + 30) for the first question, here, and 150 for the second, there; counted in memory, then
	// saved, adding up. Then ann's day is used up.
	if a, b := s.tokensToday("user ann"), s2.tokensToday("user ann"); a != 450 || b != 150 {
		t.Errorf("tokens today %d and %d", a, b)
	}
	s.flushTokens()
	s2.flushTokens()
	var saved int64
	s.st.view(func(st *State) { saved = st.AssistantUse["user ann"].Tokens })
	if got := s.tokensToday("user ann"); got != 600 || saved != 600 {
		t.Errorf("tokens today %d, saved %d", got, saved)
	}
	s.st.update(func(st *State) error { st.Assistant.UserDayTokens = 600; return nil })
	evs = askAssistant(t, url, "ann", conv, "More?")
	if e := eventsNamed(evs, "error"); len(e) != 1 || !strings.Contains(e[0]["message"].(string), "assistant tokens a day") {
		t.Errorf("over the limit: %v", evs)
	}
}

// The OpenAI shape: tool calls in pieces, usage at the end, and the paths the assistant never uses.
func TestAssistantOpenAI(t *testing.T) {
	fake := &fakeLLM{}
	llm := httptest.NewServer(fake)
	defer llm.Close()
	s, url := assistantServer(t, AssistantSettings{Provider: "openai", URL: llm.URL + "/v1", Model: "qwen3"})
	choice := func(delta jsonObj, finish any) jsonObj {
		return jsonObj{"choices": []any{jsonObj{"index": 0, "delta": delta, "finish_reason": finish}}}
	}
	fake.steps = []func(http.ResponseWriter){
		llmStream(true,
			choice(jsonObj{"role": "assistant", "tool_calls": []any{jsonObj{"index": 0, "id": "call_a", "type": "function", "function": jsonObj{"name": "api_get", "arguments": ""}}}}, nil),
			choice(jsonObj{"tool_calls": []any{jsonObj{"index": 0, "function": jsonObj{"arguments": `{"path":`}}}}, nil),
			choice(jsonObj{"tool_calls": []any{jsonObj{"index": 0, "function": jsonObj{"arguments": `"/api/tokens"}`}}}}, nil),
			choice(jsonObj{"tool_calls": []any{jsonObj{"index": 1, "id": "call_b", "function": jsonObj{"name": "get_dashboard", "arguments": `{"slug":"secret"}`}}}}, nil),
			choice(jsonObj{}, "tool_calls"),
			jsonObj{"choices": []any{}, "usage": jsonObj{"prompt_tokens": 50, "completion_tokens": 10}}),
		llmStream(true, choice(jsonObj{"content": "All "}, nil), choice(jsonObj{"content": "done."}, "stop")), // no usage: counted from bytes
	}
	evs := askAssistant(t, url, "bob", "", "Show me the tokens")
	res := eventsNamed(evs, "result")
	if len(res) != 2 || res[0]["ok"] != false || res[1]["ok"] != false {
		t.Fatalf("results %v", res)
	}
	if !strings.Contains(res[0]["error"].(string), "doesn't use") || !strings.Contains(res[1]["error"].(string), "403") {
		t.Errorf("errors: %v", res)
	}
	b, _ := json.Marshal(fake.bodies[1]["messages"])
	if !strings.Contains(string(b), `"role":"system"`) || !strings.Contains(string(b), `"tool_call_id":"call_b"`) ||
		!strings.Contains(string(b), `"arguments":"{\"path\":\"/api/tokens\"}"`) {
		t.Errorf("second request: %s", b)
	}
	if got := s.tokensToday("user bob"); got < 60+1 {
		t.Errorf("tokens today %d", got)
	}
	if h := fake.headers[0].Get("Authorization"); h != "" {
		t.Errorf("sent a key it doesn't have: %q", h)
	}
}

func TestAssistantSettings(t *testing.T) {
	s, url := assistantServer(t, AssistantSettings{Provider: "anthropic", Key: "sk-secret", Users: []string{"ann"}})
	if code, body := callAs(t, url, "GET", "/api/assistant/settings", "admin", ""); code != 200 || strings.Contains(body, "sk-secret") || !strings.Contains(body, `"hasKey":true`) {
		t.Errorf("settings: %d %s", code, body)
	}
	if code, _ := callAs(t, url, "GET", "/api/assistant/settings", "ann", ""); code != 403 {
		t.Errorf("ann read the settings: %d", code)
	}
	if _, body := callAs(t, url, "GET", "/api/assistant", "bob", ""); !strings.Contains(body, `"on":false`) {
		t.Errorf("bob isn't on the list: %s", body)
	}
	if _, body := callAs(t, url, "GET", "/api/assistant", "ann", ""); !strings.Contains(body, `"on":true`) {
		t.Errorf("ann is on the list: %s", body)
	}
	key := func() (k string) {
		s.st.view(func(st *State) { k = st.Assistant.Key })
		return k
	}
	callAs(t, url, "PUT", "/api/assistant/settings", "admin", `{"provider":"anthropic","model":"claude-sonnet-5-5"}`)
	if key() != "sk-secret" {
		t.Errorf("an empty key didn't keep it")
	}
	callAs(t, url, "PUT", "/api/assistant/settings", "admin", `{"provider":"anthropic","url":"https://elsewhere.example.com"}`)
	if key() != "" {
		t.Errorf("another address got the key")
	}
	if code, _ := callAs(t, url, "PUT", "/api/assistant/settings", "admin", `{"provider":"openai"}`); code != 400 {
		t.Errorf("openai without a model: %d", code)
	}
}

func TestAssistantPaths(t *testing.T) {
	for p, ok := range map[string]bool{"/api/dashboards?x=1": true, "/api/annotations": true, "/api/tokens": false, "/api/login-settings": false,
		"/api/../state": false, "/api/dashboards/./x": false, "http://evil.example.com/api/x": false, "/api/assistant/settings": false,
		"/api/dashboards/web/events": false, "/static/app.js": false} {
		if _, err := apiPath("GET", p); (err == nil) != ok {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, err := apiPath("PUT", "/api/users/ann"); err == nil {
		t.Errorf("changed a user")
	}
	if got := lineDiff("a\nb\nc\nd", "a\nB\nc\nd"); got != "@@ -1,4 +1,4 @@\n  a\n- b\n+ B\n  c\n  d" {
		t.Errorf("diff %q", got)
	}
	var old, nw []string
	for i := 1; i <= 20; i++ {
		old = append(old, fmt.Sprint(i))
		nw = append(nw, map[int]string{2: "two", 18: "eighteen"}[i])
		if nw[i-1] == "" {
			nw[i-1] = fmt.Sprint(i)
		}
	}
	nw = append(nw[:10], append([]string{"10.5"}, nw[10:]...)...)
	got := lineDiff(strings.Join(old, "\n"), strings.Join(nw, "\n"))
	if want := "@@ -1,5 +1,5 @@\n  1\n- 2\n+ two\n  3\n  4\n  5\n@@ -8,6 +8,7 @@\n  8\n  9\n  10\n+ 10.5\n  11\n  12\n  13\n" +
		"@@ -15,6 +16,6 @@\n  15\n  16\n  17\n- 18\n+ eighteen\n  19\n  20"; got != want {
		t.Errorf("diff:\n%s\nwant:\n%s", got, want)
	}
	if got := lineDiff("", "x\ny"); got != "@@ -0,0 +1,2 @@\n+ x\n+ y" {
		t.Errorf("new: %q", got)
	}
	if lineDiff("same", "same") != "" {
		t.Errorf("no change, but a diff")
	}
	if tm, err := toolTime("now-1h", time.Time{}); err != nil || time.Since(tm) < 59*time.Minute {
		t.Errorf("now-1h: %v %v", tm, err)
	}
}

// A cluster: two instances on one PostgreSQL. A conversation started on one goes on, and its proposal is approved,
// on the other; the user lists and deletes it from either.
func TestAssistantCluster(t *testing.T) {
	pg := pgURL(t)
	fake := &fakeLLM{}
	llm := httptest.NewServer(fake)
	defer llm.Close()
	stA := pgStore(t, t.TempDir(), pg)
	stA.update(func(st *State) error {
		st.Users["ann"] = &User{Edit: true, Modules: []string{"*"}, Dashboards: map[string]string{"web": "edit"}}
		st.Logins[hashToken("ann")] = &Login{User: "ann"}
		st.Dashboards["web"] = &Dashboard{Slug: "web", Name: "Web", Saved: 1, Theme: map[string]string{}, Widgets: []*Widget{}}
		st.Assistant = AssistantSettings{Provider: "anthropic", URL: llm.URL, Key: "k"}
		return nil
	})
	stB := pgStore(t, t.TempDir(), pg)
	ctx, cancel := context.WithCancel(context.Background())
	a, b := newServer(ctx, stA, map[string]*Module{}, ""), newServer(ctx, stB, map[string]*Module{}, "")
	t.Cleanup(func() { // before the stores close: the last token counts are saved as the servers stop
		cancel()
		a.wg.Wait()
		b.wg.Wait()
	})
	tsA := httptest.NewServer(a.handler())
	defer tsA.Close()
	tsB := httptest.NewServer(b.handler())
	defer tsB.Close()

	fake.steps = []func(http.ResponseWriter){
		llmStream(false, antMessage("", [2]string{"propose_panel", `{"dashboard":"web","widget":{"id":"a1","title":"Errors"},"title":"Add a panel"}`})...),
		llmStream(false, antMessage("Proposed.")...),
		llmStream(false, antMessage("Noted.")...),
	}
	evs := askAssistant(t, tsA.URL, "ann", "", "Add a panel")
	conv := eventsNamed(evs, "conversation")[0]["id"].(string)
	if len(eventsNamed(evs, "proposal")) != 1 {
		t.Fatalf("events %v", evs)
	}
	p1 := eventsNamed(evs, "proposal")[0]["id"].(string)
	approve := func(at string) (int, string) {
		return callAs(t, at, "POST", "/api/assistant/proposals/"+p1, "ann", fmt.Sprintf(`{"conversation":%q,"approve":true}`, conv))
	}
	if code, body := approve(tsB.URL); code != 200 || !strings.Contains(body, `"approved"`) {
		t.Fatalf("approved on b: %d %s", code, body)
	}
	if code, _ := approve(tsA.URL); code != 409 {
		t.Errorf("approved again on a: %d", code)
	}
	askAssistant(t, tsB.URL, "ann", conv, "And?")
	last, _ := json.Marshal(fake.bodies[len(fake.bodies)-1]["messages"])
	if !strings.Contains(string(last), `"signature":"sig-1"`) || !strings.Contains(string(last), "ann approved proposal "+p1) {
		t.Errorf("b didn't go on with it: %s", last)
	}
	if _, body := callAs(t, tsB.URL, "GET", "/api/assistant/conversations", "ann", ""); !strings.Contains(body, conv) || !strings.Contains(body, "Add a panel") {
		t.Errorf("list: %s", body)
	}
	if code, _ := callAs(t, tsA.URL, "DELETE", "/api/assistant/conversations/"+conv, "ann", ""); code != 204 {
		t.Errorf("delete: %d", code)
	}
	if _, body := callAs(t, tsB.URL, "GET", "/api/assistant/conversations", "ann", ""); strings.TrimSpace(body) != "[]" {
		t.Errorf("after deleting: %s", body)
	}
}

// A strict OpenAI-compatible server refuses fields it doesn't know: the assistant tries again without them (or with
// the name asked for), and remembers.
func TestAssistantOpenAIStrict(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	refused := 0
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, body)
		switch {
		case body["stream_options"] != nil:
			refused++
			http.Error(w, `{"error":{"message":"Unrecognized request argument supplied: stream_options"}}`, http.StatusBadRequest)
		case body["max_tokens"] != nil:
			refused++
			http.Error(w, `{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead."}}`, http.StatusBadRequest)
		default:
			llmStream(true, jsonObj{"choices": []any{jsonObj{"index": 0, "delta": jsonObj{"content": "Hi."}, "finish_reason": "stop"}}})(w)
		}
	}))
	defer llm.Close()
	_, url := assistantServer(t, AssistantSettings{Provider: "openai", URL: llm.URL, Model: "strict", RequestTokens: 8000})
	for range 2 {
		evs := askAssistant(t, url, "ann", "", "Hello")
		if text := eventsNamed(evs, "text"); len(text) != 1 || text[0]["text"] != "Hi." || len(eventsNamed(evs, "error")) > 0 {
			t.Fatalf("events %v", evs)
		}
	}
	last := bodies[len(bodies)-1]
	max, _ := last["max_completion_tokens"].(float64)
	if refused != 2 || len(bodies) != 4 || last["stream_options"] != nil || last["max_tokens"] != nil || max < assistantMinOut || max >= 8000 {
		t.Errorf("refused %d of %d; last %v", refused, len(bodies), last)
	}
}

// TestAssistantProposalModule: a widget copied as get_dashboard shows it, with the module filled in for browsers,
// proposes only what changes: module is never saved, so it isn't in the diff.
func TestAssistantProposalModule(t *testing.T) {
	fake := &fakeLLM{}
	llm := httptest.NewServer(fake)
	defer llm.Close()
	_, url := assistantServer(t, AssistantSettings{Provider: "anthropic", URL: llm.URL, Key: "test-key"})
	fake.steps = []func(http.ResponseWriter){
		llmStream(false, antMessage("", [2]string{"propose_panel", `{"dashboard":"web","widget":{"id":"w1","feed":"query","module":"query","title":"Renamed","w":6,"h":4},"title":"Rename it"}`},
			[2]string{"propose_dashboard", `{"slug":"web","dashboard":{"widgets":[{"id":"w1","feed":"query","module":"query","w":6,"h":4}]},"title":"The same"}`})...),
		llmStream(false, antMessage("Done.")...),
	}
	props := eventsNamed(askAssistant(t, url, "ann", "", "Rename the panel"), "proposal")
	if len(props) != 2 {
		t.Fatalf("%d proposals", len(props))
	}
	for _, p := range props {
		if d := fmt.Sprint(p["diff"]); strings.Contains(d, "module") {
			t.Errorf("%s: the diff shows module: %s", p["title"], d)
		}
	}
	if d := fmt.Sprint(props[0]["diff"]); !regexp.MustCompile(`(?m)^\+\s+"title": "Renamed"`).MatchString(d) {
		t.Errorf("the rename isn't in the diff: %s", d)
	}
}

// TestAssistantRetention: conversations past the retention aren't listed or resumed, and go on a timer, not only
// when someone starts a new one (security review, cluster L9).
func TestAssistantRetention(t *testing.T) {
	s, url := assistantServer(t, AssistantSettings{Provider: "anthropic", Key: "sk-secret", Users: []string{"ann"}, KeepDays: 7})
	db, err := s.assistantDB()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	for id, t0 := range map[string]int64{"old": now - 8*86400, "new": now - 86400} {
		db.Exec(`INSERT INTO _assistant (id, "user", org, setup, title, t, busy, msgs) VALUES (?, 'ann', 1, '', ?, ?, 0, '[]')`, id, id, t0)
	}
	if _, body := callAs(t, url, "GET", "/api/assistant/conversations", "ann", ""); strings.Contains(body, `"old"`) || !strings.Contains(body, `"new"`) {
		t.Errorf("listed: %s", body)
	}
	var set AssistantSettings
	s.st.view(func(st *State) { set = st.Assistant })
	if c, err := s.openConvo(db, set, "old", "ann", 1, "", "again"); err != nil || c.id == "old" {
		t.Errorf("resumed a conversation past the retention: %v", err)
	}
	db.Exec(`INSERT INTO _assistant (id, "user", org, setup, title, t, busy, msgs) VALUES ('old2', 'ann', 1, '', 'x', ?, 0, '[]')`, now-9*86400)
	s.pruneAssistant(now)
	var n int
	db.QueryRow(`SELECT count(*) FROM _assistant WHERE t < ?`, now-7*86400).Scan(&n)
	if n != 0 {
		t.Errorf("%d conversations past the retention stayed", n)
	}
}

// TestAssistantProposalSafety (security review): a proposal answers only for its own conversation; a change too big
// to show whole is refused rather than cut; text that reorders itself is cleaned; keys, tokens and URL passwords never
// reach the model, from read tools or from an approved proposal's answer; snapshot lists and report files are off
// limits.
func TestAssistantProposalSafety(t *testing.T) {
	fake := &fakeLLM{}
	llm := httptest.NewServer(fake)
	defer llm.Close()
	s, url := assistantServer(t, AssistantSettings{Provider: "anthropic", URL: llm.URL, Key: "test-key"})
	big := `{"method":"PUT","path":"/api/annotations/1","body":{"comment":"` + strings.Repeat("x", 21000) + `","text":"t"},"title":"Note"}`
	fake.steps = []func(http.ResponseWriter){
		llmStream(false, antMessage("", [2]string{"propose_change", big}, [2]string{"api_get", `{"path":"/api/dashboards/web/snapshots"}`},
			[2]string{"propose_change", `{"method":"POST","path":"/api/agents","body":{"name":"pc9"},"title":"Add ‮pc9‬"}`})...),
		llmStream(false, antMessage("Done.")...),
	}
	evs := askAssistant(t, url, "admin", "", "Add an agent")
	conv := eventsNamed(evs, "conversation")[0]["id"].(string)
	res, props := eventsNamed(evs, "result"), eventsNamed(evs, "proposal")
	if len(res) != 3 || res[0]["ok"] != false || !strings.Contains(fmt.Sprint(res[0]["error"]), "too big to show") {
		t.Errorf("a diff past the limit: %v", res)
	}
	if res[1]["ok"] != false || !strings.Contains(fmt.Sprint(res[1]["error"]), "doesn't use") {
		t.Errorf("snapshot keys read: %v", res[1])
	}
	if len(props) != 1 || props[0]["title"] != "Add pc9" {
		t.Fatalf("proposals %v", props)
	}
	id := props[0]["id"].(string)

	// Another conversation of the same user: its id doesn't reach this one's proposal.
	fake.steps = append(fake.steps, llmStream(false, antMessage("Hi.")...))
	other := eventsNamed(askAssistant(t, url, "admin", "", "Hello"), "conversation")[0]["id"].(string)
	if code, _ := callAs(t, url, "POST", "/api/assistant/proposals/"+id, "admin", fmt.Sprintf(`{"conversation":%q,"approve":true}`, other)); code != 404 {
		t.Errorf("approved through another conversation: %d", code)
	}
	code, body := callAs(t, url, "POST", "/api/assistant/proposals/"+id, "admin", fmt.Sprintf(`{"conversation":%q,"approve":true}`, conv))
	var ans struct{ Answer string }
	json.Unmarshal([]byte(body), &ans)
	var tok struct{ Token string }
	if json.Unmarshal([]byte(ans.Answer), &tok); code != 200 || tok.Token == "" {
		t.Fatalf("approve: %d %s", code, body)
	}
	// The model hears it ran, without the new agent's token.
	fake.steps = append(fake.steps, llmStream(false, antMessage("Noted.")...))
	askAssistant(t, url, "admin", conv, "And?")
	last, _ := json.Marshal(fake.bodies[len(fake.bodies)-1]["messages"])
	if !strings.Contains(string(last), "admin approved proposal "+id) || strings.Contains(string(last), tok.Token) || !strings.Contains(string(last), "[hidden]") {
		t.Errorf("the token went back to the model: %s", last)
	}
	for in, want := range map[string]string{
		`{"link":"https://d.example/s/ABCDEFGHIJKLMNOPQRSTUVWXYZ"}`: `{"link":"https://d.example/s/[hidden]"}`,
		`"/api/reports/files/ABCDEFGHIJKLMNOPQRSTUVWX23/r.pdf"`:     `"/api/reports/files/[hidden]/r.pdf"`,
		`token udt_ABCDEFGHIJKLMNOPQRSTUVWXYZ.`:                     `token [hidden].`,
		`"queryCacheUrl":"redis://u:pa55@cache:6379"`:               `"queryCacheUrl":"redis://u:[hidden]@cache:6379"`,
		`a plain HOSTNAME and lowercase abcdefghijklmnopqrstuvwxyz`: `a plain HOSTNAME and lowercase abcdefghijklmnopqrstuvwxyz`,
	} {
		if got := scrubSecrets(in); got != want {
			t.Errorf("scrub %s: %s", in, got)
		}
	}
	if _, err := apiPath("GET", "/api/reports/files/K/r.pdf"); err == nil {
		t.Error("a report file is readable")
	}
	if _, err := apiPath("POST", "/api/dashboards/web/snapshots"); err != nil {
		t.Errorf("proposing a snapshot: %v", err)
	}
	_ = s
}

// TestAssistantAddress: the provider's address is https://, or http:// only for this machine or a private network,
// which would carry the key and the conversations unencrypted.
func TestAssistantAddress(t *testing.T) {
	for addr, ok := range map[string]bool{"https://api.example.com/v1": true, "http://127.0.0.1:11434/v1": true, "http://localhost:1234/v1": true,
		"http://10.0.0.5:8000/v1": true, "http://[::1]:8000": true, "http://93.184.216.34/v1": false, "http://api.example.com/v1": false} {
		a := AssistantSettings{Provider: "anthropic", URL: addr}
		if err := a.check(); (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

// TestAssistantForwarded: a chat that an instance without the web role passes on runs its tools as the viewer on the
// instance it reached, not refused for the signature of the request it came in (cluster.go).
func TestAssistantForwarded(t *testing.T) {
	fastGossip(t)
	fake := &fakeLLM{}
	llm := httptest.NewServer(fake)
	defer llm.Close()
	web := newNode(t, "web", nodeOpts{roles: "web"})
	back := logNode(t, "back", nodeOpts{roles: "ingest,query", peers: []string{web.host()}})
	waitForT(t, "the two to know each other", func() bool { return web.state("back") == "alive" && back.state("web") == "alive" })
	web.s.st.update(func(st *State) error {
		st.Assistant = AssistantSettings{Provider: "anthropic", URL: llm.URL, Key: "k"}
		st.Dashboards["fwd"] = &Dashboard{Slug: "fwd", Name: "Forwarded board", Saved: 1, Widgets: []*Widget{}}
		return nil
	})
	fake.steps = []func(http.ResponseWriter){
		llmStream(false, antMessage("", [2]string{"list_dashboards", `{}`})...),
		llmStream(false, antMessage("Done.")...),
	}
	askAssistant(t, back.url, "sess", "", "Which dashboards are there?")
	if len(fake.bodies) < 2 {
		t.Fatalf("the model was asked %d times", len(fake.bodies))
	}
	if b, _ := json.Marshal(fake.bodies[1]["messages"]); !strings.Contains(string(b), "Forwarded board") {
		t.Errorf("the tool's answer, passed on: %s", b)
	}
}
