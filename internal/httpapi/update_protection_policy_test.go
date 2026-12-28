package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"stacklab/internal/maintenancejobs"
	"stacklab/internal/store"
)

func TestUpdateProtectionDefaultsAndBulkEndpointsRequireReviewAndPreserveCAS(t *testing.T) {
	shim := t.TempDir()
	writeInternalDockerShim(t, filepath.Join(shim, "docker"))
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	h, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	root := filepath.Join(cfg.RootDir, "stacks", "demo")
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte("services:\n  app:\n    image: demo:latest\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const defaultsPath = "/api/settings/update-protection"
	const stackPath = "/api/stacks/demo/update-protection"
	const reviewPath = "/api/stacks/demo/deployment-review"
	for _, route := range []struct{ method, path string }{{http.MethodGet, reviewPath}, {http.MethodPost, reviewPath}, {http.MethodGet, defaultsPath}, {http.MethodPut, defaultsPath}, {http.MethodPost, defaultsPath + "/bulk-preview"}, {http.MethodPost, defaultsPath + "/bulk-apply"}} {
		if response := performInternalJSONRequest(t, served, route.method, route.path, map[string]any{}, nil); response.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s %s: %d", route.method, route.path, response.Code)
		}
		if route.method == http.MethodGet {
			continue
		}
		request := httptest.NewRequest(route.method, route.path, strings.NewReader(`{}`))
		request.Header.Set("Origin", "https://unrelated.example")
		request.Header.Set("Content-Type", "application/json")
		for _, cookie := range cookies {
			request.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		served.ServeHTTP(response, request)
		if response.Code != http.StatusForbidden {
			t.Fatalf("cross-origin %s: %d", route.path, response.Code)
		}
	}
	var defaults maintenancejobs.UpdateProtectionDefaults
	decodeInternalResponse(t, performInternalJSONRequest(t, served, http.MethodGet, defaultsPath, nil, cookies), &defaults)
	if defaults.Mode != "off" || defaults.Revision == "" || defaults.Reconciliation != "review" {
		t.Fatalf("defaults %+v", defaults)
	}
	if response := performInternalJSONRequest(t, served, http.MethodPut, defaultsPath, map[string]any{"mode": "image"}, cookies); response.Code != http.StatusBadRequest {
		t.Fatalf("unreviewed defaults: %d", response.Code)
	}
	if res := performInternalJSONRequest(t, served, http.MethodGet, reviewPath, nil, cookies); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"status":"blocked"`) || res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing baseline: %d %s", res.Code, res.Body.String())
	}
	if res := performInternalJSONRequest(t, served, http.MethodPost, reviewPath, map[string]string{}, cookies); res.Code != http.StatusBadRequest {
		t.Fatalf("missing review: %d", res.Code)
	}
	if res := performInternalJSONRequest(t, served, http.MethodPost, reviewPath, map[string]string{"revision": strings.Repeat("a", 64)}, cookies); res.Code != http.StatusConflict {
		t.Fatalf("invalid review: %d %s", res.Code, res.Body.String())
	}
	defaults.Mode = "image"
	response := performInternalJSONRequest(t, served, http.MethodPut, defaultsPath, defaults, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("defaults: %d %s", response.Code, response.Body.String())
	}
	decodeInternalResponse(t, response, &defaults)
	var preview maintenancejobs.UpdateProtectionBulkPreview
	response = performInternalJSONRequest(t, served, http.MethodPost, defaultsPath+"/bulk-preview", map[string]any{"target": map[string]any{"mode": "selected", "stack_ids": []string{"demo"}}}, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("overview: %d %s", response.Code, response.Body.String())
	}
	decodeInternalResponse(t, response, &preview)
	if len(preview.Items) != 1 || preview.Items[0].Policy.Mode != "inherit" || preview.Items[0].Policy.EffectiveMode != "image" || !preview.Items[0].Policy.AutoRollback {
		t.Fatalf("inheritance preview %+v", preview)
	}
	if _, exists, err := h.jobs.Store().AppSetting(t.Context(), store.StackUpdateProtectionKey("demo")); err != nil || exists {
		t.Fatal("preview persisted a policy")
	}
	policy := preview.Items[0].Policy
	policy.Mode = "off"
	policy.EffectiveMode = "image_and_data"
	policy.RecoveryGroup = &maintenancejobs.UpdateProtectionRecoveryGroup{Services: []string{"fake"}}
	response = performInternalJSONRequest(t, served, http.MethodPut, stackPath, policy, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("advanced policy save: %d %s", response.Code, response.Body.String())
	}
	var saved maintenancejobs.UpdateProtectionPolicy
	decodeInternalResponse(t, response, &saved)
	if saved.Mode != "off" || saved.EffectiveMode != "off" || saved.AutoRollback || saved.RecoveryGroup != nil {
		t.Fatalf("trusted derived fields: %+v", saved)
	}
	request := maintenancejobs.UpdateProtectionBulkApplyRequest{Items: []maintenancejobs.UpdateProtectionBulkApplyItem{{StackID: "demo", Policy: preview.Items[0].Policy}}}
	response = performInternalJSONRequest(t, served, http.MethodPost, defaultsPath+"/bulk-apply", request, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("bulk apply: %d %s", response.Code, response.Body.String())
	}
	var result maintenancejobs.UpdateProtectionBulkResult
	decodeInternalResponse(t, response, &result)
	if len(result.Items) != 1 || result.Items[0].Status != "conflict" {
		t.Fatalf("bulk overwrote newer choice: %+v", result)
	}
	defaults.Mode = "off"
	response = performInternalJSONRequest(t, served, http.MethodPut, defaultsPath, defaults, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("changed default: %d %s", response.Code, response.Body.String())
	}
	saved.Mode = "inherit"
	if response = performInternalJSONRequest(t, served, http.MethodPut, stackPath, saved, cookies); response.Code != http.StatusConflict {
		t.Fatalf("stale default review: %d %s", response.Code, response.Body.String())
	}
}

func TestUpdateProtectionDataCannotBeEnabledThroughUnreviewedAPI(t *testing.T) {
	shim := t.TempDir()
	writeInternalDockerShim(t, filepath.Join(shim, "docker"))
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	root := filepath.Join(cfg.RootDir, "stacks", "demo")
	if err := os.MkdirAll(root, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "compose.yaml"), []byte("services:\n  app:\n    image: demo:latest\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const path = "/api/stacks/demo/update-protection"
	var policy maintenancejobs.UpdateProtectionPolicy
	decodeInternalResponse(t, performInternalJSONRequest(t, served, http.MethodGet, path, nil, cookies), &policy)
	if response := performInternalJSONRequest(t, served, http.MethodPut, path, map[string]any{"mode": "image_and_data", "auto_rollback": true, "data_loss_consent": true}, cookies); response.Code != http.StatusBadRequest {
		t.Fatalf("unreviewed data mode: %d", response.Code)
	}
	policy.Mode = "image_and_data"
	response := performInternalJSONRequest(t, served, http.MethodPut, path, policy, cookies)
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "Approve discarding") {
		t.Fatalf("missing consent/plan accepted: %d %s", response.Code, response.Body.String())
	}
	var after maintenancejobs.UpdateProtectionPolicy
	decodeInternalResponse(t, performInternalJSONRequest(t, served, http.MethodGet, path, nil, cookies), &after)
	if after.Revision != policy.Revision || after.Mode != "inherit" || after.AutoRollback {
		t.Fatalf("rejected request changed state: %+v", after)
	}
}
