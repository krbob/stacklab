package backup

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
)

// SourceCoverage supplements explicit selections without changing plan sources
// or making an inherited path eligible for automatic update recovery.
type SourceCoverage struct {
	Ignored   bool                 `json:"ignored,omitempty"`
	Inherited []InheritedSelection `json:"inherited,omitempty"`
}

type InheritedSelection struct {
	PlanID   string `json:"plan_id"`
	SourceID string `json:"source_id"`
	Partial  bool   `json:"partial,omitempty"`
}

// SetCoverageIgnored is scoped to the discovered logical identity AND path.
// A remapped service mount must surface again for review.
func (s *Service) SetCoverageIgnored(ctx context.Context, source Source, ignored bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.state.IgnoredSources
	next := maps.Clone(previous)
	if ignored {
		if next == nil {
			next = make(map[string]string)
		}
		next[source.ID] = source.Path
	} else {
		delete(next, source.ID)
	}
	s.state.IgnoredSources = next
	if err := s.persist(ctx); err != nil {
		s.state.IgnoredSources = previous
		return err
	}
	return nil
}

func (s *Service) CoverageFor(stackID string, sources []Source, plans []Plan) ([]Plan, map[string]SourceCoverage) {
	details := make(map[string]SourceCoverage)
	s.mu.Lock()
	for _, source := range sources {
		if path, ok := s.state.IgnoredSources[source.ID]; ok && path == source.Path {
			details[source.ID] = SourceCoverage{Ignored: true}
		}
	}
	s.mu.Unlock()

	relevant := []Plan{}
	for _, plan := range plans {
		include := false
		for _, selected := range plan.Sources {
			if selected.StackID == stackID {
				include = true
			}
			for _, source := range sources {
				rel, ok := inheritedPath(selected, source)
				if !ok {
					continue
				}
				include = true
				detail := details[source.ID]
				detail.Inherited = append(detail.Inherited, InheritedSelection{
					PlanID: plan.ID, SourceID: selected.ID, Partial: exclusionsMayApply(rel, selected.Excludes),
				})
				details[source.ID] = detail
			}
		}
		if include {
			relevant = append(relevant, plan)
		}
	}
	return relevant, details
}

func filesystemSource(source Source) bool {
	switch source.Kind {
	case "service_mount", "managed_config", "stack_definition":
		return filepath.IsAbs(source.Path)
	}
	return false
}

func inheritedPath(parent, child Source) (string, bool) {
	if parent.ID == child.ID || !filesystemSource(parent) || !filesystemSource(child) {
		return "", false
	}
	root, path := filepath.Clean(parent.Path), filepath.Clean(child.Path)
	if root == "/" || (root != path && !strings.HasPrefix(path, root+"/")) {
		return "", false
	}
	if root == path {
		// Exact service mount aliases are already handled by sourceCoverage.
		return ".", parent.Kind != "service_mount" || child.Kind != "service_mount" || parent.StackID != child.StackID
	}
	// Capture follows the root itself but tar neither dereferences nested
	// symlinks nor crosses filesystem boundaries (--one-file-system).
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", false
	}
	device, err := FilesystemIdentity(root)
	if err != nil {
		return "", false
	}
	current := root
	for component := range strings.SplitSeq(rel, "/") {
		current = filepath.Join(current, component)
		info, err := os.Lstat(current)
		if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
			return "", false
		}
		if currentDevice, err := filesystemDevice(info); err != nil || currentDevice != device {
			return "", false
		}
	}
	return rel, true
}

// GNU tar can match an unanchored exclusion at any depth inside the
// inherited directory. Only a disjoint, root-relative pattern rules it out
// without walking the contents of every discovered source.
func exclusionsMayApply(rel string, excludes []string) bool {
	for _, exclude := range excludes {
		pattern, anchored := strings.CutPrefix(exclude, "./")
		if !anchored {
			return true
		}
		if wildcard := strings.IndexAny(pattern, `*?[\`); wildcard >= 0 {
			// Only the directory preceding a wildcard is fixed.
			pattern = filepath.Dir(pattern[:wildcard])
		}
		if pathContains(pattern, rel) || pathContains(rel, pattern) {
			return true
		}
	}
	return false
}
