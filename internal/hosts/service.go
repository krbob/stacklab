package hosts

import (
	"context"
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"stacklab/internal/configworkspace"
)

var (
	ErrDisabled = errors.New("hosts helper unavailable, check the service configuration and sudoers")
	ErrApply    = errors.New("configuration saved, but host update could not be confirmed, reload and verify /etc/hosts")
)

type Workspace interface {
	File(context.Context, string) (configworkspace.FileResponse, error)
	SaveFile(context.Context, configworkspace.SaveFileRequest) (configworkspace.SaveFileResponse, error)
}

type Service struct {
	Path      string
	Workspace Workspace
	Run       func(context.Context, *Change) (Status, error)
}

func New(workspace Workspace, helperPath string) *Service {
	s := &Service{Path: Path, Workspace: workspace}
	if helperPath != "" {
		s.Run = Helper(helperPath).Run
	}
	return s
}

type State struct {
	File
	Content    string `json:"content"`
	Exists     bool   `json:"exists"`
	Revision   string `json:"revision"`
	Writable   bool   `json:"writable"`
	CanRestore bool   `json:"can_restore"`
	previous   *string
	modified   *time.Time
}

type Request struct {
	Edit
	Revision string `json:"revision"`
	Target   string `json:"target,omitempty"`
}

type Preview struct {
	Current string `json:"current"`
	Content string `json:"content"`
	Target  string `json:"target"`
}

func (s *Service) State(ctx context.Context) (State, error) {
	f, err := Read(s.Path)
	if err != nil {
		return State{}, err
	}
	state := State{File: f, Content: f.Managed}
	src, err := s.Workspace.File(ctx, Source)
	switch {
	case errors.Is(err, configworkspace.ErrNotFound):
	case err != nil:
		return State{}, err
	case src.Content == nil || !utf8.ValidString(*src.Content) || len(*src.Content) > MaxSize:
		return State{}, fmt.Errorf("%w: config/host/hosts must be readable UTF-8 text up to 256 KiB", ErrInvalid)
	default:
		state.Exists = true
		state.Content = *src.Content
		state.modified = &src.ModifiedAt
	}
	state.Revision = Hash(fmt.Sprintf("%t:%s:%s", state.Exists, Hash(f.Current), Hash(state.Content)))
	if s.Run != nil {
		if status, err := s.Run(ctx, nil); err == nil {
			state.Writable = true
			state.previous = status.Previous
			state.CanRestore = status.Previous != nil
		}
	}
	return state, nil
}

func (s *Service) Review(ctx context.Context, req Request, apply bool) (Preview, error) {
	state, err := s.State(ctx)
	if err != nil {
		return Preview{}, err
	}
	if state.Revision != req.Revision {
		return Preview{}, ErrConflict
	}
	next, err := state.Plan(req.Edit, state.previous)
	if err != nil {
		return Preview{}, err
	}
	preview := Preview{Current: next.Current, Content: next.Managed, Target: Hash(next.Current)}
	if !apply {
		return preview, nil
	}
	if req.Target != preview.Target {
		return Preview{}, ErrConflict
	}
	if !state.Writable {
		return Preview{}, ErrDisabled
	}

	// Persist the desired configuration first. If activation fails, the same
	// draft can be reviewed and retried without losing imported entries.
	if !state.Exists || state.Content != next.Managed {
		_, err = s.Workspace.SaveFile(ctx, configworkspace.SaveFileRequest{
			Path: Source, Content: next.Managed, CreateParentDirectories: true,
			ExpectAbsent: !state.Exists, ExpectedModifiedAt: state.modified,
		})
		if errors.Is(err, configworkspace.ErrConflict) {
			return Preview{}, ErrConflict
		}
		if err != nil {
			return Preview{}, err
		}
	}
	if next.Current != state.Current {
		_, err = s.Run(ctx, &Change{Edit: req.Edit, Expected: Hash(state.Current), Target: preview.Target})
		if err != nil {
			return Preview{}, fmt.Errorf("%w: %w", ErrApply, err)
		}
	}
	return preview, nil
}
