package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"stacklab/internal/audit"
	"stacklab/internal/auth"
	"stacklab/internal/config"
	"stacklab/internal/configworkspace"
	"stacklab/internal/dockeradmin"
	"stacklab/internal/dockerregistryauth"
	"stacklab/internal/fsmeta"
	"stacklab/internal/gitworkspace"
	"stacklab/internal/hostinfo"
	"stacklab/internal/imageupdates"
	"stacklab/internal/jobs"
	"stacklab/internal/lifecycle"
	"stacklab/internal/limitedio"
	"stacklab/internal/maintenance"
	"stacklab/internal/maintenancejobs"
	"stacklab/internal/notifications"
	"stacklab/internal/scheduler"
	"stacklab/internal/selfupdate"
	"stacklab/internal/stacks"
	"stacklab/internal/stackworkspace"
	"stacklab/internal/store"
	"stacklab/internal/terminal"
	"stacklab/internal/workspacerepair"
)

type fakeHostInfo struct {
	overviewResponse hostinfo.OverviewResponse
	overviewError    error
	metricsResponse  hostinfo.MetricsResponse
	metricsError     error
	lastMetricsQuery hostinfo.MetricsQuery
	logsResponse     hostinfo.StacklabLogsResponse
	logsError        error
	lastLogsQuery    hostinfo.LogsQuery
	settingsResponse hostinfo.SettingsResponse
	settingsError    error
	lastSettings     hostinfo.UpdateSettingsRequest
}

func TestNewHandlerRequiresExplicitRuntimeDependencies(t *testing.T) {
	t.Parallel()

	handler, err := NewHandler(config.Config{}, slog.Default(), Dependencies{})
	if err == nil || handler != nil {
		t.Fatalf("NewHandler() = (%#v, %v), want dependency error", handler, err)
	}
	if !strings.Contains(err.Error(), "runtime context dependency is required") {
		t.Fatalf("NewHandler() error = %q", err)
	}
}

type fakeDockerAdmin struct {
	overviewResponse     dockeradmin.OverviewResponse
	overviewError        error
	daemonConfigResponse dockeradmin.DaemonConfigResponse
	daemonConfigError    error
	validateResponse     dockeradmin.ValidateManagedConfigResponse
	validateError        error
	applyResponse        dockeradmin.ApplyManagedConfigResult
	applyError           error
}

type fakeDockerRegistry struct {
	statusResponse      dockerregistryauth.StatusResponse
	statusError         error
	loginOutput         string
	loginError          error
	logoutOutput        string
	logoutError         error
	lastLogin           dockerregistryauth.LoginRequest
	lastLogout          dockerregistryauth.LogoutRequest
	loginStarted        chan struct{}
	loginWaitForContext bool
}

type fakeConfigWorkspaceReader struct {
	repairResponse configworkspace.RepairPermissionsResponse
	repairError    error
	fileError      error
}

type fakeStackWorkspaceReader struct {
	repairResponse stackworkspace.RepairPermissionsResponse
	repairError    error
}

type fakeSelfUpdate struct {
	overviewResponse selfupdate.OverviewResponse
	overviewError    error
	applyResponse    selfupdate.ApplyResponse
	applyError       error
}

func (f *fakeHostInfo) Overview(ctx context.Context) (hostinfo.OverviewResponse, error) {
	return f.overviewResponse, f.overviewError
}

func (f *fakeHostInfo) Metrics(ctx context.Context, query hostinfo.MetricsQuery) (hostinfo.MetricsResponse, error) {
	f.lastMetricsQuery = query
	return f.metricsResponse, f.metricsError
}

func (f *fakeHostInfo) StacklabLogs(ctx context.Context, query hostinfo.LogsQuery) (hostinfo.StacklabLogsResponse, error) {
	f.lastLogsQuery = query
	return f.logsResponse, f.logsError
}

func (f *fakeHostInfo) GetSettings(ctx context.Context) (hostinfo.SettingsResponse, error) {
	return f.settingsResponse, f.settingsError
}

func (f *fakeHostInfo) UpdateSettings(ctx context.Context, request hostinfo.UpdateSettingsRequest) (hostinfo.SettingsResponse, error) {
	f.lastSettings = request
	f.settingsResponse = hostinfo.SettingsResponse(request)
	return f.settingsResponse, f.settingsError
}

func (f *fakeDockerAdmin) Overview(ctx context.Context) (dockeradmin.OverviewResponse, error) {
	return f.overviewResponse, f.overviewError
}

func (f *fakeDockerAdmin) DaemonConfig(ctx context.Context) (dockeradmin.DaemonConfigResponse, error) {
	return f.daemonConfigResponse, f.daemonConfigError
}

func (f *fakeDockerAdmin) ValidateManagedConfig(ctx context.Context, request dockeradmin.ValidateManagedConfigRequest) (dockeradmin.ValidateManagedConfigResponse, error) {
	return f.validateResponse, f.validateError
}

func (f *fakeDockerAdmin) ApplyManagedConfig(ctx context.Context, request dockeradmin.ApplyManagedConfigRequest) (dockeradmin.ApplyManagedConfigResult, error) {
	return f.applyResponse, f.applyError
}

func (f *fakeDockerRegistry) Status(ctx context.Context) (dockerregistryauth.StatusResponse, error) {
	return f.statusResponse, f.statusError
}

func (f *fakeDockerRegistry) Login(ctx context.Context, request dockerregistryauth.LoginRequest) (string, error) {
	f.lastLogin = request
	if f.loginStarted != nil {
		close(f.loginStarted)
	}
	if f.loginWaitForContext {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return f.loginOutput, f.loginError
}

func (f *fakeDockerRegistry) Logout(ctx context.Context, request dockerregistryauth.LogoutRequest) (string, error) {
	f.lastLogout = request
	return f.logoutOutput, f.logoutError
}

func (f *fakeConfigWorkspaceReader) Tree(ctx context.Context, currentPath string) (configworkspace.TreeResponse, error) {
	return configworkspace.TreeResponse{}, nil
}

func (f *fakeConfigWorkspaceReader) RepairCapability(ctx context.Context, currentPath string) workspacerepair.Capability {
	return f.repairResponse.RepairCapability
}

func (f *fakeConfigWorkspaceReader) File(ctx context.Context, filePath string) (configworkspace.FileResponse, error) {
	return configworkspace.FileResponse{}, f.fileError
}

func (f *fakeConfigWorkspaceReader) SaveFile(ctx context.Context, request configworkspace.SaveFileRequest) (configworkspace.SaveFileResponse, error) {
	return configworkspace.SaveFileResponse{}, nil
}

func (f *fakeConfigWorkspaceReader) RepairPermissions(ctx context.Context, request configworkspace.RepairPermissionsRequest) (configworkspace.RepairPermissionsResponse, error) {
	return f.repairResponse, f.repairError
}

func (f *fakeConfigWorkspaceReader) DeleteFile(ctx context.Context, request configworkspace.DeleteFileRequest) (configworkspace.DeleteFileResponse, error) {
	return configworkspace.DeleteFileResponse{}, nil
}

func (f *fakeStackWorkspaceReader) Tree(ctx context.Context, stackID, currentPath string) (stackworkspace.TreeResponse, error) {
	return stackworkspace.TreeResponse{}, nil
}

func (f *fakeStackWorkspaceReader) File(ctx context.Context, stackID, filePath string) (stackworkspace.FileResponse, error) {
	return stackworkspace.FileResponse{}, nil
}

func (f *fakeStackWorkspaceReader) SaveFile(ctx context.Context, stackID string, request stackworkspace.SaveFileRequest) (stackworkspace.SaveFileResponse, error) {
	return stackworkspace.SaveFileResponse{}, nil
}

func (f *fakeStackWorkspaceReader) RepairPermissions(ctx context.Context, stackID string, request stackworkspace.RepairPermissionsRequest) (stackworkspace.RepairPermissionsResponse, error) {
	return f.repairResponse, f.repairError
}

func (f *fakeSelfUpdate) Overview(ctx context.Context) (selfupdate.OverviewResponse, error) {
	return f.overviewResponse, f.overviewError
}

func (f *fakeSelfUpdate) Apply(ctx context.Context, request selfupdate.ApplyRequest, requestedBy string) (selfupdate.ApplyResponse, error) {
	return f.applyResponse, f.applyError
}

func TestHandlerConfigWorkspaceFileReturnsContentTooLarge(t *testing.T) {
	t.Parallel()

	handler := &Handler{
		configFiles: &fakeConfigWorkspaceReader{fileError: limitedio.NewLimitError(configworkspace.MaxFileContentBytes)},
		logger:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	request := httptest.NewRequest(http.MethodGet, "/api/config/workspace/file?path=large.conf", nil)
	response := httptest.NewRecorder()

	(&workspaceController{Handler: handler}).handleConfigWorkspaceFile(response, request)
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want %d; body=%s", response.Code, http.StatusRequestEntityTooLarge, response.Body.String())
	}
	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				MaxBytes int64 `json:"max_bytes"`
			} `json:"details"`
		} `json:"error"`
	}
	decodeInternalResponse(t, response, &payload)
	if payload.Error.Code != "content_too_large" || payload.Error.Details.MaxBytes != configworkspace.MaxFileContentBytes {
		t.Fatalf("unexpected error payload: %#v", payload)
	}
}

func TestHandlerSeparatesLivenessFromComponentReadiness(t *testing.T) {
	t.Parallel()

	handler := &Handler{
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		readinessChecks: []ReadinessCheck{
			{Name: "database", Check: func(context.Context) error { return errors.New("database unavailable") }},
			{Name: "frontend", Check: func(context.Context) error { return nil }},
			{Name: "runtime", Check: func(context.Context) error { return nil }},
		},
	}

	readyResponse := httptest.NewRecorder()
	handler.handleReady(readyResponse, httptest.NewRequest(http.MethodGet, "/api/ready", nil))
	if readyResponse.Code != http.StatusServiceUnavailable {
		t.Fatalf("ready status = %d, want %d; body=%s", readyResponse.Code, http.StatusServiceUnavailable, readyResponse.Body.String())
	}
	var payload readinessResponse
	decodeInternalResponse(t, readyResponse, &payload)
	if payload.Status != "unavailable" || payload.Checks["database"].Status != "error" || payload.Checks["frontend"].Status != "ok" || payload.Checks["runtime"].Status != "ok" {
		t.Fatalf("unexpected readiness payload: %#v", payload)
	}
	if payload.Checks["database"].Message != "unavailable" {
		t.Fatalf("readiness leaked or omitted safe component message: %#v", payload.Checks["database"])
	}

	liveResponse := httptest.NewRecorder()
	handler.handleLive(liveResponse, httptest.NewRequest(http.MethodGet, "/api/live", nil))
	if liveResponse.Code != http.StatusOK {
		t.Fatalf("live status = %d, want %d; body=%s", liveResponse.Code, http.StatusOK, liveResponse.Body.String())
	}
}

func TestCheckFrontendAssetsRejectsMissingAndEmptyIndex(t *testing.T) {
	t.Parallel()

	frontendDir := t.TempDir()
	if err := checkFrontendAssets(frontendDir); err == nil {
		t.Fatal("checkFrontendAssets(missing) error = nil")
	}
	if err := os.WriteFile(filepath.Join(frontendDir, "index.html"), nil, 0o644); err != nil {
		t.Fatalf("WriteFile(empty index) error = %v", err)
	}
	if err := checkFrontendAssets(frontendDir); err == nil {
		t.Fatal("checkFrontendAssets(empty) error = nil")
	}
	if err := os.WriteFile(filepath.Join(frontendDir, "index.html"), []byte("<!doctype html>"), 0o644); err != nil {
		t.Fatalf("WriteFile(index) error = %v", err)
	}
	if err := checkFrontendAssets(frontendDir); err != nil {
		t.Fatalf("checkFrontendAssets(valid) error = %v", err)
	}
}

func TestHandlerPutDefinitionReturnsStackLockedWhenAnotherJobOwnsStack(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	stackID := "fixture-save-locked"

	createResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/stacks", map[string]any{
		"stack_id":            stackID,
		"compose_yaml":        "services:\n  app:\n    image: nginx:alpine\n",
		"env":                 "",
		"create_config_dir":   false,
		"create_data_dir":     false,
		"deploy_after_create": false,
	}, cookies)
	if createResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/stacks status = %d, want %d", createResponse.Code, http.StatusOK)
	}

	lockingJob, err := handler.jobs.Start(context.Background(), stackID, "up", "local")
	if err != nil {
		t.Fatalf("jobs.Start() error = %v", err)
	}
	t.Cleanup(func() {
		_, _ = handler.jobs.FinishSucceeded(context.Background(), lockingJob)
	})

	putResponse := performInternalJSONRequest(t, served, http.MethodPut, "/api/stacks/"+stackID+"/definition", map[string]any{
		"compose_yaml":        "services:\n  app:\n    image: nginx:alpine\n",
		"env":                 "",
		"validate_after_save": true,
	}, cookies)
	if putResponse.Code != http.StatusConflict {
		t.Fatalf("PUT /api/stacks/%s/definition status = %d, want %d; body=%s", stackID, putResponse.Code, http.StatusConflict, putResponse.Body.String())
	}

	var errorPayload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	decodeInternalResponse(t, putResponse, &errorPayload)
	if errorPayload.Error.Code != "stack_locked" {
		t.Fatalf("unexpected error payload: %#v", errorPayload)
	}
}

