package httpapi

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type domainRoute struct {
	method  string
	path    string
	pattern string
}

func domainRouteContract() []domainRoute {
	return []domainRoute{
		{http.MethodGet, "/api/backups/policy", "GET /api/backups/policy"},
		{http.MethodPut, "/api/backups/policy", "PUT /api/backups/policy"},
		{http.MethodGet, "/api/backups/recovery", "GET /api/backups/recovery"},
		{http.MethodPost, "/api/backups/recovery/demo", "POST /api/backups/recovery/{runId}"},
		{http.MethodDelete, "/api/backups/restores/demo", "DELETE /api/backups/restores/{restoreId}"},
		{http.MethodGet, "/api/backups/restores/demo/archive", "GET /api/backups/restores/{restoreId}/archive"},
		{http.MethodPut, "/api/backups/coverage", "PUT /api/backups/coverage"},
		{http.MethodGet, "/api/backups/coverage", "GET /api/backups/coverage"},
		{http.MethodPost, "/api/backups/schedule-preview", "POST /api/backups/schedule-preview"},
		{http.MethodGet, "/api/backups/plans/demo/preflight", "GET /api/backups/plans/{planId}/preflight"},
		{http.MethodPost, "/api/backups/destinations/demo/prune", "POST /api/backups/destinations/{destinationId}/prune"},
		{http.MethodPost, "/api/backups/destinations/demo/unlock", "POST /api/backups/destinations/{destinationId}/unlock"},
		{http.MethodGet, "/api/backups/destinations/demo/snapshots/demo/files", "GET /api/backups/destinations/{destinationId}/snapshots/{snapshotId}/files"},
		{http.MethodGet, "/api/backups/destinations/demo/snapshots/demo/compare", "GET /api/backups/destinations/{destinationId}/snapshots/{snapshotId}/compare"},
		{http.MethodGet, "/api/backups/restores", "GET /api/backups/restores"},
		{http.MethodGet, "/api/backups/restores/demo/files", "GET /api/backups/restores/{restoreId}/files"},
		{http.MethodGet, "/api/backups/restores/demo/download", "GET /api/backups/restores/{restoreId}/download"},
		{http.MethodGet, "/api/backups/restore-manifest", "GET /api/backups/restore-manifest"},
		{http.MethodPost, "/api/backups/destinations/demo/restore-preview", "POST /api/backups/destinations/{destinationId}/restore-preview"},
		{http.MethodGet, "/api/backups/filesystem", "GET /api/backups/filesystem"},
		{http.MethodGet, "/api/backups", "GET /api/backups"},
		{http.MethodGet, "/api/backups/sources", "GET /api/backups/sources"},
		{http.MethodGet, "/api/stacks/demo/backups", "GET /api/stacks/{stackId}/backups"},
		{http.MethodPost, "/api/backups/destinations", "POST /api/backups/destinations"},
		{http.MethodPut, "/api/backups/destinations/demo", "PUT /api/backups/destinations/{destinationId}"},
		{http.MethodDelete, "/api/backups/destinations/demo", "DELETE /api/backups/destinations/{destinationId}"},
		{http.MethodPost, "/api/backups/plans", "POST /api/backups/plans"},
		{http.MethodPut, "/api/backups/plans/demo", "PUT /api/backups/plans/{planId}"},
		{http.MethodDelete, "/api/backups/plans/demo", "DELETE /api/backups/plans/{planId}"},
		{http.MethodGet, "/api/backups/destinations/demo/snapshots", "GET /api/backups/destinations/{destinationId}/snapshots"},
		{http.MethodPost, "/api/backups/destinations/demo/test", "POST /api/backups/destinations/{destinationId}/test"},
		{http.MethodPost, "/api/backups/destinations/demo/initialize", "POST /api/backups/destinations/{destinationId}/initialize"},
		{http.MethodPost, "/api/backups/destinations/demo/check", "POST /api/backups/destinations/{destinationId}/check"},
		{http.MethodPost, "/api/backups/destinations/demo/restore", "POST /api/backups/destinations/{destinationId}/restore"},
		{http.MethodPost, "/api/backups/plans/demo/run", "POST /api/backups/plans/{planId}/run"},
		{http.MethodPost, "/api/backups/runs/demo/retry", "POST /api/backups/runs/{runId}/retry"},
		{http.MethodGet, "/api/session", "GET /api/session"},
		{http.MethodPost, "/api/auth/login", "POST /api/auth/login"},
		{http.MethodPost, "/api/auth/logout", "POST /api/auth/logout"},
		{http.MethodGet, "/api/live", "GET /api/live"},
		{http.MethodGet, "/metrics", "GET /metrics"},
		{http.MethodGet, "/api/ready", "GET /api/ready"},
		{http.MethodGet, "/api/health", "GET /api/health"},
		{http.MethodGet, "/api/ws", "GET /api/ws"},
		{http.MethodGet, "/api/meta", "GET /api/meta"},
		{http.MethodGet, "/api/service/metrics", "GET /api/service/metrics"},
		{http.MethodGet, "/api/host/hosts", "GET /api/host/hosts"},
		{http.MethodPost, "/api/host/hosts/preview", "POST /api/host/hosts/preview"},
		{http.MethodPost, "/api/host/hosts/apply", "POST /api/host/hosts/apply"},
		{http.MethodGet, "/api/host/overview", "GET /api/host/overview"},
		{http.MethodGet, "/api/host/metrics", "GET /api/host/metrics"},
		{http.MethodGet, "/api/host/stacklab-logs", "GET /api/host/stacklab-logs"},
		{http.MethodGet, "/api/docker/admin/overview", "GET /api/docker/admin/overview"},
		{http.MethodGet, "/api/docker/admin/daemon-config", "GET /api/docker/admin/daemon-config"},
		{http.MethodPost, "/api/docker/admin/daemon-config/validate", "POST /api/docker/admin/daemon-config/validate"},
		{http.MethodPost, "/api/docker/admin/daemon-config/apply", "POST /api/docker/admin/daemon-config/apply"},
		{http.MethodGet, "/api/docker/registries", "GET /api/docker/registries"},
		{http.MethodPost, "/api/docker/registries/login", "POST /api/docker/registries/login"},
		{http.MethodPost, "/api/docker/registries/logout", "POST /api/docker/registries/logout"},
		{http.MethodGet, "/api/stacklab/update/overview", "GET /api/stacklab/update/overview"},
		{http.MethodPost, "/api/stacklab/update/apply", "POST /api/stacklab/update/apply"},
		{http.MethodGet, "/api/config/workspace/tree", "GET /api/config/workspace/tree"},
		{http.MethodGet, "/api/config/workspace/file", "GET /api/config/workspace/file"},
		{http.MethodPut, "/api/config/workspace/file", "PUT /api/config/workspace/file"},
		{http.MethodDelete, "/api/config/workspace/file", "DELETE /api/config/workspace/file"},
		{http.MethodPost, "/api/config/workspace/repair-permissions", "POST /api/config/workspace/repair-permissions"},
		{http.MethodGet, "/api/git/workspace/status", "GET /api/git/workspace/status"},
		{http.MethodGet, "/api/git/workspace/diff", "GET /api/git/workspace/diff"},
		{http.MethodDelete, "/api/git/workspace/file", "DELETE /api/git/workspace/file"},
		{http.MethodPost, "/api/git/workspace/restore", "POST /api/git/workspace/restore"},
		{http.MethodPost, "/api/git/workspace/commit", "POST /api/git/workspace/commit"},
		{http.MethodPost, "/api/git/workspace/push", "POST /api/git/workspace/push"},
		{http.MethodPost, "/api/git/workspace/incoming", "POST /api/git/workspace/incoming"},
		{http.MethodPost, "/api/git/workspace/incoming/diff", "POST /api/git/workspace/incoming/diff"},
		{http.MethodPost, "/api/git/workspace/pull", "POST /api/git/workspace/pull"},
		{http.MethodGet, "/api/git/workspace/reconcile", "GET /api/git/workspace/reconcile"},
		{http.MethodPost, "/api/git/workspace/reconcile/prepare", "POST /api/git/workspace/reconcile/prepare"},
		{http.MethodPost, "/api/git/workspace/reconcile/file", "POST /api/git/workspace/reconcile/file"},
		{http.MethodPost, "/api/git/workspace/reconcile/resolve", "POST /api/git/workspace/reconcile/resolve"},
		{http.MethodPost, "/api/git/workspace/reconcile/discard", "POST /api/git/workspace/reconcile/discard"},
		{http.MethodPost, "/api/git/workspace/reconcile/apply", "POST /api/git/workspace/reconcile/apply"},
		{http.MethodPost, "/api/maintenance/update-stacks", "POST /api/maintenance/update-stacks"},
		{http.MethodGet, "/api/stacks/demo/deployment-review", "GET /api/stacks/{stackId}/deployment-review"},
		{http.MethodPost, "/api/stacks/demo/deployment-review", "POST /api/stacks/{stackId}/deployment-review"},
		{http.MethodGet, "/api/stacks/demo/update-protection", "GET /api/stacks/{stackId}/update-protection"},
		{http.MethodPut, "/api/stacks/demo/update-protection", "PUT /api/stacks/{stackId}/update-protection"},
		{http.MethodGet, "/api/settings/update-protection", "GET /api/settings/update-protection"},
		{http.MethodPut, "/api/settings/update-protection", "PUT /api/settings/update-protection"},
		{http.MethodPost, "/api/settings/update-protection/bulk-preview", "POST /api/settings/update-protection/bulk-preview"},
		{http.MethodPost, "/api/settings/update-protection/bulk-apply", "POST /api/settings/update-protection/bulk-apply"},
		{http.MethodGet, "/api/maintenance/images", "GET /api/maintenance/images"},
		{http.MethodGet, "/api/templates", "GET /api/templates"},
		{http.MethodGet, "/api/maintenance/image-updates", "GET /api/maintenance/image-updates"},
		{http.MethodPost, "/api/maintenance/image-updates/check", "POST /api/maintenance/image-updates/check"},
		{http.MethodGet, "/api/maintenance/networks", "GET /api/maintenance/networks"},
		{http.MethodPost, "/api/maintenance/networks", "POST /api/maintenance/networks"},
		{http.MethodDelete, "/api/maintenance/networks/demo", "DELETE /api/maintenance/networks/{name}"},
		{http.MethodGet, "/api/maintenance/volumes", "GET /api/maintenance/volumes"},
		{http.MethodPost, "/api/maintenance/volumes", "POST /api/maintenance/volumes"},
		{http.MethodDelete, "/api/maintenance/volumes/demo", "DELETE /api/maintenance/volumes/{name}"},
		{http.MethodGet, "/api/maintenance/prune-preview", "GET /api/maintenance/prune-preview"},
		{http.MethodPost, "/api/maintenance/prune", "POST /api/maintenance/prune"},
		{http.MethodGet, "/api/stacks", "GET /api/stacks"},
		{http.MethodGet, "/api/stats/stacks", "GET /api/stats/stacks"},
		{http.MethodPost, "/api/stacks", "POST /api/stacks"},
		{http.MethodGet, "/api/stacks/demo", "GET /api/stacks/{stackId}"},
		{http.MethodDelete, "/api/stacks/demo", "DELETE /api/stacks/{stackId}"},
		{http.MethodGet, "/api/stacks/demo/definition", "GET /api/stacks/{stackId}/definition"},
		{http.MethodPut, "/api/stacks/demo/definition", "PUT /api/stacks/{stackId}/definition"},
		{http.MethodGet, "/api/stacks/demo/workspace/tree", "GET /api/stacks/{stackId}/workspace/tree"},
		{http.MethodGet, "/api/stacks/demo/workspace/file", "GET /api/stacks/{stackId}/workspace/file"},
		{http.MethodPut, "/api/stacks/demo/workspace/file", "PUT /api/stacks/{stackId}/workspace/file"},
		{http.MethodPost, "/api/stacks/demo/workspace/repair-permissions", "POST /api/stacks/{stackId}/workspace/repair-permissions"},
		{http.MethodGet, "/api/stacks/demo/resolved-config", "GET /api/stacks/{stackId}/resolved-config"},
		{http.MethodPost, "/api/stacks/demo/resolved-config", "POST /api/stacks/{stackId}/resolved-config"},
		{http.MethodPost, "/api/stacks/demo/actions/up", "POST /api/stacks/{stackId}/actions/{action}"},
		{http.MethodGet, "/api/jobs/active", "GET /api/jobs/active"},
		{http.MethodGet, "/api/jobs/job_demo/events", "GET /api/jobs/{jobId}/events"},
		{http.MethodPost, "/api/jobs/job_demo/retry-removal", "POST /api/jobs/{jobId}/retry-removal"},
		{http.MethodPost, "/api/jobs/job_demo/cancel", "POST /api/jobs/{jobId}/cancel"},
		{http.MethodGet, "/api/jobs/job_demo", "GET /api/jobs/{jobId}"},
		{http.MethodGet, "/api/stacks/demo/audit", "GET /api/stacks/{stackId}/audit"},
		{http.MethodGet, "/api/audit", "GET /api/audit"},
		{http.MethodGet, "/api/settings/notifications", "GET /api/settings/notifications"},
		{http.MethodPut, "/api/settings/notifications", "PUT /api/settings/notifications"},
		{http.MethodPost, "/api/settings/notifications/test", "POST /api/settings/notifications/test"},
		{http.MethodGet, "/api/notifications/deliveries", "GET /api/notifications/deliveries"},
		{http.MethodPost, "/api/notifications/deliveries/demo/retry", "POST /api/notifications/deliveries/{id}/retry"},
		{http.MethodPost, "/api/settings/notifications/monitoring-token", "POST /api/settings/notifications/monitoring-token"},
		{http.MethodPost, "/api/integrations/alertmanager/events", "POST /api/integrations/alertmanager/events"},
		{http.MethodGet, "/api/notifications/push/capabilities", "GET /api/notifications/push/capabilities"},
		{http.MethodGet, "/api/notifications/push/devices", "GET /api/notifications/push/devices"},
		{http.MethodPost, "/api/notifications/push/devices", "POST /api/notifications/push/devices"},
		{http.MethodDelete, "/api/notifications/push/devices", "DELETE /api/notifications/push/devices"},
		{http.MethodDelete, "/api/notifications/push/devices/demo", "DELETE /api/notifications/push/devices/{id}"},
		{http.MethodPost, "/api/notifications/push/devices/demo/test", "POST /api/notifications/push/devices/{id}/test"},
		{http.MethodGet, "/api/settings/host", "GET /api/settings/host"},
		{http.MethodPut, "/api/settings/host", "PUT /api/settings/host"},
		{http.MethodGet, "/api/settings/maintenance-schedules", "GET /api/settings/maintenance-schedules"},
		{http.MethodPut, "/api/settings/maintenance-schedules", "PUT /api/settings/maintenance-schedules"},
		{http.MethodPost, "/api/settings/password", "POST /api/settings/password"},
	}
}

