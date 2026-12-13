package hosts

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"stacklab/internal/config"
	"stacklab/internal/configworkspace"
)

func TestApplyConflictsWhenSourceAppearsDuringHelperProbe(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	source := filepath.Join(root, "config", Source)
	s := New(configworkspace.NewService(config.Config{RootDir: root}), "")
	s.Path = filepath.Join(root, "hosts")
	const current = "127.0.0.1 localhost\n"
	if err := os.WriteFile(s.Path, []byte(current), 0644); err != nil {
		t.Fatal(err)
	}
	state, err := s.State(t.Context())
	if err != nil || state.Exists {
		t.Fatalf("expected absent source, got %+v, %v", state, err)
	}
	req := Request{Edit: Edit{Content: "192.0.2.1 new.example\n"}, Revision: state.Revision}
	preview, err := s.Review(t.Context(), req, false)
	if err != nil {
		t.Fatal(err)
	}
	req.Target = preview.Target
	const external = "192.0.2.2 external.example\n"
	s.Run = func(_ context.Context, change *Change) (Status, error) {
		if change != nil {
			t.Fatal("attempted to activate after conflicting source creation")
		}
		// The probe runs after reading the source and before saving the reviewed draft.
		if err := os.MkdirAll(filepath.Dir(source), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(source, []byte(external), 0644); err != nil {
			t.Fatal(err)
		}
		return Status{}, nil
	}
	if _, err := s.Review(t.Context(), req, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("apply = %v, want conflict", err)
	}
	for path, want := range map[string]string{source: external, s.Path: current} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v", path, got, err)
		}
	}
}