func TestHandlerHostOverviewAndLogs(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	host := &fakeHostInfo{
		overviewResponse: hostinfo.OverviewResponse{
			Host: hostinfo.HostMeta{
				Hostname:      "fixture-host",
				OSName:        "Fixture Linux",
				KernelVersion: "6.1.0",
				Architecture:  "linux-amd64",
				UptimeSeconds: 123,
			},
			Stacklab: hostinfo.StacklabMeta{
				Version:   "2026.04.0",
				Commit:    "abc1234",
				StartedAt: time.Unix(1_712_598_000, 0).UTC(),
			},
			Docker: hostinfo.DockerMeta{
				EngineVersion:  "28.5.1",
				ComposeVersion: "2.39.2",
			},
		},
		metricsResponse: hostinfo.MetricsResponse{
			SampleIntervalSeconds:           1,
			BackgroundSampleIntervalSeconds: 30,
			ActiveSampleIntervalSeconds:     1,
			HistoryWindowSeconds:            1800,
			Current: &hostinfo.HostMetricSample{
				SampledAt: time.Unix(1_712_598_700, 0).UTC(),
				CPU: hostinfo.CPUUsage{
					CoreCount:    4,
					LoadAverage:  []float64{0.3, 0.2, 0.1},
					UsagePercent: 12.4,
				},
				Memory: hostinfo.MemoryUsage{
					TotalBytes:     1024,
					UsedBytes:      512,
					AvailableBytes: 512,
					UsagePercent:   50,
				},
				Swap: hostinfo.SwapUsage{
					TotalBytes:     4096,
					UsedBytes:      1024,
					AvailableBytes: 3072,
					UsagePercent:   25,
				},
				Temperatures: hostinfo.TemperatureUsage{
					CPUCelsius: pointerTo(42.5),
					Sensors: []hostinfo.TemperatureSensor{
						{Name: "coretemp", Label: "Package id 0", TemperatureCelsius: 42.5},
					},
				},
				Filesystems: []hostinfo.FilesystemUsage{
					{
						MountPoint:     "/srv/stacklab",
						Device:         "/dev/sda1",
						FSType:         "ext4",
						TotalBytes:     2048,
						UsedBytes:      1024,
						AvailableBytes: 1024,
						UsagePercent:   50,
						Primary:        true,
					},
				},
				DiskIO: hostinfo.DiskIOUsage{
					TotalReadBytesPerSec:  256,
					TotalWriteBytesPerSec: 128,
					Devices: []hostinfo.DiskIODeviceUsage{
						{Name: "sda", ReadBytes: 4096, WriteBytes: 2048, ReadBytesPerSec: 256, WriteBytesPerSec: 128},
					},
				},
				Network: hostinfo.NetworkUsage{
					TotalRXBytesPerSec: 128,
					TotalTXBytesPerSec: 64,
					Interfaces: []hostinfo.NetworkInterfaceUsage{
						{Name: "eth0", RXBytes: 1024, TXBytes: 2048, RXBytesPerSec: 128, TXBytesPerSec: 64},
					},
				},
			},
		},
		logsResponse: hostinfo.StacklabLogsResponse{
			Items: []hostinfo.StacklabLogEntry{
				{
					Timestamp: time.Unix(1_712_598_800, 0).UTC(),
					Level:     "info",
					Message:   "started",
					Cursor:    "s=cursor-1",
				},
			},
			NextCursor: "s=cursor-1",
			HasMore:    false,
		},
	}
	handler.hostInfo = host
	cookies := loginInternalTestUser(t, served, "test-password")

	overviewResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/host/overview", nil, cookies)
	if overviewResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/host/overview status = %d, want %d; body=%s", overviewResponse.Code, http.StatusOK, overviewResponse.Body.String())
	}
	var overviewPayload hostinfo.OverviewResponse
	decodeInternalResponse(t, overviewResponse, &overviewPayload)
	if overviewPayload.Host.Hostname != "fixture-host" || overviewPayload.Stacklab.Version != "2026.04.0" {
		t.Fatalf("unexpected overview payload: %#v", overviewPayload)
	}

	metricsResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/host/metrics?since=2026-04-04T12%3A00%3A00Z", nil, cookies)
	if metricsResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/host/metrics status = %d, want %d; body=%s", metricsResponse.Code, http.StatusOK, metricsResponse.Body.String())
	}
	var metricsPayload hostinfo.MetricsResponse
	decodeInternalResponse(t, metricsResponse, &metricsPayload)
	if metricsPayload.SampleIntervalSeconds != 1 || metricsPayload.Current == nil || metricsPayload.Current.Network.TotalRXBytesPerSec != 128 || metricsPayload.Current.Swap.UsagePercent != 25 || metricsPayload.Current.DiskIO.TotalReadBytesPerSec != 256 {
		t.Fatalf("unexpected metrics payload: %#v", metricsPayload)
	}
	if host.lastMetricsQuery.Since == nil || !host.lastMetricsQuery.Since.Equal(time.Date(2026, 4, 4, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("unexpected metrics query: %#v", host.lastMetricsQuery)
	}

	logsResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/host/stacklab-logs?limit=25&level=error&q=bind&cursor=s%3Dprev", nil, cookies)
	if logsResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/host/stacklab-logs status = %d, want %d; body=%s", logsResponse.Code, http.StatusOK, logsResponse.Body.String())
	}
	if host.lastLogsQuery.Limit != 25 || host.lastLogsQuery.Level != "error" || host.lastLogsQuery.Search != "bind" || host.lastLogsQuery.Cursor != "s=prev" {
		t.Fatalf("unexpected logs query: %#v", host.lastLogsQuery)
	}
}

func TestHandlerHostSettings(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	host := &fakeHostInfo{settingsResponse: hostinfo.SettingsResponse{PublicIPLookupEnabled: false}}
	handler.hostInfo = host
	cookies := loginInternalTestUser(t, served, "test-password")

	getResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/settings/host", nil, cookies)
	if getResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/settings/host status = %d, want %d; body=%s", getResponse.Code, http.StatusOK, getResponse.Body.String())
	}
	var initial hostinfo.SettingsResponse
	decodeInternalResponse(t, getResponse, &initial)
	if initial.PublicIPLookupEnabled {
		t.Fatalf("initial.PublicIPLookupEnabled = true, want false")
	}

	updateResponse := performInternalJSONRequest(t, served, http.MethodPut, "/api/settings/host", map[string]any{
		"public_ip_lookup_enabled": true,
	}, cookies)
	if updateResponse.Code != http.StatusOK {
		t.Fatalf("PUT /api/settings/host status = %d, want %d; body=%s", updateResponse.Code, http.StatusOK, updateResponse.Body.String())
	}
	if !host.lastSettings.PublicIPLookupEnabled {
		t.Fatalf("host.lastSettings.PublicIPLookupEnabled = false, want true")
	}
}

func TestHandlerStacklabLogsUnavailable(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	handler.hostInfo = &fakeHostInfo{logsError: hostinfo.ErrLogsUnavailable}
	cookies := loginInternalTestUser(t, served, "test-password")

	response := performInternalJSONRequest(t, served, http.MethodGet, "/api/host/stacklab-logs", nil, cookies)
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/host/stacklab-logs status = %d, want %d; body=%s", response.Code, http.StatusServiceUnavailable, response.Body.String())
	}
}

func TestHandlerHostMetricsRejectsInvalidSince(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	handler.hostInfo = &fakeHostInfo{}
	cookies := loginInternalTestUser(t, served, "test-password")

	response := performInternalJSONRequest(t, served, http.MethodGet, "/api/host/metrics?since=not-a-time", nil, cookies)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/host/metrics?since=not-a-time status = %d, want %d; body=%s", response.Code, http.StatusBadRequest, response.Body.String())
	}
}

func TestHandlerStacklabLogsRejectsInvalidLimit(t *testing.T) {
	t.Parallel()

	_, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	response := performInternalJSONRequest(t, served, http.MethodGet, "/api/host/stacklab-logs?limit=0", nil, cookies)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/host/stacklab-logs?limit=0 status = %d, want %d; body=%s", response.Code, http.StatusBadRequest, response.Body.String())
	}
}

func TestHandlerDockerAdminOverviewAndDaemonConfig(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	docker := &fakeDockerAdmin{
		overviewResponse: dockeradmin.OverviewResponse{
			Service: dockeradmin.ServiceStatus{
				Manager:       "systemd",
				Supported:     true,
				UnitName:      "docker.service",
				LoadState:     "loaded",
				ActiveState:   "active",
				SubState:      "running",
				UnitFileState: "enabled",
				FragmentPath:  "/lib/systemd/system/docker.service",
			},
			Engine: dockeradmin.EngineStatus{
				Available:      true,
				Version:        "28.5.1",
				ComposeVersion: "2.39.2",
			},
			DaemonConfig: dockeradmin.DaemonConfigMeta{
				Path:           "/etc/docker/daemon.json",
				Exists:         true,
				ValidJSON:      true,
				ConfiguredKeys: []string{"dns"},
				WriteCapability: dockeradmin.WriteCapability{
					Supported:   true,
					ManagedKeys: []string{"dns", "registry_mirrors", "insecure_registries", "live_restore"},
				},
				Summary: dockeradmin.DaemonConfigSummary{
					DNS:                []string{"192.168.1.2"},
					RegistryMirrors:    []string{},
					InsecureRegistries: []string{},
				},
			},
			WriteCapability: dockeradmin.WriteCapability{
				Supported:   true,
				ManagedKeys: []string{"dns", "registry_mirrors", "insecure_registries", "live_restore"},
			},
		},
		daemonConfigResponse: dockeradmin.DaemonConfigResponse{
			DaemonConfigMeta: dockeradmin.DaemonConfigMeta{
				Path:           "/etc/docker/daemon.json",
				Exists:         true,
				ValidJSON:      true,
				ConfiguredKeys: []string{"dns"},
				WriteCapability: dockeradmin.WriteCapability{
					Supported:   true,
					ManagedKeys: []string{"dns", "registry_mirrors", "insecure_registries", "live_restore"},
				},
				Summary: dockeradmin.DaemonConfigSummary{
					DNS:                []string{"192.168.1.2"},
					RegistryMirrors:    []string{},
					InsecureRegistries: []string{},
				},
			},
			Content: pointerTo(`{"dns":["192.168.1.2"]}`),
		},
		validateResponse: dockeradmin.ValidateManagedConfigResponse{
			WriteCapability: dockeradmin.WriteCapability{
				Supported:   true,
				ManagedKeys: []string{"dns", "registry_mirrors", "insecure_registries", "live_restore"},
			},
			ChangedKeys:     []string{"dns"},
			RequiresRestart: true,
			Warnings:        []string{"Applying Docker daemon settings requires a Docker restart."},
			Preview: dockeradmin.DaemonConfigPreview{
				Path:           "/etc/docker/daemon.json",
				Content:        "{\n  \"dns\": [\n    \"1.1.1.1\"\n  ]\n}\n",
				ConfiguredKeys: []string{"dns"},
				Summary: dockeradmin.DaemonConfigSummary{
					DNS:                []string{"1.1.1.1"},
					RegistryMirrors:    []string{},
					InsecureRegistries: []string{},
				},
			},
		},
		applyResponse: dockeradmin.ApplyManagedConfigResult{
			ChangedKeys:        []string{"dns"},
			BackupPath:         "/var/lib/stacklab/docker-admin/daemon-20260409T120000Z.json",
			ServiceActiveState: "active",
		},
	}
	handler.dockerAdmin = docker
	cookies := loginInternalTestUser(t, served, "test-password")

	overviewResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/docker/admin/overview", nil, cookies)
	if overviewResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/docker/admin/overview status = %d, want %d; body=%s", overviewResponse.Code, http.StatusOK, overviewResponse.Body.String())
	}
	var overviewPayload dockeradmin.OverviewResponse
	decodeInternalResponse(t, overviewResponse, &overviewPayload)
	if !overviewPayload.Engine.Available || overviewPayload.DaemonConfig.Path != "/etc/docker/daemon.json" {
		t.Fatalf("unexpected docker admin overview payload: %#v", overviewPayload)
	}

	configResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/docker/admin/daemon-config", nil, cookies)
	if configResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/docker/admin/daemon-config status = %d, want %d; body=%s", configResponse.Code, http.StatusOK, configResponse.Body.String())
	}
	var configPayload dockeradmin.DaemonConfigResponse
	decodeInternalResponse(t, configResponse, &configPayload)
	if configPayload.Content == nil || !strings.Contains(*configPayload.Content, "192.168.1.2") {
		t.Fatalf("unexpected docker daemon config payload: %#v", configPayload)
	}

	validateResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/docker/admin/daemon-config/validate", map[string]any{
		"settings": map[string]any{
			"dns": []string{"1.1.1.1"},
		},
	}, cookies)
	if validateResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/docker/admin/daemon-config/validate status = %d, want %d; body=%s", validateResponse.Code, http.StatusOK, validateResponse.Body.String())
	}
	var validatePayload dockeradmin.ValidateManagedConfigResponse
	decodeInternalResponse(t, validateResponse, &validatePayload)
	if len(validatePayload.ChangedKeys) != 1 || validatePayload.ChangedKeys[0] != "dns" {
		t.Fatalf("unexpected docker daemon validate payload: %#v", validatePayload)
	}

	applyResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/docker/admin/daemon-config/apply", map[string]any{
		"settings": map[string]any{
			"dns": []string{"1.1.1.1"},
		},
	}, cookies)
	if applyResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/docker/admin/daemon-config/apply status = %d, want %d; body=%s", applyResponse.Code, http.StatusOK, applyResponse.Body.String())
	}
	var applyPayload struct {
		Job store.Job `json:"job"`
	}
	decodeInternalResponse(t, applyResponse, &applyPayload)
	if applyPayload.Job.Action != "apply_docker_daemon_config" || applyPayload.Job.State != "running" {
		t.Fatalf("unexpected docker daemon apply payload: %#v", applyPayload)
	}
	waitForInternalJobState(t, served, cookies, applyPayload.Job.ID, "succeeded")
}

