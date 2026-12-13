package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stacklab/internal/hosts"
)

func TestHostsReviewAndApply(t *testing.T) {
	t.Parallel()
	h, served, cfg := newInternalTestHandler(t)
	h.hosts = hosts.New(h.configFiles, "")
	path := filepath.Join(t.TempDir(), "hosts")
	h.hosts.Path = path
	source := filepath.Join(cfg.RootDir, "config", "host", "hosts")
	original := "127.0.0.1 localhost\n192.0.2.1 s3.example.org # OVH\n"
	if err := os.WriteFile(path, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	cookies := loginInternalTestUser(t, served, "test-password")
	const endpoint = "/api/host/hosts"
	for _, suffix := range []string{"", "/preview", "/apply"} {
		method := http.MethodPost
		if suffix == "" {
			method = http.MethodGet
		}
		if resp := performInternalJSONRequest(t, served, method, endpoint+suffix, nil, nil); resp.Code != 401 {
			t.Fatal(resp.Code)
		}
		if suffix != "" {
			r := httptest.NewRequest(method, endpoint+suffix, strings.NewReader("{}"))
			r.Header.Set("Origin", "https://foreign.example")
			r.Header.Set("Content-Type", "application/json")
			for _, cookie := range cookies {
				r.AddCookie(cookie)
			}
			w := httptest.NewRecorder()
			served.ServeHTTP(w, r)
			if w.Code != 403 {
				t.Fatal(w.Code)
			}
		}
	}
	state := func() hosts.State {
		w := performInternalJSONRequest(t, served, http.MethodGet, endpoint, nil, cookies)
		var s hosts.State
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &s) != nil {
			t.Fatal(w.Body.String())
		}
		return s
	}
	initial := state()
	if initial.Exists || initial.Writable || initial.Current != original {
		t.Fatalf("initial = %+v", initial)
	}
	req := hosts.Request{Revision: initial.Revision, Edit: hosts.Edit{Move: []int{2}}}
	post := func(action string, code int) hosts.Preview {
		w := performInternalJSONRequest(t, served, http.MethodPost, endpoint+"/"+action, req, cookies)
		if w.Code != code {
			t.Fatalf("%s status %d: %s", action, w.Code, w.Body.String())
		}
		var p hosts.Preview
		if code == 200 && json.Unmarshal(w.Body.Bytes(), &p) != nil {
			t.Fatal(w.Body.String())
		}
		return p
	}
	preview := post("preview", 200)
	req.Target = preview.Target
	post("apply", 409)
	if _, err := os.Stat(source); !os.IsNotExist(err) {
		t.Fatal("preview or disabled helper wrote source")
	}
	var previous *string
	h.hosts.Run = func(_ context.Context, c *hosts.Change) (hosts.Status, error) {
		if c == nil {
			return hosts.Status{Previous: previous}, nil
		}
		file, err := hosts.Read(path)
		if err != nil || c.Expected != hosts.Hash(file.Current) {
			t.Fatalf("bad revision %v", err)
		}
		next, err := file.Plan(c.Edit, previous)
		if err != nil || c.Target != hosts.Hash(next.Current) {
			t.Fatalf("bad preview %v", err)
		}
		previous = &file.Current
		return hosts.Status{}, os.WriteFile(path, []byte(next.Current), 0644)
	}
	req.Target = "wrong"
	post("apply", 409)
	req.Target = preview.Target
	h.workspaceWriteMu.RLock()
	post("apply", 409)
	h.workspaceWriteMu.RUnlock()
	post("apply", 200)
	post("apply", 409)
	saved := state()
	if !saved.CanRestore || saved.Content != preview.Content || saved.Managed != preview.Content || !saved.Exists || strings.Count(saved.Current, "s3.example.org") != 1 {
		t.Fatalf("saved = %+v", saved)
	}
	req = hosts.Request{Revision: saved.Revision, Edit: hosts.Edit{Restore: true}}
	req.Target = post("preview", 200).Target
	post("apply", 200)
	restored := state()
	if restored.Current != original || restored.Content != "" {
		t.Fatalf("restored = %+v", restored)
	}
	req = hosts.Request{Revision: restored.Revision, Edit: hosts.Edit{Content: "10.0.0.1 example.org"}}
	req.Target = post("preview", 200).Target
	if err := os.WriteFile(source, []byte("# from Git\n"), 0644); err != nil {
		t.Fatal(err)
	}
	post("apply", 409)
	if state().Content != "# from Git\n" {
		t.Fatal("overwrote source")
	}
}