func TestHandlerRegistersDomainRouteContract(t *testing.T) {
	t.Parallel()

	handler := &Handler{mux: http.NewServeMux()}
	handler.registerRoutes()
	routes := domainRouteContract()

	if len(routes) != 141 {
		t.Fatalf("route contract contains %d operations, want 141", len(routes))
	}
	for _, route := range routes {
		route := route
		t.Run(route.pattern, func(t *testing.T) {
			t.Parallel()
			request := httptest.NewRequest(route.method, "http://stacklab.test"+route.path, nil)
			_, pattern := handler.mux.Handler(request)
			if pattern != route.pattern {
				t.Fatalf("%s %s matched %q, want %q", route.method, route.path, pattern, route.pattern)
			}
		})
	}

	fallbacks := []struct {
		method  string
		path    string
		pattern string
	}{
		{http.MethodPatch, "/api/stacks", "/api/"},
		{http.MethodGet, "/api/not-implemented", "/api/"},
		{http.MethodGet, "/deep/frontend/route", "/"},
	}
	for _, fallback := range fallbacks {
		request := httptest.NewRequest(fallback.method, "http://stacklab.test"+fallback.path, nil)
		_, pattern := handler.mux.Handler(request)
		if pattern != fallback.pattern {
			t.Fatalf("%s %s matched %q, want fallback %q", fallback.method, fallback.path, pattern, fallback.pattern)
		}
	}
}