func TestHandlerDockerRegistryStatusLoginAndLogout(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	registry := &fakeDockerRegistry{
		statusResponse: dockerregistryauth.StatusResponse{
			DockerConfigPath: "/var/lib/stacklab/docker/config.json",
			Exists:           true,
			ValidJSON:        true,
			Items: []dockerregistryauth.RegistryEntry{
				{
					Registry:   "ghcr.io",
					Configured: true,
					Username:   "bob",
					Source:     "docker_config",
					LastError:  "",
				},
			},
		},
		loginOutput:  "Login Succeeded",
		logoutOutput: "Removing login credentials for ghcr.io",
	}
	handler.dockerRegistry = registry
	cookies := loginInternalTestUser(t, served, "test-password")

	statusResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/docker/registries", nil, cookies)
	if statusResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/docker/registries status = %d, want %d; body=%s", statusResponse.Code, http.StatusOK, statusResponse.Body.String())
	}
	var statusPayload dockerregistryauth.StatusResponse
	decodeInternalResponse(t, statusResponse, &statusPayload)
	if statusPayload.DockerConfigPath != "/var/lib/stacklab/docker/config.json" || len(statusPayload.Items) != 1 || statusPayload.Items[0].Registry != "ghcr.io" {
		t.Fatalf("unexpected docker registry status payload: %#v", statusPayload)
	}

	loginResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/docker/registries/login", map[string]any{
		"registry": "ghcr.io",
		"username": "bob",
		"password": "secret-token",
	}, cookies)
	if loginResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/docker/registries/login status = %d, want %d; body=%s", loginResponse.Code, http.StatusOK, loginResponse.Body.String())
	}
	loginJobID := assertInternalRunningJob(t, loginResponse, "docker_registry_login")
	waitForInternalJobState(t, served, cookies, loginJobID, "succeeded")
	if registry.lastLogin.Registry != "ghcr.io" || registry.lastLogin.Username != "bob" || registry.lastLogin.Password != "secret-token" {
		t.Fatalf("unexpected login request: %#v", registry.lastLogin)
	}

	logoutResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/docker/registries/logout", map[string]any{
		"registry": "ghcr.io",
	}, cookies)
	if logoutResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/docker/registries/logout status = %d, want %d; body=%s", logoutResponse.Code, http.StatusOK, logoutResponse.Body.String())
	}
	logoutJobID := assertInternalRunningJob(t, logoutResponse, "docker_registry_logout")
	waitForInternalJobState(t, served, cookies, logoutJobID, "succeeded")
	if registry.lastLogout.Registry != "ghcr.io" {
		t.Fatalf("unexpected logout request: %#v", registry.lastLogout)
	}
}

func TestHandlerDockerRegistryLoginRejectsStackResourceConflict(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	stackJob, err := handler.jobs.Start(context.Background(), "demo", "pull", "local")
	if err != nil {
		t.Fatalf("jobs.Start(stack) error = %v", err)
	}
	t.Cleanup(func() {
		_, _ = handler.jobs.FinishSucceeded(context.Background(), stackJob)
	})

	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/docker/registries/login", map[string]any{
		"registry": "ghcr.io",
		"username": "bob",
		"password": "secret-token",
	}, cookies)
	if response.Code != http.StatusConflict {
		t.Fatalf("POST /api/docker/registries/login status = %d, want %d; body=%s", response.Code, http.StatusConflict, response.Body.String())
	}
	var payload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	decodeInternalResponse(t, response, &payload)
	if payload.Error.Code != "conflict" {
		t.Fatalf("conflict error code = %q, want conflict", payload.Error.Code)
	}
}

func TestHandlerDockerRegistryLoginCancelsWithAppContext(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	appCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	handler.appCtx = appCtx
	handler.cfg.DockerRegistryAuthTimeout = time.Hour
	registry := &fakeDockerRegistry{
		loginStarted:        make(chan struct{}),
		loginWaitForContext: true,
	}
	handler.dockerRegistry = registry
	cookies := loginInternalTestUser(t, served, "test-password")

	loginResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/docker/registries/login", map[string]any{
		"registry": "ghcr.io",
		"username": "bob",
		"password": "secret-token",
	}, cookies)
	if loginResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/docker/registries/login status = %d, want %d; body=%s", loginResponse.Code, http.StatusOK, loginResponse.Body.String())
	}
	loginJobID := assertInternalRunningJob(t, loginResponse, "docker_registry_login")

	select {
	case <-registry.loginStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for docker registry login to start")
	}

	cancel()
	waitForInternalJobState(t, served, cookies, loginJobID, "cancelled")

	job, err := handler.jobs.Get(context.Background(), loginJobID)
	if err != nil {
		t.Fatalf("jobs.Get() error = %v", err)
	}
	if job.ErrorCode != "docker_registry_login_cancelled" {
		t.Fatalf("job error code = %q, want docker_registry_login_cancelled", job.ErrorCode)
	}
	if job.Workflow == nil || len(job.Workflow.Steps) != 1 || job.Workflow.Steps[0].State != "cancelled" {
		t.Fatalf("unexpected cancelled workflow: %#v", job.Workflow)
	}
}

func TestRuntimeShutdownWaitsForDetachedJobFinalization(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	handler.cfg.DockerRegistryAuthTimeout = time.Hour
	registry := &fakeDockerRegistry{
		loginStarted:        make(chan struct{}),
		loginWaitForContext: true,
	}
	handler.dockerRegistry = registry
	cookies := loginInternalTestUser(t, served, "test-password")

	loginResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/docker/registries/login", map[string]any{
		"registry": "ghcr.io",
		"username": "bob",
		"password": "secret-token",
	}, cookies)
	if loginResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/docker/registries/login status = %d, want %d; body=%s", loginResponse.Code, http.StatusOK, loginResponse.Body.String())
	}
	loginJobID := assertInternalRunningJob(t, loginResponse, "docker_registry_login")
	select {
	case <-registry.loginStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Docker registry login to start")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	workers, ok := handler.workers.(*lifecycle.Manager)
	if !ok {
		t.Fatalf("handler workers type = %T, want *lifecycle.Manager", handler.workers)
	}
	workers.Stop()
	if err := handler.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Handler.Shutdown() error = %v", err)
	}
	if err := workers.Wait(shutdownCtx); err != nil {
		t.Fatalf("Workers.Wait() error = %v", err)
	}
	job, err := handler.jobs.Get(context.Background(), loginJobID)
	if err != nil {
		t.Fatalf("jobs.Get() error = %v", err)
	}
	if job.State != "cancelled" || job.ErrorCode != "docker_registry_login_cancelled" || job.FinishedAt == nil {
		t.Fatalf("job after shutdown = %#v, want finalized cancellation", job)
	}
}

func TestHandlerDockerRegistryLoginTimesOut(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	handler.cfg.DockerRegistryAuthTimeout = 10 * time.Millisecond
	registry := &fakeDockerRegistry{
		loginStarted:        make(chan struct{}),
		loginWaitForContext: true,
	}
	handler.dockerRegistry = registry
	cookies := loginInternalTestUser(t, served, "test-password")

	loginResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/docker/registries/login", map[string]any{
		"registry": "ghcr.io",
		"username": "bob",
		"password": "secret-token",
	}, cookies)
	if loginResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/docker/registries/login status = %d, want %d; body=%s", loginResponse.Code, http.StatusOK, loginResponse.Body.String())
	}
	loginJobID := assertInternalRunningJob(t, loginResponse, "docker_registry_login")

	select {
	case <-registry.loginStarted:
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for docker registry login to start")
	}

	waitForInternalJobState(t, served, cookies, loginJobID, "timed_out")

	job, err := handler.jobs.Get(context.Background(), loginJobID)
	if err != nil {
		t.Fatalf("jobs.Get() error = %v", err)
	}
	if job.ErrorCode != "docker_registry_login_timed_out" {
		t.Fatalf("job error code = %q, want docker_registry_login_timed_out", job.ErrorCode)
	}
	if job.Workflow == nil || len(job.Workflow.Steps) != 1 || job.Workflow.Steps[0].State != "timed_out" {
		t.Fatalf("unexpected timed-out workflow: %#v", job.Workflow)
	}
}

func TestHandlerDockerRegistryLoginValidation(t *testing.T) {
	t.Parallel()

	_, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/docker/registries/login", map[string]any{
		"registry": "ghcr.io",
		"username": "",
		"password": "secret-token",
	}, cookies)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/docker/registries/login status = %d, want %d; body=%s", response.Code, http.StatusBadRequest, response.Body.String())
	}
}

func TestHandlerStacklabUpdateOverviewAndApply(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	update := &fakeSelfUpdate{
		overviewResponse: selfupdate.OverviewResponse{
			CurrentVersion: "2026.04.0",
			InstallMode:    "apt",
			Package: selfupdate.PackageStatus{
				Supported:         true,
				Name:              "stacklab",
				InstalledVersion:  "2026.04.0",
				CandidateVersion:  "2026.04.1",
				ConfiguredChannel: "stable",
				UpdateAvailable:   true,
			},
			WriteCapability: selfupdate.WriteCapability{
				Supported: true,
			},
			Runtime: &selfupdate.RuntimeStatus{
				JobID:           "job_update",
				PendingFinalize: false,
			},
		},
		applyResponse: selfupdate.ApplyResponse{
			Started: true,
			Job: store.Job{
				ID:      "job_update",
				Action:  "self_update_stacklab",
				State:   "running",
				StackID: "",
			},
			Package: selfupdate.PackageStatus{
				Supported:         true,
				Name:              "stacklab",
				InstalledVersion:  "2026.04.0",
				CandidateVersion:  "2026.04.1",
				ConfiguredChannel: "stable",
				UpdateAvailable:   true,
			},
			Runtime: &selfupdate.RuntimeStatus{
				JobID:            "job_update",
				PendingFinalize:  false,
				RequestedVersion: "2026.04.1",
			},
		},
	}
	handler.selfUpdate = update
	cookies := loginInternalTestUser(t, served, "test-password")

	overviewResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/stacklab/update/overview", nil, cookies)
	if overviewResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/stacklab/update/overview status = %d, want %d; body=%s", overviewResponse.Code, http.StatusOK, overviewResponse.Body.String())
	}
	var overviewPayload selfupdate.OverviewResponse
	decodeInternalResponse(t, overviewResponse, &overviewPayload)
	if overviewPayload.InstallMode != "apt" || overviewPayload.Package.CandidateVersion != "2026.04.1" {
		t.Fatalf("unexpected stacklab update overview payload: %#v", overviewPayload)
	}

	applyBody := map[string]any{
		"expected_candidate_version": "2026.04.1",
		"refresh_package_index":      true,
	}
	applyResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/stacklab/update/apply", applyBody, cookies)
	if applyResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/stacklab/update/apply status = %d, want %d; body=%s", applyResponse.Code, http.StatusOK, applyResponse.Body.String())
	}
	var applyPayload selfupdate.ApplyResponse
	decodeInternalResponse(t, applyResponse, &applyPayload)
	if !applyPayload.Started || applyPayload.Job.Action != "self_update_stacklab" {
		t.Fatalf("unexpected stacklab update apply payload: %#v", applyPayload)
	}
}

func TestHandlerListActiveJobs(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	stackJob, err := handler.jobs.Start(context.Background(), "demo", "pull", "local")
	if err != nil {
		t.Fatalf("jobs.Start(stack) error = %v", err)
	}
	stackWorkflow := []store.JobWorkflowStep{
		{Action: "pull", State: "running", TargetStackID: "demo"},
		{Action: "up", State: "queued", TargetStackID: "demo"},
	}
	stackJob, err = handler.jobs.UpdateWorkflow(context.Background(), stackJob, stackWorkflow)
	if err != nil {
		t.Fatalf("jobs.UpdateWorkflow(stack) error = %v", err)
	}
	if err := handler.jobs.PublishEvent(context.Background(), stackJob, "job_step_started", "Starting pull for demo.", "", &store.JobEventStep{
		Index:         1,
		Total:         2,
		Action:        "pull",
		TargetStackID: "demo",
	}); err != nil {
		t.Fatalf("jobs.PublishEvent(stack) error = %v", err)
	}

	globalJob, err := handler.jobs.StartWithResources(context.Background(), "", "update_stacks", "local", jobs.ImageUpdatesResource())
	if err != nil {
		t.Fatalf("jobs.Start(global) error = %v", err)
	}
	globalWorkflow := []store.JobWorkflowStep{
		{Action: "pull", State: "running", TargetStackID: "demo"},
		{Action: "up", State: "queued", TargetStackID: "demo"},
	}
	globalJob, err = handler.jobs.UpdateWorkflow(context.Background(), globalJob, globalWorkflow)
	if err != nil {
		t.Fatalf("jobs.UpdateWorkflow(global) error = %v", err)
	}
	if err := handler.jobs.PublishEvent(context.Background(), globalJob, "job_step_started", "Starting pull for demo.", "", &store.JobEventStep{
		Index:         1,
		Total:         2,
		Action:        "pull",
		TargetStackID: "demo",
	}); err != nil {
		t.Fatalf("jobs.PublishEvent(global) error = %v", err)
	}

	finishedJob, err := handler.jobs.Start(context.Background(), "old", "restart", "local")
	if err != nil {
		t.Fatalf("jobs.Start(finished) error = %v", err)
	}
	if _, err := handler.jobs.FinishSucceeded(context.Background(), finishedJob); err != nil {
		t.Fatalf("jobs.FinishSucceeded() error = %v", err)
	}

	response := performInternalJSONRequest(t, served, http.MethodGet, "/api/jobs/active", nil, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs/active status = %d, want %d; body=%s", response.Code, http.StatusOK, response.Body.String())
	}

	var payload struct {
		Items []struct {
			ID          string  `json:"id"`
			StackID     *string `json:"stack_id"`
			Action      string  `json:"action"`
			State       string  `json:"state"`
			CurrentStep *struct {
				Index         int    `json:"index"`
				Total         int    `json:"total"`
				Action        string `json:"action"`
				TargetStackID string `json:"target_stack_id"`
			} `json:"current_step"`
			LatestEvent *struct {
				Event string `json:"event"`
				Step  *struct {
					TargetStackID string `json:"target_stack_id"`
				} `json:"step"`
			} `json:"latest_event"`
		} `json:"items"`
		Summary struct {
			ActiveCount          int `json:"active_count"`
			RunningCount         int `json:"running_count"`
			QueuedCount          int `json:"queued_count"`
			CancelRequestedCount int `json:"cancel_requested_count"`
		} `json:"summary"`
	}
	decodeInternalResponse(t, response, &payload)

	if payload.Summary.ActiveCount != 2 || payload.Summary.RunningCount != 2 {
		t.Fatalf("unexpected summary payload: %#v", payload.Summary)
	}
	if len(payload.Items) != 2 {
		t.Fatalf("len(items) = %d, want 2", len(payload.Items))
	}

	var foundGlobal, foundStack bool
	for _, item := range payload.Items {
		switch item.Action {
		case "update_stacks":
			foundGlobal = true
			if item.StackID != nil {
				t.Fatalf("global job stack_id = %#v, want nil", item.StackID)
			}
		case "pull":
			foundStack = true
			if item.StackID == nil || *item.StackID != "demo" {
				t.Fatalf("stack job stack_id = %#v, want demo", item.StackID)
			}
		}
		if item.CurrentStep == nil || item.CurrentStep.TargetStackID != "demo" {
			t.Fatalf("unexpected current_step payload: %#v", item.CurrentStep)
		}
		if item.LatestEvent == nil || item.LatestEvent.Event != "job_step_started" {
			t.Fatalf("unexpected latest_event payload: %#v", item.LatestEvent)
		}
	}
	if !foundGlobal || !foundStack {
		t.Fatalf("missing expected jobs in payload: %#v", payload.Items)
	}
}

