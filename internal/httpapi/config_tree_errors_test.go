package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"

	"stacklab/internal/configworkspace"
	"stacklab/internal/workspacerepair"
)

type failingConfigTreeReader struct {
	ConfigWorkspaceReader
	err            error
	capability     workspacerepair.Capability
	capabilityPath string
}

func (reader *failingConfigTreeReader) Tree(context.Context, string) (configworkspace.TreeResponse, error) {
	return configworkspace.TreeResponse{}, reader.err
}

func (reader *failingConfigTreeReader) RepairCapability(_ context.Context, path string) workspacerepair.Capability {
	reader.capabilityPath = path
	return reader.capability
}

func TestConfigTreePermissionErrorsIncludeRepairCapability(t *testing.T) {
	handler, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	for _, err := range []error{configworkspace.ErrPermissionDenied, fmt.Errorf("resolve path: %w", os.ErrPermission)} {
		for _, supported := range []bool{false, true} {
			reason := "Workspace permission repair is not configured yet."
			reader := &failingConfigTreeReader{err: err, capability: workspacerepair.Capability{Supported: supported, Recursive: true, Reason: &reason}}
			handler.configFiles = reader
			response := performInternalJSONRequest(t, served, http.MethodGet, "/api/config/workspace/tree?path=ddclient", nil, cookies)
			if response.Code != http.StatusConflict {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var payload struct {
				Error struct {
					Code    string `json:"code"`
					Details struct {
						RepairCapability workspacerepair.Capability `json:"repair_capability"`
					} `json:"details"`
				} `json:"error"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			capability := payload.Error.Details.RepairCapability
			if payload.Error.Code != "permission_denied" || capability.Supported != supported || capability.Reason == nil || *capability.Reason != reason || reader.capabilityPath != "ddclient" {
				t.Fatalf("unexpected permission response: %s; capability path=%s", response.Body.String(), reader.capabilityPath)
			}
		}
	}
}
