package hosts

import (
	"bytes"
	"context"
	"encoding/json"
	"os/exec"
	"time"
)

// Change never accepts a path or a full replacement file from the server.
type Change struct {
	Edit
	Expected string `json:"expected"`
	Target   string `json:"target"`
}

type Status struct {
	Previous *string `json:"previous,omitempty"`
	Conflict bool    `json:"conflict,omitempty"`
}

type Helper string

func (h Helper) Run(ctx context.Context, change *Change) (Status, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	action := "status"
	if change != nil {
		action = "apply"
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/sudo", "-n", "/usr/bin/systemd-run", "--quiet", "--wait", "--collect", "--pipe", "--service-type=exec", "--property=RuntimeMaxSec=15s", string(h), action)
	if change != nil {
		data, err := json.Marshal(change)
		if err != nil {
			return Status{}, err
		}
		cmd.Stdin = bytes.NewReader(data)
	}
	output, err := cmd.Output()
	if err != nil {
		return Status{}, err
	}
	var status Status
	if err := json.Unmarshal(output, &status); err != nil {
		return Status{}, err
	}
	if status.Conflict {
		return Status{}, ErrConflict
	}
	return status, nil
}