func TestHandlerCancelJob(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	job, err := handler.jobs.Start(context.Background(), "demo", "pull", "local")
	if err != nil {
		t.Fatalf("jobs.Start() error = %v", err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	unregister := handler.jobs.RegisterCancel(job.ID, cancel)
	defer unregister()

	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/jobs/"+job.ID+"/cancel", nil, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/jobs/%s/cancel status = %d, want %d; body=%s", job.ID, response.Code, http.StatusOK, response.Body.String())
	}
	if runCtx.Err() != context.Canceled {
		t.Fatalf("run context error = %v, want context.Canceled", runCtx.Err())
	}

	var payload struct {
		Job struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"job"`
	}
	decodeInternalResponse(t, response, &payload)
	if payload.Job.ID != job.ID || payload.Job.State != "cancel_requested" {
		t.Fatalf("unexpected cancel payload: %#v", payload.Job)
	}

	uncancellable, err := handler.jobs.Start(context.Background(), "other", "pull", "local")
	if err != nil {
		t.Fatalf("jobs.Start(uncancellable) error = %v", err)
	}
	conflictResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/jobs/"+uncancellable.ID+"/cancel", nil, cookies)
	if conflictResponse.Code != http.StatusConflict {
		t.Fatalf("POST /api/jobs/%s/cancel status = %d, want %d; body=%s", uncancellable.ID, conflictResponse.Code, http.StatusConflict, conflictResponse.Body.String())
	}
}

func TestHandlerGetJobEvents(t *testing.T) {
	t.Parallel()

	handler, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	retainedJob, err := handler.jobs.Start(context.Background(), "demo", "pull", "local")
	if err != nil {
		t.Fatalf("jobs.Start(retained) error = %v", err)
	}
	if err := handler.jobs.PublishEvent(context.Background(), retainedJob, "job_step_started", "Starting pull for demo.", "", &store.JobEventStep{
		Index:         1,
		Total:         1,
		Action:        "pull",
		TargetStackID: "demo",
	}); err != nil {
		t.Fatalf("jobs.PublishEvent(retained) error = %v", err)
	}

	retainedResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/jobs/"+retainedJob.ID+"/events", nil, cookies)
	if retainedResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs/%s/events status = %d, want %d; body=%s", retainedJob.ID, retainedResponse.Code, http.StatusOK, retainedResponse.Body.String())
	}
	var retainedPayload struct {
		JobID    string `json:"job_id"`
		Retained bool   `json:"retained"`
		Message  string `json:"message"`
		Items    []struct {
			Sequence int    `json:"sequence"`
			Event    string `json:"event"`
			Step     *struct {
				TargetStackID string `json:"target_stack_id"`
			} `json:"step"`
		} `json:"items"`
	}
	decodeInternalResponse(t, retainedResponse, &retainedPayload)
	if retainedPayload.JobID != retainedJob.ID || !retainedPayload.Retained || retainedPayload.Message != "" {
		t.Fatalf("unexpected retained payload header: %#v", retainedPayload)
	}
	if len(retainedPayload.Items) < 2 {
		t.Fatalf("expected retained items, got %#v", retainedPayload.Items)
	}
	if retainedPayload.Items[1].Event != "job_step_started" || retainedPayload.Items[1].Step == nil || retainedPayload.Items[1].Step.TargetStackID != "demo" {
		t.Fatalf("unexpected retained event payload: %#v", retainedPayload.Items)
	}

	jobStore, err := store.Open(cfg.DatabasePath)
	if err != nil {
		t.Fatalf("store.Open(job setup) error = %v", err)
	}
	defer func() {
		if err := jobStore.Close(); err != nil {
			t.Fatalf("Store.Close(job setup) error = %v", err)
		}
	}()
	now := time.Now().UTC()
	purgedJob := store.Job{
		ID:          "job_purged_fixture",
		StackID:     "old",
		Action:      "restart",
		State:       "succeeded",
		RequestedBy: "local",
		RequestedAt: now.Add(-2 * time.Minute),
		StartedAt:   pointerTo(now.Add(-90 * time.Second)),
		FinishedAt:  pointerTo(now.Add(-30 * time.Second)),
	}
	if err := jobStore.CreateJob(context.Background(), purgedJob); err != nil {
		t.Fatalf("CreateJob(purged fixture) error = %v", err)
	}

	purgedResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/jobs/"+purgedJob.ID+"/events", nil, cookies)
	if purgedResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs/%s/events status = %d, want %d; body=%s", purgedJob.ID, purgedResponse.Code, http.StatusOK, purgedResponse.Body.String())
	}
	var purgedPayload struct {
		JobID    string `json:"job_id"`
		Retained bool   `json:"retained"`
		Message  string `json:"message"`
		Items    []any  `json:"items"`
	}
	decodeInternalResponse(t, purgedResponse, &purgedPayload)
	if purgedPayload.JobID != purgedJob.ID || purgedPayload.Retained {
		t.Fatalf("unexpected purged payload header: %#v", purgedPayload)
	}
	if purgedPayload.Message != "Detailed output for this job is no longer retained." || len(purgedPayload.Items) != 0 {
		t.Fatalf("unexpected purged payload body: %#v", purgedPayload)
	}
}

func TestHandlerImageUpdateCheckRejectsConcurrentRun(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	lockingJob, err := handler.jobs.StartWithResources(context.Background(), "", "check_image_updates", "local", jobs.ImageUpdatesResource())
	if err != nil {
		t.Fatalf("StartWithResources(locking image check) error = %v", err)
	}
	t.Cleanup(func() {
		_, _ = handler.jobs.FinishSucceeded(context.Background(), lockingJob)
	})

	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/maintenance/image-updates/check", map[string]any{}, cookies)
	if response.Code != http.StatusConflict {
		t.Fatalf("POST /api/maintenance/image-updates/check status = %d, want %d; body=%s", response.Code, http.StatusConflict, response.Body.String())
	}

	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	decodeInternalResponse(t, response, &payload)
	if payload.Error.Code != "conflict" || payload.Error.Message != "Another image update check is already running." {
		t.Fatalf("unexpected error payload: %#v", payload)
	}
}

func TestHandlerConfigWorkspaceTreeFileAndSave(t *testing.T) {
	t.Parallel()

	handler, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	configRoot := filepath.Join(cfg.RootDir, "config")
	if err := os.MkdirAll(filepath.Join(configRoot, "nextcloud"), 0o755); err != nil {
		t.Fatalf("MkdirAll(config nextcloud) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(configRoot, "nextcloud", "app.conf"), []byte("PORT=8080\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(app.conf) error = %v", err)
	}

	treeResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/config/workspace/tree", nil, cookies)
	if treeResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/config/workspace/tree status = %d, want %d; body=%s", treeResponse.Code, http.StatusOK, treeResponse.Body.String())
	}
	var treePayload configworkspace.TreeResponse
	decodeInternalResponse(t, treeResponse, &treePayload)
	if len(treePayload.Items) != 1 || treePayload.Items[0].Name != "nextcloud" {
		t.Fatalf("unexpected config tree payload: %#v", treePayload)
	}

	fileResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/config/workspace/file?path=nextcloud%2Fapp.conf", nil, cookies)
	if fileResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/config/workspace/file status = %d, want %d; body=%s", fileResponse.Code, http.StatusOK, fileResponse.Body.String())
	}
	rawFileBody := append([]byte(nil), fileResponse.Body.Bytes()...)
	var filePayload configworkspace.FileResponse
	decodeInternalResponse(t, fileResponse, &filePayload)
	if filePayload.Content == nil || *filePayload.Content != "PORT=8080\n" || filePayload.Type != configworkspace.EntryTypeTextFile {
		t.Fatalf("unexpected config file payload: %#v", filePayload)
	}
	var rawFilePayload map[string]any
	if err := json.Unmarshal(rawFileBody, &rawFilePayload); err != nil {
		t.Fatalf("json.Unmarshal(raw config file response) error = %v; body=%s", err, string(rawFileBody))
	}
	if value, ok := rawFilePayload["blocked_reason"]; !ok || value != nil {
		t.Fatalf("expected blocked_reason=null in config file response, body=%s", string(rawFileBody))
	}

	saveResponse := performInternalJSONRequest(t, served, http.MethodPut, "/api/config/workspace/file", map[string]any{
		"path":                      "nextcloud/app.conf",
		"content":                   "PORT=9090\n",
		"create_parent_directories": false,
	}, cookies)
	if saveResponse.Code != http.StatusOK {
		t.Fatalf("PUT /api/config/workspace/file status = %d, want %d; body=%s", saveResponse.Code, http.StatusOK, saveResponse.Body.String())
	}
	var savePayload configworkspace.SaveFileResponse
	decodeInternalResponse(t, saveResponse, &savePayload)
	if !savePayload.Saved || savePayload.AuditAction != "save_config_file" {
		t.Fatalf("unexpected save payload: %#v", savePayload)
	}

	updatedContent, err := os.ReadFile(filepath.Join(configRoot, "nextcloud", "app.conf"))
	if err != nil {
		t.Fatalf("ReadFile(updated app.conf) error = %v", err)
	}
	if string(updatedContent) != "PORT=9090\n" {
		t.Fatalf("saved app.conf = %q, want %q", string(updatedContent), "PORT=9090\n")
	}

	auditResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/audit", nil, cookies)
	if auditResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/audit status = %d, want %d; body=%s", auditResponse.Code, http.StatusOK, auditResponse.Body.String())
	}
	var auditPayload struct {
		Items []struct {
			Action  string  `json:"action"`
			StackID *string `json:"stack_id"`
		} `json:"items"`
	}
	decodeInternalResponse(t, auditResponse, &auditPayload)
	if len(auditPayload.Items) == 0 || auditPayload.Items[0].Action != "save_config_file" {
		t.Fatalf("unexpected audit entries after config save: %#v", auditPayload.Items)
	}
	if auditPayload.Items[0].StackID == nil || *auditPayload.Items[0].StackID != "nextcloud" {
		t.Fatalf("expected config save audit stack id, got %#v", auditPayload.Items[0].StackID)
	}

	_ = handler
}

func TestDecodeJSONRejectsOversizedBody(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(`{"content":"`+strings.Repeat("x", int(maxJSONBodyBytes))+`"}`))
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()

	var payload struct {
		Content string `json:"content"`
	}
	err := decodeJSON(recorder, request, &payload)
	if !errors.Is(err, errRequestBodyTooLarge) {
		t.Fatalf("decodeJSON(oversized) error = %v, want %v", err, errRequestBodyTooLarge)
	}

	writeDecodeJSONError(recorder, err)
	if recorder.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized response status = %d, want %d", recorder.Code, http.StatusRequestEntityTooLarge)
	}
	var errorPayload struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	decodeInternalResponse(t, recorder, &errorPayload)
	if errorPayload.Error.Code != "request_too_large" {
		t.Fatalf("oversized error code = %q, want request_too_large", errorPayload.Error.Code)
	}
}

func TestDecodeJSONRejectsAmbiguousEnvelopes(t *testing.T) {
	t.Parallel()

	type nestedPayload struct {
		Value string `json:"value"`
	}
	type testPayload struct {
		Name   string          `json:"name"`
		Nested nestedPayload   `json:"nested"`
		Items  []nestedPayload `json:"items"`
	}

	tests := []struct {
		name         string
		body         string
		contentTypes []string
		wantErr      error
		wantAnyErr   bool
	}{
		{
			name:         "valid JSON with UTF-8 charset",
			body:         `{"name":"demo","nested":{"value":"one"},"items":[{"value":"one"},{"value":"two"}]}` + "\n",
			contentTypes: []string{"application/json; charset=UTF-8"},
		},
		{
			name:         "same field in separate objects",
			body:         `{"name":"demo","nested":{"value":"one"},"items":[{"value":"one"},{"value":"two"}]}`,
			contentTypes: []string{"application/json"},
		},
		{
			name:    "missing content type",
			body:    `{"name":"demo"}`,
			wantErr: errInvalidJSONContentType,
		},
		{
			name:         "wrong content type",
			body:         `{"name":"demo"}`,
			contentTypes: []string{"text/plain"},
			wantErr:      errInvalidJSONContentType,
		},
		{
			name:         "unsupported charset",
			body:         `{"name":"demo"}`,
			contentTypes: []string{"application/json; charset=iso-8859-1"},
			wantErr:      errInvalidJSONContentType,
		},
		{
			name:         "multiple content types",
			body:         `{"name":"demo"}`,
			contentTypes: []string{"application/json", "application/json"},
			wantErr:      errInvalidJSONContentType,
		},
		{
			name:         "trailing JSON value",
			body:         `{"name":"demo"} null`,
			contentTypes: []string{"application/json"},
			wantErr:      errTrailingJSONValue,
		},
		{
			name:         "duplicate root field",
			body:         `{"name":"first","name":"second"}`,
			contentTypes: []string{"application/json"},
			wantErr:      errDuplicateJSONField,
		},
		{
			name:         "escape-equivalent duplicate field",
			body:         `{"name":"first","na\u006de":"second"}`,
			contentTypes: []string{"application/json"},
			wantErr:      errDuplicateJSONField,
		},
		{
			name:         "duplicate nested field",
			body:         `{"nested":{"value":"first","value":"second"}}`,
			contentTypes: []string{"application/json"},
			wantErr:      errDuplicateJSONField,
		},
		{
			name:         "duplicate field inside array",
			body:         `{"items":[{"value":"first","value":"second"}]}`,
			contentTypes: []string{"application/json"},
			wantErr:      errDuplicateJSONField,
		},
		{
			name:         "unknown field remains rejected",
			body:         `{"unknown":true}`,
			contentTypes: []string{"application/json"},
			wantAnyErr:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			request := httptest.NewRequest(http.MethodPost, "/api/test", strings.NewReader(tt.body))
			for _, contentType := range tt.contentTypes {
				request.Header.Add("Content-Type", contentType)
			}
			recorder := httptest.NewRecorder()
			var payload testPayload
			err := decodeJSON(recorder, request, &payload)
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("decodeJSON() error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantAnyErr && err == nil {
				t.Fatal("decodeJSON() error = nil, want an error")
			}
			if tt.wantErr == nil && !tt.wantAnyErr && err != nil {
				t.Fatalf("decodeJSON() error = %v, want nil", err)
			}
		})
	}
}

func TestHandlerLoginRejectsAmbiguousJSONEnvelopes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		body        string
		contentType string
		wantStatus  int
	}{
		{
			name:        "valid UTF-8 JSON",
			body:        `{"password":"test-password"}`,
			contentType: "application/json; charset=UTF-8",
			wantStatus:  http.StatusOK,
		},
		{
			name:        "wrong content type",
			body:        `{"password":"test-password"}`,
			contentType: "text/plain",
			wantStatus:  http.StatusBadRequest,
		},
		{
			name:        "trailing JSON",
			body:        `{"password":"test-password"} {}`,
			contentType: "application/json",
			wantStatus:  http.StatusBadRequest,
		},
		{
			name:        "duplicate password",
			body:        `{"password":"wrong","password":"test-password"}`,
			contentType: "application/json",
			wantStatus:  http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, served, _ := newInternalTestHandler(t)
			request := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(tt.body))
			request.Header.Set("Content-Type", tt.contentType)
			recorder := httptest.NewRecorder()
			served.ServeHTTP(recorder, request)

			if recorder.Code != tt.wantStatus {
				t.Fatalf("POST /api/auth/login status = %d, want %d; body=%s", recorder.Code, tt.wantStatus, recorder.Body.String())
			}
			if tt.wantStatus != http.StatusOK && len(recorder.Result().Cookies()) != 0 {
				t.Fatalf("rejected login set cookies: %#v", recorder.Result().Cookies())
			}
		})
	}
}

func TestHandlerConfigWorkspaceErrors(t *testing.T) {
	t.Parallel()

	_, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	configRoot := filepath.Join(cfg.RootDir, "config")
	if err := os.MkdirAll(filepath.Join(configRoot, "nextcloud"), 0o755); err != nil {
		t.Fatalf("MkdirAll(config nextcloud) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(configRoot, "nextcloud", "blob.bin"), []byte{0x00, 0x01}, 0o644); err != nil {
		t.Fatalf("WriteFile(blob.bin) error = %v", err)
	}

	treeTraversal := performInternalJSONRequest(t, served, http.MethodGet, "/api/config/workspace/tree?path=..%2Fetc", nil, cookies)
	if treeTraversal.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/config/workspace/tree traversal status = %d, want %d; body=%s", treeTraversal.Code, http.StatusBadRequest, treeTraversal.Body.String())
	}
	var treeError struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	decodeInternalResponse(t, treeTraversal, &treeError)
	if treeError.Error.Code != "path_outside_workspace" {
		t.Fatalf("unexpected tree traversal error payload: %#v", treeError)
	}

	fileDirectory := performInternalJSONRequest(t, served, http.MethodGet, "/api/config/workspace/file?path=nextcloud", nil, cookies)
	if fileDirectory.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/config/workspace/file(directory) status = %d, want %d; body=%s", fileDirectory.Code, http.StatusBadRequest, fileDirectory.Body.String())
	}

	saveBinary := performInternalJSONRequest(t, served, http.MethodPut, "/api/config/workspace/file", map[string]any{
		"path":                      "nextcloud/blob.bin",
		"content":                   "text\n",
		"create_parent_directories": false,
	}, cookies)
	if saveBinary.Code != http.StatusConflict {
		t.Fatalf("PUT /api/config/workspace/file(binary) status = %d, want %d; body=%s", saveBinary.Code, http.StatusConflict, saveBinary.Body.String())
	}
	var saveBinaryError struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	decodeInternalResponse(t, saveBinary, &saveBinaryError)
	if saveBinaryError.Error.Code != "binary_not_editable" {
		t.Fatalf("unexpected binary save error payload: %#v", saveBinaryError)
	}
}

func TestHandlerConfigWorkspacePermissionDiagnostics(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("permission diagnostics test requires non-root user")
	}

	_, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	configRoot := filepath.Join(cfg.RootDir, "config")
	protectedPath := filepath.Join(configRoot, "demo", "secret.conf")
	if err := os.MkdirAll(filepath.Join(configRoot, "demo"), 0o755); err != nil {
		t.Fatalf("MkdirAll(config demo) error = %v", err)
	}
	if err := os.WriteFile(protectedPath, []byte("token=secret\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(secret.conf) error = %v", err)
	}
	if err := os.Chmod(protectedPath, 0o000); err != nil {
		t.Fatalf("Chmod(secret.conf) error = %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(protectedPath, 0o644)
	})

	fileResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/config/workspace/file?path=demo%2Fsecret.conf", nil, cookies)
	if fileResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/config/workspace/file(secret.conf) status = %d, want %d; body=%s", fileResponse.Code, http.StatusOK, fileResponse.Body.String())
	}
	var filePayload configworkspace.FileResponse
	decodeInternalResponse(t, fileResponse, &filePayload)
	if filePayload.Readable || filePayload.BlockedReason == nil || *filePayload.BlockedReason != "not_readable" {
		t.Fatalf("unexpected protected config file payload: %#v", filePayload)
	}

	saveResponse := performInternalJSONRequest(t, served, http.MethodPut, "/api/config/workspace/file", map[string]any{
		"path":                      "demo/secret.conf",
		"content":                   "token=updated\n",
		"create_parent_directories": false,
	}, cookies)
	if saveResponse.Code != http.StatusConflict {
		t.Fatalf("PUT /api/config/workspace/file(secret.conf) status = %d, want %d; body=%s", saveResponse.Code, http.StatusConflict, saveResponse.Body.String())
	}
}

func TestHandlerRepairConfigWorkspacePermissions(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	handler.configFiles = &fakeConfigWorkspaceReader{
		repairResponse: configworkspace.RepairPermissionsResponse{
			Repaired:     true,
			Path:         "demo/secret.conf",
			Recursive:    false,
			ChangedItems: 1,
			TargetPermissionsBefore: fsmeta.Permissions{
				Mode:     "0000",
				Readable: false,
				Writable: false,
			},
			TargetPermissionsAfter: fsmeta.Permissions{
				Mode:     "0600",
				Readable: true,
				Writable: true,
			},
			AuditAction: "repair_config_workspace_permissions",
			RepairCapability: workspacerepair.Capability{
				Supported: true,
				Recursive: true,
			},
		},
	}

	cookies := loginInternalTestUser(t, served, "test-password")

	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/config/workspace/repair-permissions", map[string]any{
		"path":      "demo/secret.conf",
		"recursive": false,
	}, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/config/workspace/repair-permissions status = %d, want %d; body=%s", response.Code, http.StatusOK, response.Body.String())
	}
	var payload configworkspace.RepairPermissionsResponse
	decodeInternalResponse(t, response, &payload)
	if !payload.Repaired || payload.Path != "demo/secret.conf" || payload.ChangedItems != 1 {
		t.Fatalf("unexpected repair payload: %#v", payload)
	}

	handler.configFiles = &fakeConfigWorkspaceReader{repairError: workspacerepair.ErrUnsupported}
	notImplemented := performInternalJSONRequest(t, served, http.MethodPost, "/api/config/workspace/repair-permissions", map[string]any{
		"path": "demo/secret.conf",
	}, cookies)
	if notImplemented.Code != http.StatusNotImplemented {
		t.Fatalf("POST /api/config/workspace/repair-permissions(not configured) status = %d, want %d; body=%s", notImplemented.Code, http.StatusNotImplemented, notImplemented.Body.String())
	}
}

func TestHandlerRepairStackWorkspacePermissions(t *testing.T) {
	t.Parallel()

	handler, served, _ := newInternalTestHandler(t)
	handler.stackFiles = &fakeStackWorkspaceReader{
		repairResponse: stackworkspace.RepairPermissionsResponse{
			Repaired:     true,
			StackID:      "demo",
			Path:         "Dockerfile",
			Recursive:    false,
			ChangedItems: 1,
			TargetPermissionsBefore: fsmeta.Permissions{
				Mode:     "0400",
				Readable: true,
				Writable: false,
			},
			TargetPermissionsAfter: fsmeta.Permissions{
				Mode:     "0600",
				Readable: true,
				Writable: true,
			},
			AuditAction: "repair_stack_workspace_permissions",
			RepairCapability: workspacerepair.Capability{
				Supported: true,
				Recursive: true,
			},
		},
	}

	cookies := loginInternalTestUser(t, served, "test-password")

	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/stacks/demo/workspace/repair-permissions", map[string]any{
		"path":      "Dockerfile",
		"recursive": false,
	}, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/stacks/demo/workspace/repair-permissions status = %d, want %d; body=%s", response.Code, http.StatusOK, response.Body.String())
	}
	var payload stackworkspace.RepairPermissionsResponse
	decodeInternalResponse(t, response, &payload)
	if !payload.Repaired || payload.StackID != "demo" || payload.Path != "Dockerfile" {
		t.Fatalf("unexpected stack repair payload: %#v", payload)
	}
}

func TestHandlerGitWorkspaceStatusAndDiff(t *testing.T) {
	t.Parallel()

	_, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	if err := os.MkdirAll(filepath.Join(cfg.RootDir, "config", "demo"), 0o755); err != nil {
		t.Fatalf("MkdirAll(config demo) error = %v", err)
	}
	if err := os.MkdirAll(filepath.Join(cfg.RootDir, "stacks", "demo"), 0o755); err != nil {
		t.Fatalf("MkdirAll(stacks demo) error = %v", err)
	}

	runInternalGit(t, cfg.RootDir, "init", "-b", "main")
	runInternalGit(t, cfg.RootDir, "config", "user.name", "Stacklab Test")
	runInternalGit(t, cfg.RootDir, "config", "user.email", "stacklab@example.com")
	if err := os.WriteFile(filepath.Join(cfg.RootDir, "config", "demo", "app.conf"), []byte("server_name old.local;\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(config demo app.conf) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfg.RootDir, "stacks", "demo", "compose.yaml"), []byte("services:\n  app:\n    image: nginx:alpine\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(stacks demo compose.yaml) error = %v", err)
	}
	runInternalGit(t, cfg.RootDir, "add", ".")
	runInternalGit(t, cfg.RootDir, "commit", "-m", "initial")
	if err := os.WriteFile(filepath.Join(cfg.RootDir, "config", "demo", "app.conf"), []byte("server_name demo.local;\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(updated config demo app.conf) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfg.RootDir, "config", "demo", "new.env"), []byte("FEATURE_FLAG=true\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(config demo new.env) error = %v", err)
	}

	statusResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/git/workspace/status", nil, cookies)
	if statusResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/git/workspace/status status = %d, want %d; body=%s", statusResponse.Code, http.StatusOK, statusResponse.Body.String())
	}
	var statusFields map[string]json.RawMessage
	if err := json.Unmarshal(statusResponse.Body.Bytes(), &statusFields); err != nil {
		t.Fatalf("decode Git workspace status fields: %v", err)
	}
	if clean, ok := statusFields["clean"]; !ok || string(clean) != "false" {
		t.Fatalf("Git workspace status clean field = %s, present = %v; want explicit false", clean, ok)
	}
	var statusPayload gitworkspace.StatusResponse
	decodeInternalResponse(t, statusResponse, &statusPayload)
	if !statusPayload.Available || statusPayload.Branch != "main" || statusPayload.Clean {
		t.Fatalf("unexpected git workspace status payload: %#v", statusPayload)
	}
	if len(statusPayload.Items) != 2 {
		t.Fatalf("unexpected git workspace items: %#v", statusPayload.Items)
	}

	diffResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/git/workspace/diff?path=config%2Fdemo%2Fapp.conf", nil, cookies)
	if diffResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/git/workspace/diff status = %d, want %d; body=%s", diffResponse.Code, http.StatusOK, diffResponse.Body.String())
	}
	var diffPayload gitworkspace.DiffResponse
	decodeInternalResponse(t, diffResponse, &diffPayload)
	if diffPayload.Diff == nil || !strings.Contains(*diffPayload.Diff, "+server_name demo.local;") {
		t.Fatalf("unexpected git diff payload: %#v", diffPayload)
	}
}

func TestHandlerGitWorkspaceUnavailableAndValidation(t *testing.T) {
	t.Parallel()

	_, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	statusResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/git/workspace/status", nil, cookies)
	if statusResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/git/workspace/status(non-repo) status = %d, want %d; body=%s", statusResponse.Code, http.StatusOK, statusResponse.Body.String())
	}
	var statusPayload gitworkspace.StatusResponse
	decodeInternalResponse(t, statusResponse, &statusPayload)
	if statusPayload.Available {
		t.Fatalf("expected git workspace to be unavailable, got %#v", statusPayload)
	}

	diffUnavailable := performInternalJSONRequest(t, served, http.MethodGet, "/api/git/workspace/diff?path=config%2Fdemo%2Fapp.conf", nil, cookies)
	if diffUnavailable.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /api/git/workspace/diff(non-repo) status = %d, want %d; body=%s", diffUnavailable.Code, http.StatusServiceUnavailable, diffUnavailable.Body.String())
	}

	diffTraversal := performInternalJSONRequest(t, served, http.MethodGet, "/api/git/workspace/diff?path=..%2Fetc%2Fpasswd", nil, cookies)
	if diffTraversal.Code != http.StatusBadRequest {
		t.Fatalf("GET /api/git/workspace/diff(traversal) status = %d, want %d; body=%s", diffTraversal.Code, http.StatusBadRequest, diffTraversal.Body.String())
	}
}

func TestHandlerGitWorkspacePermissionDiagnostics(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("permission diagnostics test requires non-root user")
	}

	_, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	if err := os.MkdirAll(filepath.Join(cfg.RootDir, "config", "demo"), 0o755); err != nil {
		t.Fatalf("MkdirAll(config demo) error = %v", err)
	}
	runInternalGit(t, cfg.RootDir, "init", "-b", "main")
	runInternalGit(t, cfg.RootDir, "config", "user.name", "Stacklab Test")
	runInternalGit(t, cfg.RootDir, "config", "user.email", "stacklab@example.com")
	protectedPath := filepath.Join(cfg.RootDir, "config", "demo", "secret.conf")
	if err := os.WriteFile(protectedPath, []byte("token=old\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(secret.conf) error = %v", err)
	}
	runInternalGit(t, cfg.RootDir, "add", ".")
	runInternalGit(t, cfg.RootDir, "commit", "-m", "initial")
	if err := os.WriteFile(protectedPath, []byte("token=new\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(updated secret.conf) error = %v", err)
	}
	if err := os.Chmod(protectedPath, 0o000); err != nil {
		t.Fatalf("Chmod(secret.conf) error = %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(protectedPath, 0o644)
	})

	statusResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/git/workspace/status", nil, cookies)
	if statusResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/git/workspace/status(protected) status = %d, want %d; body=%s", statusResponse.Code, http.StatusOK, statusResponse.Body.String())
	}
	var statusPayload gitworkspace.StatusResponse
	decodeInternalResponse(t, statusResponse, &statusPayload)
	if len(statusPayload.Items) != 1 || statusPayload.Items[0].BlockedReason == nil || *statusPayload.Items[0].BlockedReason != "not_readable" {
		t.Fatalf("unexpected protected git status payload: %#v", statusPayload)
	}

	diffResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/git/workspace/diff?path=config%2Fdemo%2Fsecret.conf", nil, cookies)
	if diffResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/git/workspace/diff(protected) status = %d, want %d; body=%s", diffResponse.Code, http.StatusOK, diffResponse.Body.String())
	}
	var diffPayload gitworkspace.DiffResponse
	decodeInternalResponse(t, diffResponse, &diffPayload)
	if diffPayload.DiffAvailable || diffPayload.BlockedReason == nil || *diffPayload.BlockedReason != "not_readable" {
		t.Fatalf("unexpected protected git diff payload: %#v", diffPayload)
	}

	commitResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/git/workspace/commit", map[string]any{
		"message": "Update protected config",
		"paths":   []string{"config/demo/secret.conf"},
	}, cookies)
	if commitResponse.Code != http.StatusConflict {
		t.Fatalf("POST /api/git/workspace/commit(protected) status = %d, want %d; body=%s", commitResponse.Code, http.StatusConflict, commitResponse.Body.String())
	}
}

func TestHandlerGitWorkspaceCommitAndPush(t *testing.T) {
	t.Parallel()

	_, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	if err := os.MkdirAll(filepath.Join(cfg.RootDir, "config", "demo"), 0o755); err != nil {
		t.Fatalf("MkdirAll(config demo) error = %v", err)
	}

	runInternalGit(t, cfg.RootDir, "init", "-b", "main")
	runInternalGit(t, cfg.RootDir, "config", "user.name", "Stacklab Test")
	runInternalGit(t, cfg.RootDir, "config", "user.email", "stacklab@example.com")
	if err := os.WriteFile(filepath.Join(cfg.RootDir, "config", "demo", "app.conf"), []byte("server_name old.local;\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(config demo app.conf) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfg.RootDir, "config", "demo", "other.env"), []byte("FEATURE_FLAG=false\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(config demo other.env) error = %v", err)
	}
	runInternalGit(t, cfg.RootDir, "add", ".")
	runInternalGit(t, cfg.RootDir, "commit", "-m", "initial")

	remoteDir := filepath.Join(t.TempDir(), "origin.git")
	cmd := exec.CommandContext(context.Background(), "git", "init", "--bare", remoteDir)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git init --bare failed: %v\n%s", err, string(output))
	}
	runInternalGit(t, cfg.RootDir, "remote", "add", "origin", remoteDir)
	runInternalGit(t, cfg.RootDir, "push", "-u", "origin", "main")

	if err := os.WriteFile(filepath.Join(cfg.RootDir, "config", "demo", "app.conf"), []byte("server_name changed.local;\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(updated config demo app.conf) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfg.RootDir, "config", "demo", "other.env"), []byte("FEATURE_FLAG=true\n"), 0o644); err != nil {
		t.Fatalf("WriteFile(updated config demo other.env) error = %v", err)
	}

	commitResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/git/workspace/commit", map[string]any{
		"message": "Update app config",
		"paths":   []string{"config/demo/app.conf"},
	}, cookies)
	if commitResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/git/workspace/commit status = %d, want %d; body=%s", commitResponse.Code, http.StatusOK, commitResponse.Body.String())
	}
	var commitPayload gitworkspace.CommitResponse
	decodeInternalResponse(t, commitResponse, &commitPayload)
	if !commitPayload.Committed || commitPayload.Commit == "" || commitPayload.RemainingChanges != 1 {
		t.Fatalf("unexpected git commit payload: %#v", commitPayload)
	}

	statusResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/git/workspace/status", nil, cookies)
	if statusResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/git/workspace/status(after commit) status = %d, want %d; body=%s", statusResponse.Code, http.StatusOK, statusResponse.Body.String())
	}
	var statusPayload gitworkspace.StatusResponse
	decodeInternalResponse(t, statusResponse, &statusPayload)
	if statusPayload.AheadCount != 1 || len(statusPayload.Items) != 1 || statusPayload.Items[0].Path != "config/demo/other.env" {
		t.Fatalf("unexpected git workspace status after commit: %#v", statusPayload)
	}

	pushResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/git/workspace/push", nil, cookies)
	if pushResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/git/workspace/push status = %d, want %d; body=%s", pushResponse.Code, http.StatusOK, pushResponse.Body.String())
	}
	var pushPayload gitworkspace.PushResponse
	decodeInternalResponse(t, pushResponse, &pushPayload)
	if !pushPayload.Pushed || pushPayload.Remote != "origin" || pushPayload.UpstreamName != "origin/main" || pushPayload.AheadCount != 0 {
		t.Fatalf("unexpected git push payload: %#v", pushPayload)
	}

	auditResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/audit", nil, cookies)
	if auditResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/audit(after git commit/push) status = %d, want %d; body=%s", auditResponse.Code, http.StatusOK, auditResponse.Body.String())
	}
	var auditPayload store.AuditListResult
	decodeInternalResponse(t, auditResponse, &auditPayload)
	foundCommit := false
	foundPush := false
	for _, item := range auditPayload.Items {
		if item.Action == "git_commit" {
			foundCommit = true
		}
		if item.Action == "git_push" {
			foundPush = true
		}
	}
	if !foundCommit || !foundPush {
		t.Fatalf("expected git audit actions, got %#v", auditPayload.Items)
	}
}

func TestHandlerMaintenanceUpdateStacksWorkflow(t *testing.T) {
	stacks.ResetComposeCLICacheForTests()
	t.Cleanup(stacks.ResetComposeCLICacheForTests)

	shimDir := t.TempDir()
	logPath := filepath.Join(shimDir, "docker.log")
	writeInternalDockerShim(t, filepath.Join(shimDir, "docker"))
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STACKLAB_MAINTENANCE_LOG", logPath)

	_, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	stackRoot := filepath.Join(cfg.RootDir, "stacks", "demo")
	if err := os.MkdirAll(stackRoot, 0o755); err != nil {
		t.Fatalf("MkdirAll(stacks demo) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(stackRoot, "compose.yaml"), []byte(strings.Join([]string{
		"services:",
		"  app:",
		"    image: demo:latest",
		"    build: .",
		"",
	}, "\n")), 0o644); err != nil {
		t.Fatalf("WriteFile(compose.yaml) error = %v", err)
	}

	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/maintenance/update-stacks", map[string]any{
		"target": map[string]any{
			"mode":      "selected",
			"stack_ids": []string{"demo"},
		},
		"options": map[string]any{
			"pull_images":    true,
			"build_images":   true,
			"remove_orphans": true,
			"prune_after": map[string]any{
				"enabled":         true,
				"include_volumes": true,
			},
		},
	}, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/maintenance/update-stacks status = %d, want %d; body=%s", response.Code, http.StatusOK, response.Body.String())
	}

	var payload struct {
		Job struct {
			ID       string  `json:"id"`
			StackID  *string `json:"stack_id"`
			Action   string  `json:"action"`
			State    string  `json:"state"`
			Workflow *struct {
				Steps []struct {
					Action        string `json:"action"`
					State         string `json:"state"`
					TargetStackID string `json:"target_stack_id"`
				} `json:"steps"`
			} `json:"workflow"`
		} `json:"job"`
	}
	decodeInternalResponse(t, response, &payload)
	if payload.Job.Action != "update_stacks" || payload.Job.State != "running" || payload.Job.ID == "" {
		t.Fatalf("unexpected maintenance job payload: %#v", payload.Job)
	}
	waitForInternalJobStateWithin(t, served, cookies, payload.Job.ID, "succeeded", 15*time.Second)

	jobResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/jobs/"+payload.Job.ID, nil, cookies)
	if jobResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs/%s status = %d, want %d; body=%s", payload.Job.ID, jobResponse.Code, http.StatusOK, jobResponse.Body.String())
	}
	decodeInternalResponse(t, jobResponse, &payload)
	if payload.Job.Action != "update_stacks" || payload.Job.State != "succeeded" {
		t.Fatalf("unexpected finished maintenance job payload: %#v", payload.Job)
	}
	if payload.Job.StackID != nil {
		t.Fatalf("expected maintenance job stack_id to be null, got %#v", payload.Job.StackID)
	}
	wantActions := []string{"verify_before", "pull", "build", "up", "verify_after", "prune"}
	if payload.Job.Workflow == nil || len(payload.Job.Workflow.Steps) != len(wantActions) {
		t.Fatalf("unexpected maintenance workflow: %#v", payload.Job.Workflow)
	}
	for i, step := range payload.Job.Workflow.Steps {
		wantTarget := "demo"
		if wantActions[i] == "prune" {
			wantTarget = ""
		}
		if step.Action != wantActions[i] || step.TargetStackID != wantTarget || step.State != "succeeded" {
			t.Fatalf("unexpected maintenance step %d: %+v", i, step)
		}
	}

	auditEntry := waitForInternalAuditAction(t, served, cookies, "update_stacks")
	if auditEntry.StackID != nil {
		t.Fatalf("expected maintenance audit stack_id to be null, got %#v", auditEntry.StackID)
	}

	recorded, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("ReadFile(docker log) error = %v", err)
	}
	recordedText := string(recorded)
	for _, expected := range []string{
		"compose pull",
		"compose build",
		"compose up -d --remove-orphans",
		"docker system prune -af",
		"docker volume rm external_media",
	} {
		if !strings.Contains(recordedText, expected) {
			t.Fatalf("expected docker log to contain %q, got %q", expected, recordedText)
		}
	}
	if strings.Contains(recordedText, "--volumes") {
		t.Fatalf("docker log used unsafe --volumes prune: %q", recordedText)
	}
}

func TestHandlerMaintenanceUpdateDoesNotExposeInternalStartError(t *testing.T) {
	t.Parallel()

	_, served, _ := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/maintenance/update-stacks", map[string]any{
		"target": map[string]any{
			"mode": "unsupported",
		},
	}, cookies)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/maintenance/update-stacks status = %d, want %d; body=%s", response.Code, http.StatusBadRequest, response.Body.String())
	}

	var payload struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	decodeInternalResponse(t, response, &payload)
	if payload.Error.Code != "validation_failed" || payload.Error.Message != "Failed to start maintenance update." {
		t.Fatalf("unexpected error payload: %#v", payload)
	}
	if strings.Contains(response.Body.String(), "target.mode") {
		t.Fatalf("response leaked internal error: %s", response.Body.String())
	}
}

func TestHandlerMaintenanceUpdatePreservesInactiveSelectedStacks(t *testing.T) {
	shimDir := t.TempDir()
	writeInternalDockerShim(t, filepath.Join(shimDir, "docker"))
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	_, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")
	stackRoot := filepath.Join(cfg.RootDir, "stacks", "demo")
	if err := os.MkdirAll(stackRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stackRoot, "compose.yaml"), []byte("services:\n  app:\n    image: demo-app:latest\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/maintenance/update-stacks", map[string]any{
		"target": map[string]any{"mode": "selected", "stack_ids": []string{"demo"}},
		"options": map[string]any{
			"pull_images":       false,
			"build_images":      false,
			"preserve_inactive": true,
		},
	}, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("start update status = %d: %s", response.Code, response.Body.String())
	}
	var payload struct {
		Job store.Job `json:"job"`
	}
	decodeInternalResponse(t, response, &payload)
	if payload.Job.Workflow == nil || len(payload.Job.Workflow.Steps) != 1 || payload.Job.Workflow.Steps[0].Action != "preserve_inactive" {
		t.Fatalf("inactive stack was scheduled for deployment: %+v", payload.Job.Workflow)
	}
	waitForInternalJobState(t, served, cookies, payload.Job.ID, "succeeded")
}

func TestHandlerMaintenanceUpdateWithServiceExclusionsDefaultsRemoveOrphansOff(t *testing.T) {
	stacks.ResetComposeCLICacheForTests()
	t.Cleanup(stacks.ResetComposeCLICacheForTests)

	shimDir := t.TempDir()
	logPath := filepath.Join(shimDir, "docker.log")
	writeInternalDockerShim(t, filepath.Join(shimDir, "docker"))
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STACKLAB_MAINTENANCE_LOG", logPath)

	_, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	stackRoot := filepath.Join(cfg.RootDir, "stacks", "demo")
	if err := os.MkdirAll(stackRoot, 0o755); err != nil {
		t.Fatalf("MkdirAll(stacks demo) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(stackRoot, "compose.yaml"), []byte(strings.Join([]string{
		"services:",
		"  app:",
		"    image: demo-app:latest",
		"  db:",
		"    image: postgres:17-alpine",
		"",
	}, "\n")), 0o644); err != nil {
		t.Fatalf("WriteFile(compose.yaml) error = %v", err)
	}

	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/maintenance/update-stacks", map[string]any{
		"target": map[string]any{
			"mode":              "selected",
			"stack_ids":         []string{"demo"},
			"excluded_services": map[string][]string{"demo": {"db"}},
		},
		"options": map[string]any{
			"pull_images":  false,
			"build_images": false,
		},
	}, cookies)
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/maintenance/update-stacks status = %d, want %d; body=%s", response.Code, http.StatusOK, response.Body.String())
	}

	var payload struct {
		Job struct {
			ID       string `json:"id"`
			State    string `json:"state"`
			Workflow *struct {
				Steps []struct {
					Action             string   `json:"action"`
					TargetStackID      string   `json:"target_stack_id"`
					TargetServiceNames []string `json:"target_service_names"`
				} `json:"steps"`
			} `json:"workflow"`
		} `json:"job"`
	}
	decodeInternalResponse(t, response, &payload)
	if payload.Job.State != "running" || payload.Job.ID == "" {
		t.Fatalf("unexpected maintenance job payload: %#v", payload.Job)
	}
	waitForInternalJobStateWithin(t, served, cookies, payload.Job.ID, "succeeded", 15*time.Second)

	jobResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/jobs/"+payload.Job.ID, nil, cookies)
	if jobResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs/%s status = %d, want %d; body=%s", payload.Job.ID, jobResponse.Code, http.StatusOK, jobResponse.Body.String())
	}
	decodeInternalResponse(t, jobResponse, &payload)
	if payload.Job.State != "succeeded" {
		t.Fatalf("unexpected finished maintenance job payload: %#v", payload.Job)
	}
	wantActions := []string{"verify_before", "up", "verify_after"}
	if payload.Job.Workflow == nil || len(payload.Job.Workflow.Steps) != len(wantActions) {
		t.Fatalf("unexpected maintenance workflow: %#v", payload.Job.Workflow)
	}
	for i, step := range payload.Job.Workflow.Steps {
		if step.Action != wantActions[i] || step.TargetStackID != "demo" || !reflect.DeepEqual(step.TargetServiceNames, []string{"app"}) {
			t.Fatalf("unexpected maintenance step %d: %+v", i, step)
		}
	}

	recorded, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("ReadFile(docker log) error = %v", err)
	}
	recordedText := string(recorded)
	if !strings.Contains(recordedText, "compose up -d --no-deps app") {
		t.Fatalf("expected docker log to contain targeted up, got %q", recordedText)
	}
	if strings.Contains(recordedText, "--remove-orphans") {
		t.Fatalf("expected docker log not to contain --remove-orphans, got %q", recordedText)
	}
}

func TestHandlerMaintenanceInventoryAndPrune(t *testing.T) {
	stacks.ResetComposeCLICacheForTests()
	t.Cleanup(stacks.ResetComposeCLICacheForTests)

	shimDir := t.TempDir()
	logPath := filepath.Join(shimDir, "docker.log")
	writeInternalDockerShim(t, filepath.Join(shimDir, "docker"))
	t.Setenv("PATH", shimDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STACKLAB_MAINTENANCE_LOG", logPath)

	_, served, cfg := newInternalTestHandler(t)
	cookies := loginInternalTestUser(t, served, "test-password")

	stackRoot := filepath.Join(cfg.RootDir, "stacks", "demo")
	if err := os.MkdirAll(stackRoot, 0o755); err != nil {
		t.Fatalf("MkdirAll(stacks demo) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(stackRoot, "compose.yaml"), []byte(strings.Join([]string{
		"services:",
		"  app:",
		"    image: ghcr.io/example/app:latest",
		"",
	}, "\n")), 0o644); err != nil {
		t.Fatalf("WriteFile(compose.yaml) error = %v", err)
	}

	imagesResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/maintenance/images?usage=all&origin=all", nil, cookies)
	if imagesResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/maintenance/images status = %d, want %d; body=%s", imagesResponse.Code, http.StatusOK, imagesResponse.Body.String())
	}
	var imagesPayload maintenance.ImagesResponse
	decodeInternalResponse(t, imagesResponse, &imagesPayload)
	if len(imagesPayload.Items) != 2 {
		t.Fatalf("unexpected maintenance images payload: %#v", imagesPayload)
	}
	if imagesPayload.Items[0].ID != "sha256:unused" && imagesPayload.Items[1].ID != "sha256:unused" {
		t.Fatalf("expected unused image in payload: %#v", imagesPayload.Items)
	}

	networksResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/maintenance/networks?usage=all&origin=all", nil, cookies)
	if networksResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/maintenance/networks status = %d, want %d; body=%s", networksResponse.Code, http.StatusOK, networksResponse.Body.String())
	}
	var networksPayload maintenance.NetworksResponse
	decodeInternalResponse(t, networksResponse, &networksPayload)
	if len(networksPayload.Items) != 3 {
		t.Fatalf("unexpected maintenance networks payload: %#v", networksPayload)
	}
	if networksPayload.Items[0].Name != "demo_default" && networksPayload.Items[1].Name != "demo_default" {
		t.Fatalf("expected demo_default network in payload: %#v", networksPayload.Items)
	}

	createNetworkResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/maintenance/networks", map[string]any{
		"name": "homelab_proxy",
	}, cookies)
	if createNetworkResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/maintenance/networks status = %d, want %d; body=%s", createNetworkResponse.Code, http.StatusOK, createNetworkResponse.Body.String())
	}
	var createNetworkPayload maintenance.CreateNetworkResponse
	decodeInternalResponse(t, createNetworkResponse, &createNetworkPayload)
	if !createNetworkPayload.Created || createNetworkPayload.Name != "homelab_proxy" {
		t.Fatalf("unexpected create network payload: %#v", createNetworkPayload)
	}

	deleteNetworkResponse := performInternalJSONRequest(t, served, http.MethodDelete, "/api/maintenance/networks/external_unused", nil, cookies)
	if deleteNetworkResponse.Code != http.StatusOK {
		t.Fatalf("DELETE /api/maintenance/networks/external_unused status = %d, want %d; body=%s", deleteNetworkResponse.Code, http.StatusOK, deleteNetworkResponse.Body.String())
	}
	var deleteNetworkPayload maintenance.DeleteNetworkResponse
	decodeInternalResponse(t, deleteNetworkResponse, &deleteNetworkPayload)
	if !deleteNetworkPayload.Deleted || deleteNetworkPayload.Name != "external_unused" {
		t.Fatalf("unexpected delete network payload: %#v", deleteNetworkPayload)
	}

	volumesResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/maintenance/volumes?usage=all&origin=all", nil, cookies)
	if volumesResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/maintenance/volumes status = %d, want %d; body=%s", volumesResponse.Code, http.StatusOK, volumesResponse.Body.String())
	}
	var volumesPayload maintenance.VolumesResponse
	decodeInternalResponse(t, volumesResponse, &volumesPayload)
	if len(volumesPayload.Items) != 2 {
		t.Fatalf("unexpected maintenance volumes payload: %#v", volumesPayload)
	}
	if volumesPayload.Items[0].Name != "demo_data" && volumesPayload.Items[1].Name != "demo_data" {
		t.Fatalf("expected demo_data volume in payload: %#v", volumesPayload.Items)
	}

	createVolumeResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/maintenance/volumes", map[string]any{
		"name": "media_cache",
	}, cookies)
	if createVolumeResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/maintenance/volumes status = %d, want %d; body=%s", createVolumeResponse.Code, http.StatusOK, createVolumeResponse.Body.String())
	}
	var createVolumePayload maintenance.CreateVolumeResponse
	decodeInternalResponse(t, createVolumeResponse, &createVolumePayload)
	if !createVolumePayload.Created || createVolumePayload.Name != "media_cache" {
		t.Fatalf("unexpected create volume payload: %#v", createVolumePayload)
	}

	deleteVolumeResponse := performInternalJSONRequest(t, served, http.MethodDelete, "/api/maintenance/volumes/external_media", nil, cookies)
	if deleteVolumeResponse.Code != http.StatusOK {
		t.Fatalf("DELETE /api/maintenance/volumes/external_media status = %d, want %d; body=%s", deleteVolumeResponse.Code, http.StatusOK, deleteVolumeResponse.Body.String())
	}
	var deleteVolumePayload maintenance.DeleteVolumeResponse
	decodeInternalResponse(t, deleteVolumeResponse, &deleteVolumePayload)
	if !deleteVolumePayload.Deleted || deleteVolumePayload.Name != "external_media" {
		t.Fatalf("unexpected delete volume payload: %#v", deleteVolumePayload)
	}

	previewResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/maintenance/prune-preview?images=true&build_cache=true&stopped_containers=true&volumes=false", nil, cookies)
	if previewResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/maintenance/prune-preview status = %d, want %d; body=%s", previewResponse.Code, http.StatusOK, previewResponse.Body.String())
	}
	var previewPayload maintenance.PrunePreviewResponse
	decodeInternalResponse(t, previewResponse, &previewPayload)
	if previewPayload.Preview.Images.Count != 1 || previewPayload.Preview.BuildCache.Count != 3 {
		t.Fatalf("unexpected prune preview payload: %#v", previewPayload.Preview)
	}

	pruneResponse := performInternalJSONRequest(t, served, http.MethodPost, "/api/maintenance/prune", map[string]any{
		"scope": map[string]any{
			"images":             true,
			"build_cache":        true,
			"stopped_containers": true,
			"volumes":            false,
		},
	}, cookies)
	if pruneResponse.Code != http.StatusOK {
		t.Fatalf("POST /api/maintenance/prune status = %d, want %d; body=%s", pruneResponse.Code, http.StatusOK, pruneResponse.Body.String())
	}
	var prunePayload struct {
		Job struct {
			ID       string  `json:"id"`
			StackID  *string `json:"stack_id"`
			Action   string  `json:"action"`
			State    string  `json:"state"`
			Workflow *struct {
				Steps []struct {
					Action string `json:"action"`
					State  string `json:"state"`
				} `json:"steps"`
			} `json:"workflow"`
		} `json:"job"`
	}
	decodeInternalResponse(t, pruneResponse, &prunePayload)
	if prunePayload.Job.Action != "prune" || prunePayload.Job.State != "running" || prunePayload.Job.StackID != nil || prunePayload.Job.ID == "" {
		t.Fatalf("unexpected prune job payload: %#v", prunePayload.Job)
	}
	waitForInternalJobState(t, served, cookies, prunePayload.Job.ID, "succeeded")

	pruneJobResponse := performInternalJSONRequest(t, served, http.MethodGet, "/api/jobs/"+prunePayload.Job.ID, nil, cookies)
	if pruneJobResponse.Code != http.StatusOK {
		t.Fatalf("GET /api/jobs/%s status = %d, want %d; body=%s", prunePayload.Job.ID, pruneJobResponse.Code, http.StatusOK, pruneJobResponse.Body.String())
	}
	decodeInternalResponse(t, pruneJobResponse, &prunePayload)
	if prunePayload.Job.Action != "prune" || prunePayload.Job.State != "succeeded" || prunePayload.Job.StackID != nil {
		t.Fatalf("unexpected finished prune job payload: %#v", prunePayload.Job)
	}
	if prunePayload.Job.Workflow == nil || len(prunePayload.Job.Workflow.Steps) != 3 {
		t.Fatalf("unexpected prune workflow payload: %#v", prunePayload.Job.Workflow)
	}
	if prunePayload.Job.Workflow.Steps[0].Action != "prune_images" || prunePayload.Job.Workflow.Steps[1].Action != "prune_build_cache" || prunePayload.Job.Workflow.Steps[2].Action != "prune_stopped_containers" {
		t.Fatalf("unexpected prune steps: %#v", prunePayload.Job.Workflow.Steps)
	}

	auditEntry := waitForInternalAuditAction(t, served, cookies, "prune")
	if auditEntry.StackID != nil {
		t.Fatalf("expected prune audit stack_id to be null, got %#v", auditEntry.StackID)
	}

	recorded, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("ReadFile(docker log) error = %v", err)
	}
	recordedText := string(recorded)
	for _, expected := range []string{
		"docker image prune -af",
		"docker builder prune -af",
		"docker container prune -f",
	} {
		if !strings.Contains(recordedText, expected) {
			t.Fatalf("expected docker log to contain %q, got %q", expected, recordedText)
		}
	}
}

func newInternalTestHandler(t *testing.T) (*Handler, http.Handler, config.Config) {
	t.Helper()

	tempDir := t.TempDir()
	cfg := config.Config{
		RootDir:                 filepath.Join(tempDir, "root"),
		DataDir:                 filepath.Join(tempDir, "var"),
		DatabasePath:            filepath.Join(tempDir, "var", "stacklab.db"),
		FrontendDistDir:         filepath.Join(tempDir, "frontend"),
		BootstrapPassword:       "test-password",
		SystemdUnitName:         "stacklab",
		DockerSystemdUnitName:   "docker.service",
		DockerDaemonConfigPath:  filepath.Join(tempDir, "docker", "daemon.json"),
		SessionCookieName:       "stacklab_session",
		SessionIdleTimeout:      30 * time.Minute,
		SessionAbsoluteLifetime: 24 * time.Hour,
	}
	if err := os.MkdirAll(cfg.FrontendDistDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(frontend dist) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfg.FrontendDistDir, "index.html"), []byte("<!doctype html><title>Stacklab</title>"), 0o644); err != nil {
		t.Fatalf("WriteFile(frontend index) error = %v", err)
	}

	testStore, err := store.Open(cfg.DatabasePath)
	if err != nil {
		t.Fatalf("store.Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := testStore.Close(); err != nil {
			t.Fatalf("Store.Close() error = %v", err)
		}
	})

	authService := auth.NewService(cfg, testStore)
	if err := authService.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap() error = %v", err)
	}
	auditService := audit.NewService(testStore)
	jobService := jobs.NewService(testStore)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	notificationService := notifications.NewService(testStore, logger)
	stackReader := stacks.NewServiceReader(cfg, logger)
	maintenanceService := maintenance.NewService()
	maintenanceRunner := maintenancejobs.NewService(logger, jobService, auditService, stackReader, maintenanceService)
	schedulerService := scheduler.NewService(testStore, auditService, maintenanceRunner, stackReader, logger)
	workspaceRepairer := workspacerepair.NewService(cfg)
	jobService.SetTerminalHook(notificationService.DispatchJobAsync)
	workers := lifecycle.New(context.Background())

	handler := &Handler{
		appCtx:  workers.Context(),
		workers: workers,
		cfg:     cfg,
		logger:  logger,
		mux:     http.NewServeMux(),
		auth:    authService,
		audit:   auditService,
		jobs:    jobService,
		terminals: terminal.NewService(logger, terminal.Config{
			MaxSessionsPerOwner: 5,
			IdleTimeout:         30 * time.Minute,
			DetachGracePeriod:   time.Minute,
		}, func(event terminal.LifecycleEvent) {}),
		stackReader:     stackReader,
		removalRepair:   workspaceRepairer,
		imageUpdates:    imageupdates.NewService(logger, testStore),
		hostInfo:        hostinfo.NewService(cfg, time.Unix(1_712_598_000, 0).UTC()),
		dockerAdmin:     dockeradmin.NewService(cfg),
		dockerRegistry:  dockerregistryauth.NewService(cfg),
		configFiles:     configworkspace.NewServiceWithRepairer(cfg, workspaceRepairer),
		stackFiles:      stackworkspace.NewServiceWithRepairer(cfg, workspaceRepairer),
		gitStatus:       gitworkspace.NewService(cfg),
		maintenance:     maintenanceService,
		maintenanceJobs: maintenanceRunner,
		notifications:   notificationService,
		schedules:       schedulerService,
		wsConnections:   map[*wsConnection]struct{}{},
	}
	handler.registerRoutes()
	served := handler.withLogging(handler.mux)
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		workers.Stop()
		if err := handler.Shutdown(shutdownCtx); err != nil {
			t.Errorf("Handler.Shutdown() error = %v", err)
		}
		if err := authService.Shutdown(shutdownCtx); err != nil {
			t.Errorf("Auth.Shutdown() error = %v", err)
		}
		handler.terminals.Shutdown("test_shutdown")
		if err := workers.Wait(shutdownCtx); err != nil {
			t.Errorf("Workers.Wait() error = %v", err)
		}
	})

	return handler, served, cfg
}

func pointerTo[T any](value T) *T {
	return &value
}

func assertInternalRunningJob(t *testing.T, response *httptest.ResponseRecorder, wantAction string) string {
	t.Helper()

	var payload struct {
		Job struct {
			ID     string `json:"id"`
			Action string `json:"action"`
			State  string `json:"state"`
		} `json:"job"`
	}
	decodeInternalResponse(t, response, &payload)
	if payload.Job.Action != wantAction || payload.Job.State != "running" || payload.Job.ID == "" {
		t.Fatalf("unexpected job payload: %#v", payload.Job)
	}
	return payload.Job.ID
}

func waitForInternalJobState(t *testing.T, served http.Handler, cookies []*http.Cookie, jobID, want string) {
	t.Helper()
	waitForInternalJobStateWithin(t, served, cookies, jobID, want, 5*time.Second)
}

func waitForInternalJobStateWithin(t *testing.T, served http.Handler, cookies []*http.Cookie, jobID, want string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastState string
	for time.Now().Before(deadline) {
		response := performInternalJSONRequest(t, served, http.MethodGet, "/api/jobs/"+jobID, nil, cookies)
		if response.Code == http.StatusOK {
			var payload struct {
				Job struct {
					State string `json:"state"`
				} `json:"job"`
			}
			decodeInternalResponse(t, response, &payload)
			lastState = payload.Job.State
			if payload.Job.State == want {
				return
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	t.Fatalf("job %q did not reach state %q before deadline; last_state=%q", jobID, want, lastState)
}

func waitForInternalAuditAction(t *testing.T, served http.Handler, cookies []*http.Cookie, action string) store.AuditEntry {
	t.Helper()

	deadline := time.Now().Add(5 * time.Second)
	var lastItems []store.AuditEntry
	for time.Now().Before(deadline) {
		response := performInternalJSONRequest(t, served, http.MethodGet, "/api/audit", nil, cookies)
		if response.Code == http.StatusOK {
			var payload store.AuditListResult
			decodeInternalResponse(t, response, &payload)
			lastItems = payload.Items
			for _, item := range payload.Items {
				if item.Action == action {
					return item
				}
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	t.Fatalf("audit action %q did not appear before deadline; last_items=%#v", action, lastItems)
	return store.AuditEntry{}
}

func runInternalGit(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := exec.CommandContext(context.Background(), "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(cmd.Environ(), "GIT_PAGER=cat", "TERM=dumb")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s failed: %v\n%s", strings.Join(args, " "), err, string(output))
	}
}

func writeInternalDockerShim(t *testing.T, path string) {
	t.Helper()

	script := `#!/bin/sh
set -eu

log_file="${STACKLAB_MAINTENANCE_LOG:-}"

append_log() {
  if [ -n "$log_file" ]; then
    printf '%s\n' "$1" >> "$log_file"
  fi
}

if [ "$1" = "ps" ]; then
  shift
  case "$*" in
    *label=com.docker.compose.project=demo*)
      if [ -f "$log_file" ] && grep -q '^compose up ' "$log_file"; then
        echo "container-used app False"
      fi
      exit 0
      ;;
    *"--filter"*)
      exit 0
      ;;
    "-aq")
      echo "container-used"
      exit 0
      ;;
    *)
      exit 0
      ;;
  esac
