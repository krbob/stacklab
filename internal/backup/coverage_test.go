package backup

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCoverageRecognizesArchivedDescendants(t *testing.T) {
	s, _, _ := newTestService(t)
	root := filepath.Join(t.TempDir(), "data")
	child := filepath.Join(root, "apps", "db")
	sibling := root + "-old"
	for _, dir := range []string{child, sibling} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(child, "settings.json")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "alias")
	if err := os.Symlink(child, link); err != nil {
		t.Fatal(err)
	}

	selected := Source{ID: "parent", Kind: "service_mount", StackID: "other", Path: root + "/"}
	candidates := []Source{
		{ID: "nested", Kind: "service_mount", Path: child},
		{ID: "file", Kind: "service_mount", Path: file},
		{ID: "config", Kind: "managed_config", Path: child},
		{ID: "sibling", Kind: "service_mount", Path: sibling},
		{ID: "volume", Kind: "service_mount", Path: "data/apps"},
		{ID: "parent", Kind: "service_mount", Path: child},
		{ID: "symlink", Kind: "service_mount", Path: filepath.Join(link, "settings.json")},
		{ID: "missing", Kind: "service_mount", Path: filepath.Join(root, "absent")},
		{ID: "state", Kind: "stacklab", Path: child},
	}
	plans := []Plan{
		{ID: "daily", Sources: []Source{selected}},
		{ID: "unrelated", Sources: []Source{{ID: "other", Kind: "managed_config", Path: filepath.Join(root, "not-selected")}}},
	}
	relevant, details := s.CoverageFor("demo", candidates, plans)
	if len(relevant) != 1 || relevant[0].ID != "daily" || len(details) != 3 {
		t.Fatalf("unexpected coverage: %+v %+v", relevant, details)
	}
	for _, id := range []string{"nested", "file", "config"} {
		if got := details[id].Inherited; len(got) != 1 || got[0] != (InheritedSelection{PlanID: "daily", SourceID: "parent"}) {
			t.Fatalf("%s: %+v", id, got)
		}
	}
	for _, tc := range []struct {
		pattern string
		partial bool
	}{
		{"apps", true}, {"./apps/db", true}, {"db", true}, {"apps/db/tmp", true}, {"apps/*", true}, {"./apps/db-old", false},
		{"cache/*", true}, {"./cache/*", false}, {"cache", true}, {"db/cache", true}, {"*.log", true},
	} {
		plans[0].Sources[0].Excludes = []string{tc.pattern}
		_, details = s.CoverageFor("demo", candidates, plans)
		if got := details["nested"].Inherited; len(got) != 1 || got[0].Partial != tc.partial {
			t.Errorf("exclude %s: %+v", tc.pattern, got)
		}
	}
}

func TestIgnoredCoveragePersistsOnlyForReviewedSourceAndPath(t *testing.T) {
	s, capture, _ := newTestService(t)
	storage := Source{ID: "media", Kind: "service_mount", Path: "/mnt/storage", StackID: "demo"}
	if err := s.SetCoverageIgnored(t.Context(), storage, true); err != nil {
		t.Fatal(err)
	}
	s = NewService(s.cfg, s.jobs, capture)
	alias := storage
	alias.ID = "other"
	_, details := s.CoverageFor("demo", []Source{storage, alias}, nil)
	if !details[storage.ID].Ignored || details[alias.ID].Ignored {
		t.Fatalf("ignored sources: %+v", details)
	}
	moved := storage
	moved.Path = "/mnt/new-storage"
	_, details = s.CoverageFor("demo", []Source{moved}, nil)
	if details[moved.ID].Ignored {
		t.Fatal("path change hidden by old preference")
	}
	if err := s.SetCoverageIgnored(t.Context(), storage, false); err != nil {
		t.Fatal(err)
	}
	s = NewService(s.cfg, s.jobs, capture)
	_, details = s.CoverageFor("demo", []Source{storage}, nil)
	if details[storage.ID].Ignored {
		t.Fatal("monitoring not restored")
	}
}

func TestInheritedCoverageMatchesTarDescendantExclusions(t *testing.T) {
	requireGNUTar(t)
	root := t.TempDir()
	const rel = "apps/db"
	const payload = rel + "/cache/payload"
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, payload)), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, payload), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{"cache/*", "cache", "./cache/*", "./apps/db/cache/*", "./apps/db-old/*"} {
		args, err := archiveArgs(root, []string{pattern})
		if err != nil {
			t.Fatal(err)
		}
		archive, err := exec.Command(tarExecutable(), args...).Output()
		if err != nil {
			t.Fatal(err)
		}
		list := exec.Command(tarExecutable(), "-tf", "-")
		list.Stdin = bytes.NewReader(archive)
		paths, err := list.Output()
		if err != nil {
			t.Fatal(err)
		}
		omitted := !bytes.Contains(paths, []byte(payload))
		if partial := exclusionsMayApply(rel, []string{pattern}); partial != omitted {
			t.Errorf("exclude %q: partial=%v, payload omitted=%v", pattern, partial, omitted)
		}
	}
}