func TestOpenAPICoversDomainRouteContract(t *testing.T) {
	t.Parallel()

	rawSpec, err := os.ReadFile(filepath.Join("..", "..", "docs", "api", "openapi.yaml"))
	if err != nil {
		t.Fatalf("read OpenAPI spec: %v", err)
	}

	type server struct {
		URL string `yaml:"url"`
	}
	var spec struct {
		Servers []server `yaml:"servers"`
		Paths   map[string]struct {
			Servers    []server       `yaml:"servers"`
			Operations map[string]any `yaml:",inline"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(rawSpec, &spec); err != nil {
		t.Fatalf("parse OpenAPI spec: %v", err)
	}

	expected := make(map[string]struct{}, len(domainRouteContract())-1)
	for _, route := range domainRouteContract() {
		if route.pattern == "GET /api/ws" {
			continue
		}
		expected[route.pattern] = struct{}{}
	}

	documented := make(map[string]struct{}, len(expected))
	for path, pathItem := range spec.Paths {
		servers := spec.Servers
		if len(pathItem.Servers) > 0 {
			servers = pathItem.Servers
		}
		if len(servers) != 1 {
			t.Fatalf("expected one API server for %s, got %#v", path, servers)
		}
		for method := range pathItem.Operations {
			if !isOpenAPIOperationMethod(method) {
				continue
			}
			pattern := strings.ToUpper(method) + " " + strings.TrimRight(servers[0].URL, "/") + path
			documented[pattern] = struct{}{}
			if _, ok := expected[pattern]; !ok {
				t.Errorf("OpenAPI documents unregistered operation %s", pattern)
			}
		}
	}

	for pattern := range expected {
		if _, ok := documented[pattern]; !ok {
			t.Errorf("registered operation %s is missing from OpenAPI", pattern)
		}
	}
	if len(documented) != len(expected) {
		t.Fatalf("OpenAPI operation count = %d, want %d registered REST operations", len(documented), len(expected))
	}
}

func isOpenAPIOperationMethod(method string) bool {
	switch strings.ToUpper(method) {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return true
	default:
		return false
	}
}

func TestDomainRoutesPreserveAuthenticationPolicy(t *testing.T) {
	_, served, _ := newInternalTestHandler(t)

	publicRoutes := map[string]int{
		"GET /api/live":        http.StatusOK,
		"GET /metrics":         http.StatusNotFound, // Explicitly disabled without a configured token file.
		"GET /api/ready":       http.StatusOK,
		"GET /api/health":      http.StatusOK,
		"POST /api/auth/login": http.StatusBadRequest,
	}
	selfAuthenticatedRoutes := map[string]struct{}{
		"GET /api/session": {},
		"GET /api/ws":      {},
		"POST /api/integrations/alertmanager/events": {},
	}
	protectedCount := 0
	for _, route := range domainRouteContract() {
		request := httptest.NewRequest(route.method, "http://stacklab.test"+route.path, nil)
		response := httptest.NewRecorder()
		served.ServeHTTP(response, request)

		if wantStatus, public := publicRoutes[route.pattern]; public {
			if response.Code != wantStatus {
				t.Errorf("public route %s returned %d, want %d", route.pattern, response.Code, wantStatus)
			}
			continue
		}
		if _, selfAuthenticated := selfAuthenticatedRoutes[route.pattern]; selfAuthenticated {
			if response.Code != http.StatusUnauthorized {
				t.Errorf("self-authenticated route %s returned %d, want %d", route.pattern, response.Code, http.StatusUnauthorized)
			}
			continue
		}

		protectedCount++
		if response.Code != http.StatusUnauthorized {
			t.Errorf("protected route %s returned %d, want %d", route.pattern, response.Code, http.StatusUnauthorized)
		}
	}
	if protectedCount != 133 {
		t.Fatalf("protected route count = %d, want 133", protectedCount)
	}
}

func TestDomainRouteFallbackPolicy(t *testing.T) {
	_, served, _ := newInternalTestHandler(t)

	unknownAPI := httptest.NewRequest(http.MethodGet, "http://stacklab.test/api/not-implemented", nil)
	unknownAPIResponse := httptest.NewRecorder()
	served.ServeHTTP(unknownAPIResponse, unknownAPI)
	if unknownAPIResponse.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous API fallback status = %d, want %d", unknownAPIResponse.Code, http.StatusUnauthorized)
	}

	cookies := loginInternalTestUser(t, served, "test-password")
	authenticatedFallback := performInternalJSONRequest(t, served, http.MethodGet, "/api/not-implemented", nil, cookies)
	if authenticatedFallback.Code != http.StatusNotImplemented {
		t.Fatalf("authenticated API fallback status = %d, want %d", authenticatedFallback.Code, http.StatusNotImplemented)
	}

	frontend := httptest.NewRequest(http.MethodGet, "http://stacklab.test/deep/frontend/route", nil)
	frontendResponse := httptest.NewRecorder()
	served.ServeHTTP(frontendResponse, frontend)
	if frontendResponse.Code != http.StatusOK {
		t.Fatalf("frontend fallback status = %d, want %d", frontendResponse.Code, http.StatusOK)
	}
}