fi

if [ "$1" = "inspect" ]; then
  echo '[{"Id":"container-used","State":{"Status":"running","Health":{"Status":"healthy"}},"Image":"sha256:used","Config":{"Image":"ghcr.io/example/app:latest","Labels":{"com.docker.compose.project":"demo","com.docker.compose.service":"app"}},"Mounts":[{"Name":"demo_data","Type":"volume"}],"NetworkSettings":{"Networks":{"demo_default":{},"external_shared":{}}}}]'
  exit 0
fi

if [ "$1" = "version" ]; then
  echo "28.5.1"
  exit 0
fi

if [ "$1" = "system" ] && [ "$2" = "prune" ]; then
  shift 2
  append_log "docker system prune $*"
  echo "Deleted Objects:"
  exit 0
fi

if [ "$1" = "system" ] && [ "$2" = "df" ]; then
  echo '{"Active":"1","Reclaimable":"123MB (100%)","Size":"123MB","TotalCount":"2","Type":"Images"}'
  echo '{"Active":"1","Reclaimable":"0B (0%)","Size":"81.9kB","TotalCount":"1","Type":"Containers"}'
  echo '{"Active":"0","Reclaimable":"0B","Size":"0B","TotalCount":"0","Type":"Local Volumes"}'
  echo '{"Active":"0","Reclaimable":"5MB","Size":"5MB","TotalCount":"3","Type":"Build Cache"}'
  exit 0
