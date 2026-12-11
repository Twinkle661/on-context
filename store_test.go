package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newTestAPI(t *testing.T) (*API, *Store, *time.Time) {
	t.Helper()
	s, err := OpenStore(filepath.Join(t.TempDir(), "notes.json"), defaultOpts)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return clock }
	return &API{store: s, token: []byte("test-token"), ttl: 2 * time.Hour, opts: defaultOpts}, s, &clock
}

func do(t *testing.T, h http.Handler, method, path, body, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// decodeEnv asserts the response is a {"content":..., "error"?:...} envelope.
func decodeEnv(t *testing.T, r *httptest.ResponseRecorder) (json.RawMessage, string) {
	t.Helper()
	var env map[string]json.RawMessage
	if err := json.Unmarshal(r.Body.Bytes(), &env); err != nil {
		t.Fatalf("not JSON: %s", r.Body)
	}
	c, ok := env["content"]
	if !ok {
		t.Fatalf("missing content key: %s", r.Body)
	}
	var e string
	if raw, ok := env["error"]; ok {
		_ = json.Unmarshal(raw, &e)
	}
	return c, e
}

func TestEnvelope(t *testing.T) {
	api, _, _ := newTestAPI(t)
	h := api.Routes()
	const tok = "test-token"

	// error: content null + error message
	r := do(t, h, "GET", "/notes", "", "")
	if c, e := decodeEnv(t, r); string(c) != "null" || e == "" {
		t.Fatalf("401 envelope: %s", r.Body)
	}
	// list: content is an array
	r = do(t, h, "GET", "/notes", "", tok)
	if c, e := decodeEnv(t, r); string(c) != "[]" || e != "" {
		t.Fatalf("list envelope: %s", r.Body)
	}
	// upsert / get / delete: content is the note
	for _, step := range []struct{ m, p, b string }{
		{"POST", "/notes", `{"noteName":"a","noteValue":"v"}`},
		{"GET", "/notes/a", ""},
		{"DELETE", "/notes/a", ""},
	} {
		r = do(t, h, step.m, step.p, step.b, tok)
		c, _ := decodeEnv(t, r)
		var n Note
		if err := json.Unmarshal(c, &n); err != nil || n.NoteName != "a" || n.NoteValue != "v" {
			t.Fatalf("%s %s envelope: %s", step.m, step.p, r.Body)
		}
	}
	// 404: content null + error
	r = do(t, h, "GET", "/notes/a", "", tok)
	if c, e := decodeEnv(t, r); r.Code != 404 || string(c) != "null" || e == "" {
		t.Fatalf("404 envelope: %d %s", r.Code, r.Body)
	}
}

func TestFlow(t *testing.T) {
	api, s, clock := newTestAPI(t)
	h := api.Routes()
	const tok = "test-token"

	if r := do(t, h, "GET", "/notes", "", ""); r.Code != 401 {
		t.Fatalf("no token: want 401 got %d", r.Code)
	}
	if r := do(t, h, "GET", "/notes", "", "wrong"); r.Code != 401 {
		t.Fatalf("bad token: want 401 got %d", r.Code)
	}

	// create without persistent -> defaults false
	r := do(t, h, "POST", "/notes", `{"noteName":"a","noteValue":"{\"x\":1}"}`, tok)
	if r.Code != 201 || !strings.Contains(r.Body.String(), `"persistent":false`) {
		t.Fatalf("create: %d %s", r.Code, r.Body)
	}
	// create without value -> 400
	if r := do(t, h, "POST", "/notes", `{"noteName":"b"}`, tok); r.Code != 400 {
		t.Fatalf("create w/o value: want 400 got %d", r.Code)
	}
	// create persistent
	if r := do(t, h, "POST", "/notes", `{"noteName":"p","noteValue":"{}","persistent":true}`, tok); r.Code != 201 {
		t.Fatalf("create p: %d", r.Code)
	}
	// update value only -> keeps persistent=true
	r = do(t, h, "POST", "/notes", `{"noteName":"p","noteValue":"v2"}`, tok)
	if r.Code != 200 || !strings.Contains(r.Body.String(), `"persistent":true`) || !strings.Contains(r.Body.String(), "v2") {
		t.Fatalf("update: %d %s", r.Code, r.Body)
	}

	// exactly at ttl: not expired (strictly greater)
	*clock = clock.Add(2 * time.Hour)
	if r := do(t, h, "GET", "/notes/a", "", tok); r.Code != 200 {
		t.Fatalf("at ttl should survive: %d", r.Code)
	}
	// past ttl: a expires, p (persistent) stays
	*clock = clock.Add(time.Second)
	if r := do(t, h, "GET", "/notes/a", "", tok); r.Code != 404 {
		t.Fatalf("expired: want 404 got %d", r.Code)
	}
	if r := do(t, h, "GET", "/notes/p", "", tok); r.Code != 200 {
		t.Fatalf("persistent should survive: %d", r.Code)
	}

	s2, err := OpenStore(s.path, defaultOpts)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s2.List(false); len(got) != 1 || got[0].NoteName != "p" {
		t.Fatalf("reload: %+v", got)
	}

	if r := do(t, h, "DELETE", "/notes/p", "", tok); r.Code != 200 {
		t.Fatalf("drop: %d", r.Code)
	}
	if r := do(t, h, "DELETE", "/notes/p", "", tok); r.Code != 404 {
		t.Fatalf("drop missing: %d", r.Code)
	}
	if r := do(t, h, "GET", "/notes", "", tok); strings.TrimSpace(r.Body.String()) != `{"content":[]}` {
		t.Fatalf("empty list should be []: %s", r.Body)
	}
}

// defaultOpts matches loadConfig's built-in defaults.
var defaultOpts = Options{OneOff: OneOffOption{ConsumeOnRead: true}}

func names(t *testing.T, r *httptest.ResponseRecorder) []string {
	t.Helper()
	c, e := decodeEnv(t, r)
	if e != "" {
		t.Fatalf("unexpected error: %d %s", r.Code, r.Body)
	}
	var notes []Note
	if err := json.Unmarshal(c, &notes); err != nil {
		t.Fatalf("not a note list: %s", r.Body)
	}
	out := make([]string, len(notes))
	for i, n := range notes {
		out[i] = n.NoteName
	}
	return out
}

func TestOneOff(t *testing.T) {
	api, _, _ := newTestAPI(t)
	h := api.Routes()
	const tok = "test-token"
	post := func(body string) {
		t.Helper()
		if r := do(t, h, "POST", "/notes", body, tok); r.Code >= 300 {
			t.Fatalf("post %s: %d %s", body, r.Code, r.Body)
		}
	}

	// default oneOff=false on create
	r := do(t, h, "POST", "/notes", `{"noteName":"keep","noteValue":"k"}`, tok)
	if !strings.Contains(r.Body.String(), `"oneOff":false`) {
		t.Fatalf("default oneOff: %s", r.Body)
	}
	post(`{"noteName":"once","noteValue":"o","oneOff":true}`)

	// HEAD and ?consume=false do not consume
	if r := do(t, h, "HEAD", "/notes/once", "", tok); r.Code != 200 {
		t.Fatalf("head: %d", r.Code)
	}
	if got := names(t, do(t, h, "GET", "/notes?consume=false", "", tok)); len(got) != 2 {
		t.Fatalf("consume=false list: %v", got)
	}
	// bad consume value -> 400, nothing consumed
	if r := do(t, h, "GET", "/notes?consume=maybe", "", tok); r.Code != 400 {
		t.Fatalf("bad consume: %d", r.Code)
	}

	// default list read returns the one-off note once, then it's gone
	if got := names(t, do(t, h, "GET", "/notes", "", tok)); len(got) != 2 {
		t.Fatalf("first list: %v", got)
	}
	if got := names(t, do(t, h, "GET", "/notes", "", tok)); len(got) != 1 || got[0] != "keep" {
		t.Fatalf("second list: %v", got)
	}

	// single-item read consumes too
	post(`{"noteName":"once","noteValue":"o2","oneOff":true}`)
	if r := do(t, h, "GET", "/notes/once", "", tok); r.Code != 200 || !strings.Contains(r.Body.String(), "o2") {
		t.Fatalf("item read: %d %s", r.Code, r.Body)
	}
	if r := do(t, h, "GET", "/notes/once", "", tok); r.Code != 404 {
		t.Fatalf("item re-read: want 404 got %d", r.Code)
	}

	// update without oneOff keeps it; explicit false clears it
	post(`{"noteName":"once","noteValue":"o3","oneOff":true}`)
	post(`{"noteName":"once","noteValue":"o4"}`)
	post(`{"noteName":"keep","noteValue":"k2","oneOff":false}`)
	do(t, h, "GET", "/notes", "", tok)
	if got := names(t, do(t, h, "GET", "/notes", "", tok)); len(got) != 1 || got[0] != "keep" {
		t.Fatalf("after update: %v", got)
	}
}

func TestConfiguredDefaults(t *testing.T) {
	api, s, _ := newTestAPI(t)
	opts := Options{
		Persistent: PersistentOption{Default: true},
		OneOff:     OneOffOption{Default: true, ConsumeOnRead: false},
	}
	api.opts, s.opts = opts, opts
	h := api.Routes()
	const tok = "test-token"

	r := do(t, h, "POST", "/notes", `{"noteName":"a","noteValue":"v"}`, tok)
	if !strings.Contains(r.Body.String(), `"persistent":true`) || !strings.Contains(r.Body.String(), `"oneOff":true`) {
		t.Fatalf("configured defaults: %s", r.Body)
	}
	// consumeOnRead=false: plain reads keep it, ?consume=true takes it
	do(t, h, "GET", "/notes", "", tok)
	if got := names(t, do(t, h, "GET", "/notes?consume=true", "", tok)); len(got) != 1 {
		t.Fatalf("should still be there: %v", got)
	}
	if got := names(t, do(t, h, "GET", "/notes", "", tok)); len(got) != 0 {
		t.Fatalf("should be consumed: %v", got)
	}
}

func TestOpenFillsMissingFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "notes.json")
	old := `[{"noteName":"a","noteValue":"v","updated":"2027-01-01T12:00:00Z","persistent":false},
	         {"noteName":"b","noteValue":"v","updated":"2027-01-01T12:00:00Z","persistent":true,"oneOff":false}]`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := Options{Persistent: PersistentOption{Default: true}, OneOff: OneOffOption{Default: true}}
	s, err := OpenStore(path, opts)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := s.List(false)
	// a: persistent was explicit false -> kept; oneOff missing -> default true
	// b: both explicit -> untouched
	if got[0].Persistent || !got[0].OneOff || !got[1].Persistent || got[1].OneOff {
		t.Fatalf("fill: %+v", got)
	}
	b, _ := os.ReadFile(path)
	if strings.Count(string(b), `"oneOff"`) != 2 {
		t.Fatalf("file not rewritten with explicit fields: %s", b)
	}
}

func TestFailedWriteLeavesMemoryUntouched(t *testing.T) {
	_, s, _ := newTestAPI(t)
	v := "v"
	yes := true
	if _, _, err := s.Upsert("a", &v, nil, &yes); err != nil {
		t.Fatal(err)
	}
	s.path = filepath.Join(t.TempDir(), "missing-dir", "notes.json") // persist will fail
	if _, err := s.Get("a", true); err == nil {
		t.Fatal("expected write error")
	}
	if _, err := s.Drop("a"); err == nil {
		t.Fatal("expected write error")
	}
	if got, _ := s.List(false); len(got) != 1 {
		t.Fatalf("memory changed despite failed write: %+v", got)
	}
}
