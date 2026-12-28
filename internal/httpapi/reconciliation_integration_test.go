//go:build integration

package httpapi_test

import (
	"context"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"stacklab/internal/maintenancejobs"
	"stacklab/internal/stacks"
)

// Only use an existing local image. Override precisely its reference, as an
// external release tool does when deploying a registry digest through stdin.
func TestIntegrationExternalDigestReview(t *testing.T) {
	requireDockerComposeRuntime(t)
	ref, err := exec.CommandContext(t.Context(), "docker", "image", "inspect", "--format", "{{index .RepoDigests 0}}", "busybox:1.36").Output()
	if err != nil || !strings.HasPrefix(string(ref), "busybox@sha256:") {
		t.Skip("requires local busybox:1.36 with repository digest")
	}
	handler, cfg := newTestHandler(t)
	cookies := loginTestUser(t, handler, "test-password")
	id := uniqueIntegrationStackID("reconcile")
	path := "/api/stacks/" + id
	root := filepath.Join(cfg.RootDir, "stacks", id)
	definition := `services:
  app:
    image: busybox:1.36
    pull_policy: never
    command: [sleep, '3600']
    restart: unless-stopped
    stop_grace_period: 1s
    environment:
      EXAMPLE_SECRET: do-not-expose-this
    healthcheck:
      test: [CMD, 'true']
      interval: 1s
`
	created := performJSONRequest(t, handler, http.MethodPost, "/api/stacks", map[string]any{"stack_id": id, "compose_yaml": definition, "env": "", "deploy_after_create": false}, cookies)
	if created.Code != http.StatusOK {
		t.Fatal(created.Body.String())
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := handler.Shutdown(ctx); err != nil {
			t.Error(err)
		}
		if out, err := exec.CommandContext(ctx, "docker", "compose", "-p", id, "-f", filepath.Join(root, "compose.yaml"), "down", "--volumes").CombinedOutput(); err != nil {
			t.Errorf("cleanup: %v %s", err, out)
		}
	})
	up := performJSONRequest(t, handler, http.MethodPost, path+"/actions/up", map[string]any{}, cookies)
	waitForIntegrationJobSucceeded(t, handler, cookies, assertIntegrationJobStarted(t, up, "up"))
	cmd := exec.CommandContext(t.Context(), "docker", "compose", "--project-directory", root, "-p", id, "-f", "-", "up", "-d", "--pull", "never", "--wait", "--wait-timeout", "30")
	cmd.Stdin = strings.NewReader(strings.Replace(definition, "busybox:1.36", strings.TrimSpace(string(ref)), 1))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("deploy: %v %s", err, out)
	}
	check := func(method string, input any, status string) stacks.DeploymentReview {
		t.Helper()
		res := performJSONRequest(t, handler, method, path+"/deployment-review", input, cookies)
		if res.Code != http.StatusOK || strings.Contains(res.Body.String(), "do-not-expose-this") {
			t.Fatalf("unsafe or failed response: %d", res.Code)
		}
		var review stacks.DeploymentReview
		decodeResponse(t, res, &review)
		if review.Status != status {
			t.Fatalf("want %s, got %+v", status, review)
		}
		return review
	}
	review := check(http.MethodGet, nil, "ready")
	if !review.ManualOnly || len(review.Services) != 1 || review.Services[0].Status != "digest" || review.Revision == "" {
		t.Fatalf("unverified image override: %+v", review)
	}
	input := map[string]any{"revision": review.Revision}
	check(http.MethodPost, input, "accepted")
	check(http.MethodGet, nil, "current")
	if res := performJSONRequest(t, handler, http.MethodPost, path+"/deployment-review", input, cookies); res.Code != http.StatusConflict {
		t.Fatalf("stale revision: %d", res.Code)
	}

	// Opt in from settings, then replace the service through the CLI with
	// a changed inline variable. A real update must reconcile before rollback.
	const settings = "/api/settings/update-protection"
	var defaults maintenancejobs.UpdateProtectionDefaults
	decodeResponse(t, performJSONRequest(t, handler, http.MethodGet, settings, nil, cookies), &defaults)
	defaults.Mode = "image"
	defaults.Reconciliation = "automatic"
	if r := performJSONRequest(t, handler, http.MethodPut, settings, defaults, cookies); r.Code != http.StatusOK {
		t.Fatal(r.Body.String())
	}
	file := filepath.Join(root, "compose.yaml")
	external := strings.Replace(definition, "EXAMPLE_SECRET:", "PROCESSORS: disabled\n      EXAMPLE_SECRET:", 1)
	if err := os.WriteFile(file, []byte(external), 0600); err != nil {
		t.Fatal(err)
	}
	check(http.MethodGet, nil, "blocked")
	cmd = exec.CommandContext(t.Context(), "docker", "compose", "-p", id, "-f", file, "up", "-d", "--pull", "never", "--wait", "--wait-timeout", "30")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("external: %v %s", err, out)
	}
	if preview := check(http.MethodGet, nil, "ready"); preview.ManualOnly {
		t.Fatalf("external environment rejected: %+v", preview)
	}
	update := performJSONRequest(t, handler, http.MethodPost, "/api/maintenance/update-stacks", map[string]any{
		"target":  map[string]any{"mode": "selected", "stack_ids": []string{id}},
		"options": map[string]any{"pull_images": false, "build_images": false},
	}, cookies)
	job := assertIntegrationJobStarted(t, update, "update_stacks")
	waitForIntegrationJobSucceeded(t, handler, cookies, job)
	check(http.MethodGet, nil, "current")
	var audit struct {
		Items []struct {
			Action, Result string
			JobID          string `json:"job_id"`
		} `json:"items"`
	}
	response := performJSONRequest(t, handler, http.MethodGet, "/api/audit?stack_id="+id, nil, cookies)
	if strings.Contains(response.Body.String(), "do-not-expose-this") {
		t.Fatal("environment value in audit")
	}
	decodeResponse(t, response, &audit)
	for _, entry := range audit.Items {
		if entry.Action == "reconcile_deployment" && entry.Result == "succeeded" && entry.JobID == job {
			return
		}
	}
	t.Fatalf("no automatic acceptance in audit: %+v", audit.Items)
}