fi

if [ "$1" = "image" ] && [ "$2" = "ls" ]; then
  echo '{"ID":"sha256:used","Repository":"ghcr.io/example/app","Tag":"latest"}'
  echo '{"ID":"sha256:unused","Repository":"ghcr.io/example/old","Tag":"1.0.0"}'
  exit 0
fi

if [ "$1" = "image" ] && [ "$2" = "inspect" ]; then
  echo '[{"Id":"sha256:used","Created":"2026-04-04T12:11:00Z","Size":1000},{"Id":"sha256:unused","Created":"2026-04-03T12:11:00Z","Size":2000}]'
  exit 0
fi

if [ "$1" = "image" ] && [ "$2" = "prune" ]; then
  shift 2
  append_log "docker image prune $*"
  echo "Deleted Images:"
  exit 0
fi

if [ "$1" = "network" ] && [ "$2" = "ls" ]; then
  echo '{"ID":"network-demo","Name":"demo_default","Driver":"bridge","Scope":"local"}'
  echo '{"ID":"network-ext","Name":"external_shared","Driver":"bridge","Scope":"local"}'
  echo '{"ID":"network-unused","Name":"external_unused","Driver":"bridge","Scope":"local"}'
  exit 0
fi

if [ "$1" = "network" ] && [ "$2" = "inspect" ]; then
  echo '[{"Id":"network-demo","Name":"demo_default","Driver":"bridge","Scope":"local","Internal":false,"Attachable":false,"Ingress":false,"Labels":{"com.docker.compose.project":"demo"}},{"Id":"network-ext","Name":"external_shared","Driver":"bridge","Scope":"local","Internal":false,"Attachable":false,"Ingress":false,"Labels":{}},{"Id":"network-unused","Name":"external_unused","Driver":"bridge","Scope":"local","Internal":false,"Attachable":false,"Ingress":false,"Labels":{}}]'
  exit 0
