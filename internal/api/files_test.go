package api

import (
	"reflect"
	"testing"

	"harness/internal/store"
)

func TestN4File(t *testing.T) {
	f := newFixture(t)
	a, b := f.project("A", "deny"), f.project("B", "deny")
	id := f.read(201, f.uploadAs(testToken, map[string]string{"project": a, "folder": "doc/2026"}, "nota.txt", "uno\n"))["id"].(string)
	other := f.read(201, f.uploadAs(testToken, map[string]string{"project": b}, "nota.txt", "uno\n"))["id"].(string)
	f.ask(map[string]any{"project": a, "prompt": "domanda", "engine": "mock"})
	path := "/api/v1/files/" + id

	curate := f.token("read,curate", a)
	x := f.read(200, f.as(curate, "PATCH", path, map[string]any{"folder": "", "name": "b.txt", "labels": []string{"bozza"}}))
	if x["folder"] != "" || x["name"] != "b.txt" || x["version"] != 2.0 || x["producer"] != "user" || x["updated_at"] == "" {
		t.Fatal(x)
	}
	f.read(400, f.as(curate, "PATCH", path, map[string]any{"folder": "../x"}))
	f.read(403, f.as(f.token("read,run", a), "PATCH", path, map[string]any{"name": "c"}))
	f.read(403, f.as(f.token("read,run", a), "POST", path+"/restore", map[string]any{"version": 1}))
	f.read(200, f.as(curate, "POST", path+"/restore", map[string]any{"version": 1}))
	if v := list(f.read(200, f.as(curate, "GET", path+"/versions", nil))); len(v) != 3 || v[0]["folder"] != "doc/2026" || v[0]["sha256"] != v[2]["sha256"] {
		t.Fatal(v)
	}
	if d := f.call(200, "GET", path+"/diff?from=1&to=2", nil); d["diff"] != "" {
		t.Fatal(d)
	}

	for query, want := range map[string]int{"": 1, "?all=true": 3, "?folder=doc": 1, "?folder=do": 0, "?type=text/plain": 1, "?type=image": 0, "?text=uno": 1, "?label=bozza": 0} {
		if got := list(f.read(200, f.as(curate, "GET", "/api/v1/files"+query, nil))); len(got) != want {
			t.Errorf("%q: %d file, attesi %d", query, len(got), want)
		}
	}
	for _, x := range list(f.call(200, "GET", "/api/v1/files?all=true&q=risposta", nil)) {
		if x["producer"] != "engine" || x["engine"] != "mock" || x["request"] != "domanda" {
			t.Fatal(x)
		}
	}
	hidden := "/api/v1/files/" + other
	f.read(404, f.as(curate, "GET", hidden+"/versions", nil))
	f.read(404, f.as(curate, "GET", hidden+"/diff?from=1&to=1", nil))
	f.read(404, f.as(curate, "PATCH", hidden, map[string]any{"name": "x"}))
	f.read(404, f.as(curate, "POST", hidden+"/restore", map[string]any{"version": 1}))
	f.call(503, "GET", "/api/v1/files?text=uno&mode=meaning", nil)
}

func TestR16RinominaFileDiServizio(t *testing.T) {
	f := newFixture(t)
	f.ask(map[string]any{"prompt": "zibaldone", "engine": "mock"})
	path := "/api/v1/files"
	initial := list(f.call(200, "GET", path+"?all=true&q=risposta", nil))
	if len(initial) != 1 {
		t.Fatal(initial)
	}
	id := initial[0]["id"].(string)
	changed := f.call(200, "PATCH", path+"/"+id, map[string]any{"name": "nuovo.txt"})
	if changed["id"] != id || changed["version"] != 2.0 {
		t.Fatal(changed)
	}
	for _, query := range []string{"", "?text=zibaldone&all=true"} {
		if got := list(f.call(200, "GET", path+query, nil)); len(got) != 0 {
			t.Fatal(query, got)
		}
	}
	if got := list(f.call(200, "GET", path+"?all=true&q=nuovo", nil)); len(got) != 1 || got[0]["id"] != id {
		t.Fatal(got)
	}
}

func TestR16StatoDeiProgetti(t *testing.T) {
	f := newFixture(t)
	other := f.project("altro", "deny")
	token := f.token("read", store.DefaultProject)
	path := "/api/v1/status"
	before := f.read(200, f.as(token, "GET", path, nil))
	f.read(201, f.uploadAs(testToken, map[string]string{"project": other}, "altro.txt", "testo inventato"))
	after := f.read(200, f.as(token, "GET", path, nil))
	if !reflect.DeepEqual(before, after) || after["disk_bytes"] != nil || after["revision"] != nil {
		t.Fatal(before, after)
	}
	if full := f.call(200, "GET", path, nil); full["disk_bytes"] == nil || full["revision"] == nil {
		t.Fatal(full)
	}
}