fi

if [ "$1" = "network" ] && [ "$2" = "create" ]; then
  append_log "docker network create $3"
  echo "$3"
  exit 0
fi

if [ "$1" = "network" ] && [ "$2" = "rm" ]; then
  append_log "docker network rm $3"
  echo "$3"
  exit 0
fi

if [ "$1" = "volume" ] && [ "$2" = "ls" ]; then
  echo '{"Name":"demo_data","Driver":"local"}'
  echo '{"Name":"external_media","Driver":"local"}'
  exit 0
fi

if [ "$1" = "volume" ] && [ "$2" = "inspect" ]; then
  echo '[{"Name":"demo_data","Driver":"local","Mountpoint":"/var/lib/docker/volumes/demo_data/_data","Scope":"local","Labels":{"com.docker.compose.project":"demo"},"Options":{}},{"Name":"external_media","Driver":"local","Mountpoint":"/var/lib/docker/volumes/external_media/_data","Scope":"local","Labels":{},"Options":{"type":"nfs"}}]'
  exit 0
fi

if [ "$1" = "volume" ] && [ "$2" = "create" ]; then
  append_log "docker volume create $3"
  echo "$3"
  exit 0
fi

if [ "$1" = "volume" ] && [ "$2" = "rm" ]; then
  append_log "docker volume rm $3"
  echo "$3"
  exit 0
fi

if [ "$1" = "builder" ] && [ "$2" = "prune" ]; then
  shift 2
  append_log "docker builder prune $*"
  echo "Deleted build cache"
  exit 0
fi

if [ "$1" = "container" ] && [ "$2" = "prune" ]; then
  shift 2
  append_log "docker container prune $*"
  echo "Deleted Containers:"
  exit 0
fi

if [ "$1" = "volume" ] && [ "$2" = "prune" ]; then
  shift 2
  append_log "docker volume prune $*"
  echo "Deleted Volumes:"
  exit 0
fi

if [ "$1" = "compose" ]; then
  shift
  if [ "$1" = "version" ]; then
    echo "2.39.2"
    exit 0
  fi

  sub=""
  args=""
  compose_file=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      -f)
        compose_file="$2"
        shift 2
        ;;
      --project-directory|--env-file|--profile)
        shift 2
        ;;
      config)
        cat "$compose_file"
        exit 0
        ;;
      pull|build|up|down|restart|stop)
        sub="$1"
        shift
        args="$*"
        break
        ;;
      *)
        shift
        ;;
    esac
  done

  append_log "compose $sub $args"
  case "$sub" in
    pull)
      echo "Pulled images"
      ;;
    build)
      echo "Built images"
      ;;
    up)
      echo "Started services"
      ;;
    *)
      echo "OK"
      ;;
  esac
  exit 0
fi

echo "unsupported docker invocation: $*" >&2
exit 1
`

	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("WriteFile(docker shim) error = %v", err)
	}
}

func loginInternalTestUser(t *testing.T, served http.Handler, password string) []*http.Cookie {
	t.Helper()

	response := performInternalJSONRequest(t, served, http.MethodPost, "/api/auth/login", map[string]any{
		"password": password,
	}, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("POST /api/auth/login status = %d, want %d", response.Code, http.StatusOK)
	}

	return response.Result().Cookies()
}

func performInternalJSONRequest(t *testing.T, served http.Handler, method, path string, body any, cookies []*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()

	var requestBody io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("json.Marshal() error = %v", err)
		}
		requestBody = bytes.NewReader(payload)
	}

	request := httptest.NewRequest(method, "http://stacklab.test"+path, requestBody)
	request.Header.Set("Origin", "http://stacklab.test")
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}

	recorder := httptest.NewRecorder()
	served.ServeHTTP(recorder, request)
	return recorder
}

func decodeInternalResponse(t *testing.T, recorder *httptest.ResponseRecorder, destination any) {
	t.Helper()

	if err := json.NewDecoder(recorder.Body).Decode(destination); err != nil {
		t.Fatalf("json.Decode() error = %v; body = %s", err, recorder.Body.String())
	}
}
