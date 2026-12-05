import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { createMemoryRouter, Navigate, RouterProvider } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  SettingsAboutPage,
  SettingsAutomationPage,
  SettingsNotificationsPage,
  SettingsPage,
  SettingsSecurityPage,
  SettingsUpdatesPage,
} from "./settings-page";
import { useAuth } from "@/hooks/use-auth";
import type { NotificationSettingsResponse } from "@/lib/api-types";

const mockGetMeta = vi.fn();
const mockChangePassword = vi.fn();
const mockGetNotificationSettings = vi.fn();
const mockUpdateNotificationSettings = vi.fn();
const mockSendNotificationTest = vi.fn();
const mockGetNotificationDeliveries = vi.fn();
const mockRetryNotificationDelivery = vi.fn();
const mockGetNotificationPushCapabilities = vi.fn();
const mockGetNotificationPushDevices = vi.fn();
const mockRotateNotificationMonitoringToken = vi.fn();
const mockGetMaintenanceSchedules = vi.fn();
const mockUpdateMaintenanceSchedules = vi.fn();
const mockGetHostSettings = vi.fn();
const mockUpdateHostSettings = vi.fn();
const mockGetStacks = vi.fn();
const mockGetStack = vi.fn();
const mockGetStacklabUpdateOverview = vi.fn();
const mockApplyStacklabUpdate = vi.fn();
const mockOpenJob = vi.fn();
const mockRequireReauthentication = vi.fn();

vi.mock('./settings/update-protection-defaults', () => ({ UpdateProtectionDefaultsSection: () => <h2>Default stack recovery</h2> }));

vi.mock("@/hooks/use-auth", () => ({
  useAuth: vi.fn(),
}));

const mockUseAuth = vi.mocked(useAuth);

vi.mock("@/lib/api-client", () => ({
  getMeta: () => mockGetMeta(),
  changePassword: (...args: unknown[]) => mockChangePassword(...args),
  getNotificationSettings: () => mockGetNotificationSettings(),
  updateNotificationSettings: (...args: unknown[]) =>
    mockUpdateNotificationSettings(...args),
  sendNotificationTest: (...args: unknown[]) =>
    mockSendNotificationTest(...args),
  getNotificationDeliveries: (...args: unknown[]) => mockGetNotificationDeliveries(...args),
  retryNotificationDelivery: (...args: unknown[]) => mockRetryNotificationDelivery(...args),
  getNotificationPushCapabilities: () => mockGetNotificationPushCapabilities(),
  getNotificationPushDevices: () => mockGetNotificationPushDevices(),
  rotateNotificationMonitoringToken: () => mockRotateNotificationMonitoringToken(),
  getMaintenanceSchedules: () => mockGetMaintenanceSchedules(),
  updateMaintenanceSchedules: (...args: unknown[]) =>
    mockUpdateMaintenanceSchedules(...args),
  getHostSettings: () => mockGetHostSettings(),
  updateHostSettings: (...args: unknown[]) => mockUpdateHostSettings(...args),
  getStacks: (...args: unknown[]) => mockGetStacks(...args),
  getStack: (...args: unknown[]) => mockGetStack(...args),
  getStacklabUpdateOverview: () => mockGetStacklabUpdateOverview(),
  applyStacklabUpdate: (...args: unknown[]) => mockApplyStacklabUpdate(...args),
}));

vi.mock("@/hooks/use-job-drawer", () => ({
  useJobDrawer: () => ({ openJob: mockOpenJob, closeJob: vi.fn(), jobId: null }),
}));

type SettingsSection = "security" | "notifications" | "automation" | "updates" | "about";

function renderSettings(section: SettingsSection | null = "security") {
  return renderSettingsPath(section ? `/settings/${section}` : "/settings");
}

function renderSettingsPath(path: string) {
  const router = createMemoryRouter([
    {
      path: "/settings",
      element: <SettingsPage />,
      children: [
        { index: true, element: <Navigate to="security" replace /> },
        { path: "security", element: <SettingsSecurityPage /> },
        { path: "notifications", element: <SettingsNotificationsPage /> },
        { path: "automation", element: <SettingsAutomationPage /> },
        { path: "updates", element: <SettingsUpdatesPage /> },
        { path: "about", element: <SettingsAboutPage /> },
      ],
    },
    { path: "/outside", element: <h1>Outside settings</h1> },
    { path: "*", element: <h1>Page not found</h1> },
  ], { initialEntries: [path] });
  return { router, ...render(<RouterProvider router={router} />) };
}

describe("SettingsPage", () => {
  beforeEach(() => {
    vi.useRealTimers();
    mockGetMeta.mockReset();
    mockChangePassword.mockReset();
    mockGetNotificationSettings.mockReset();
    mockUpdateNotificationSettings.mockReset();
    mockSendNotificationTest.mockReset();
    mockGetNotificationDeliveries.mockReset().mockResolvedValue({ items: [], stats: { pending: 0, failed: 0, accepted: 0 } });
    mockRetryNotificationDelivery.mockReset().mockResolvedValue({ queued: true });
    mockGetNotificationPushCapabilities.mockReset().mockResolvedValue({ supported: true, enabled: false, public_key: '', reason: 'configure_web_push_subject' });
    mockGetNotificationPushDevices.mockReset().mockResolvedValue({ items: [] });
    mockRotateNotificationMonitoringToken.mockReset().mockResolvedValue({ token: 'test-ingest-token' });
    mockGetMaintenanceSchedules.mockReset();
    mockGetStacks.mockReset();
    mockGetHostSettings.mockReset();
    mockUpdateHostSettings.mockReset();
    mockGetStacklabUpdateOverview.mockReset();
    mockApplyStacklabUpdate.mockReset();
    mockGetStack.mockReset();
    mockOpenJob.mockReset();
    mockRequireReauthentication.mockReset();
    mockUseAuth.mockReturnValue({
      status: "authenticated",
      session: null,
      login: vi.fn(),
      logout: vi.fn(),
      requireReauthentication: mockRequireReauthentication,
    });

    mockGetMeta.mockResolvedValue({
      app: { name: "Stacklab", version: "0.1.0-dev" },
      environment: { stack_root: "/opt/stacklab", platform: "linux/amd64" },
      docker: { engine_version: "29.3.1", compose_version: "5.1.1" },
      features: { host_shell: false },
    });
    mockGetNotificationSettings.mockResolvedValue({
      enabled: false,
      configured: false,
      webhook_url: "",
      channels: {
        webhook: { enabled: false, configured: false, url: "" },
        telegram: { enabled: false, configured: false, bot_token_configured: false, chat_id: "" },
      },
      events: {
        job_failed: true,
        job_succeeded_with_warnings: true,
        maintenance_succeeded: false,
        post_update_recovery_failed: false,
        stacklab_service_error: false,
        runtime_health_degraded: false,
        runtime_log_error_burst: false,
      },
    } satisfies NotificationSettingsResponse);
    mockGetMaintenanceSchedules.mockResolvedValue({
      timezone: 'host_local',
      update: { enabled: false, frequency: 'weekly', time: '03:30', weekdays: ['sat'], target: { mode: 'all' }, options: { pull_images: true, build_images: true, remove_orphans: true, prune_after: false, include_volumes: false }, status: {} },
      prune: { enabled: false, frequency: 'weekly', time: '04:30', weekdays: ['sun'], scope: { images: true, build_cache: true, stopped_containers: true, volumes: false }, status: {} },
    });
    mockUpdateMaintenanceSchedules.mockReset();
    mockGetHostSettings.mockResolvedValue({
      public_ip_lookup_enabled: false,
    });
    mockUpdateHostSettings.mockResolvedValue({
      public_ip_lookup_enabled: true,
    });
    mockGetStacks.mockResolvedValue({
      items: [
        {
          id: 'demo',
          name: 'demo',
          display_state: 'running',
          runtime_state: 'running',
          config_state: 'in_sync',
          activity_state: 'idle',
          health_summary: { healthy_container_count: 1, unhealthy_container_count: 0, unknown_health_container_count: 0 },
          service_count: { defined: 1, running: 1 },
          last_action: null,
        },
      ],
      summary: {
        stack_count: 1,
        running_count: 1,
        stopped_count: 0,
        error_count: 0,
        container_count: { running: 1, total: 1 },
      },
    });
    mockGetStack.mockResolvedValue({
      stack: {
        id: 'demo',
        name: 'demo',
        display_state: 'running',
        runtime_state: 'running',
        config_state: 'in_sync',
        activity_state: 'idle',
        health_summary: { healthy_container_count: 1, unhealthy_container_count: 0, unknown_health_container_count: 0 },
        capabilities: { can_edit_definition: true, can_view_logs: true, can_view_stats: true, can_open_terminal: true },
        available_actions: ['up'],
        services: [{ name: 'app', mode: 'image', healthcheck_present: true }],
        containers: [],
      },
    });
    mockGetStacklabUpdateOverview.mockResolvedValue({
      current_version: "2026.04.0",
      install_mode: "apt",
      package: {
        supported: true,
        name: "stacklab",
        installed_version: "2026.04.0",
        candidate_version: "2026.04.0",
        configured_channel: "stable",
        update_available: false,
      },
      write_capability: {
        supported: true,
      },
    });
  });

  afterEach(() => {
    if (vi.isFakeTimers()) {
      vi.clearAllTimers();
    }
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("redirects the settings index to the security section", async () => {
    const { router } = renderSettings(null);

    await waitFor(() => expect(router.state.location.pathname).toBe("/settings/security"));
    expect(screen.getByRole("link", { name: "Security" })).toHaveAttribute("aria-current", "page");
    expect(screen.getByText("Change password")).toBeInTheDocument();
  });

  it.each([
    ["security", "Security"],
    ["notifications", "Notifications"],
    ["automation", "Automation"],
    ["updates", "Updates"],
    ["about", "About"],
  ] as const)("renders only the %s section and marks its navigation link active", async (section, activeLabel) => {
    renderSettings(section);

    const navigation = screen.getByRole("navigation", { name: "Settings sections" });
    const links = within(navigation).getAllByRole("link");
    const activeLink = within(navigation).getByRole("link", { name: activeLabel });
    expect(links).toHaveLength(5);
    expect(activeLink).toHaveAttribute("aria-current", "page");
    for (const link of links.filter((candidate) => candidate !== activeLink)) {
      expect(link).not.toHaveAttribute("aria-current");
    }

    if (section === "security") {
      expect(screen.getByText("Change password")).toBeInTheDocument();
      expect(await screen.findByLabelText("Enable public IP lookup")).toBeInTheDocument();
    } else if (section === "notifications") {
      expect(await screen.findByLabelText("Enable notifications")).toBeInTheDocument();
    } else if (section === "automation") {
      expect(await screen.findByLabelText("Scheduled stack update")).toBeInTheDocument();
    } else if (section === "updates") {
      expect(await screen.findByText("Stacklab is already up to date.")).toBeInTheDocument();
    } else {
      expect(await screen.findByText("Stacklab 0.1.0-dev")).toBeInTheDocument();
    }

    const expectedCalls = {
      meta: section === "about" ? 1 : 0,
      notifications: section === "notifications" ? 1 : 0,
      schedules: section === "automation" ? 1 : 0,
      stacks: section === "automation" ? 1 : 0,
      host: section === "security" ? 1 : 0,
      updates: section === "updates" ? 1 : 0,
    };
    expect(mockGetMeta).toHaveBeenCalledTimes(expectedCalls.meta);
    expect(mockGetNotificationSettings).toHaveBeenCalledTimes(expectedCalls.notifications);
    expect(mockGetMaintenanceSchedules).toHaveBeenCalledTimes(expectedCalls.schedules);
    expect(mockGetStacks).toHaveBeenCalledTimes(expectedCalls.stacks);
    expect(mockGetHostSettings).toHaveBeenCalledTimes(expectedCalls.host);
    expect(mockGetStacklabUpdateOverview).toHaveBeenCalledTimes(expectedCalls.updates);
    expect(mockGetStack).not.toHaveBeenCalled();
  });

  it("falls back to the not-found route for an unknown settings child", async () => {
    const { router } = renderSettingsPath("/settings/unknown");

    expect(await screen.findByRole("heading", { name: "Page not found" })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/settings/unknown");
    expect(screen.queryByRole("navigation", { name: "Settings sections" })).not.toBeInTheDocument();
  });

  it("requires a fresh login after changing the password", async () => {
    mockChangePassword.mockResolvedValue({ updated: true, reauthentication_required: true });
    renderSettings();

    const passwordCard = screen.getByText("Change password").closest("section") ?? document.body;
    fireEvent.change(within(passwordCard).getByLabelText("Current password"), { target: { value: "secret" } });
    fireEvent.change(within(passwordCard).getByLabelText("New password"), { target: { value: "new-test-password" } });
    fireEvent.change(within(passwordCard).getByLabelText("Confirm new password"), { target: { value: "new-test-password" } });
    fireEvent.click(within(passwordCard).getByRole("button", { name: "Update password" }));

    await waitFor(() => expect(mockRequireReauthentication).toHaveBeenCalledWith("password_changed"));
  });

  it("rejects a new password outside the supported length", () => {
    renderSettings();

    const passwordCard = screen.getByText("Change password").closest("section") ?? document.body;
    fireEvent.change(within(passwordCard).getByLabelText("Current password"), { target: { value: "test-password" } });
    for (const invalidPassword of ["too-short", "x".repeat(257)]) {
      fireEvent.change(within(passwordCard).getByLabelText("New password"), { target: { value: invalidPassword } });
      fireEvent.change(within(passwordCard).getByLabelText("Confirm new password"), { target: { value: invalidPassword } });
      fireEvent.click(within(passwordCard).getByRole("button", { name: "Update password" }));
      expect(within(passwordCard).getByText("Password must contain between 12 and 256 characters")).toBeInTheDocument();
    }
    expect(mockChangePassword).not.toHaveBeenCalled();
  });

  it("renders notifications section with loaded settings", async () => {
    renderSettings("notifications");

    expect(await screen.findByLabelText("Enable notifications")).toBeChecked();
    expect(screen.getByRole("heading", { level: 2, name: "Notifications" })).toBeInTheDocument();
    expect(screen.getByLabelText("Webhook URL")).toHaveAttribute("type", "url");
    expect(screen.getByLabelText("Bot token")).toHaveAttribute("type", "password");
    expect(screen.getByLabelText("Chat ID")).toHaveAttribute("type", "text");
    expect(screen.getByRole("button", { name: "Show bot token" })).toHaveAttribute("aria-controls", "notification-telegram-bot-token");
    for (const button of screen.getAllByRole("button")) {
      expect(button).toHaveAttribute("type", "button");
    }
    expect(screen.getByText("Failed jobs")).toBeInTheDocument();
    expect(screen.getByText("Succeeded with warnings")).toBeInTheDocument();
  });

  it("protects a notification draft from accidental navigation", async () => {
    const { router } = renderSettings("notifications");

    await screen.findByRole("heading", { level: 2, name: "Notifications" });
    fireEvent.click(screen.getByLabelText("Enable notifications"));

    fireEvent.click(screen.getByRole("link", { name: "Notifications" }));
    expect(router.state.location.pathname).toBe("/settings/notifications");
    expect(screen.queryByRole("dialog", { name: "Discard unsaved settings?" })).not.toBeInTheDocument();

    fireEvent.click(screen.getByRole("link", { name: "Automation" }));

    expect(router.state.location.pathname).toBe("/settings/notifications");
    expect(screen.getByRole("dialog", { name: "Discard unsaved settings?" })).toBeInTheDocument();

    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(router.state.location.pathname).toBe("/settings/notifications");

    fireEvent.click(screen.getByRole("link", { name: "Automation" }));
    fireEvent.click(screen.getByRole("button", { name: "Discard changes" }));

    await waitFor(() => expect(router.state.location.pathname).toBe("/settings/automation"));
    expect(screen.getByText("Maintenance schedules")).toBeInTheDocument();
  });

  it("blocks notification edits when loading settings fails", async () => {
    mockGetNotificationSettings.mockRejectedValue(new Error("notification load failed"));

    renderSettings("notifications");

    expect(await screen.findByText("notification load failed")).toBeInTheDocument();
    expect(screen.queryByLabelText("Enable notifications")).not.toBeInTheDocument();
    expect(screen.queryByLabelText("Webhook URL")).not.toBeInTheDocument();
    expect(mockUpdateNotificationSettings).not.toHaveBeenCalled();
  });

  it("retries only the active notification settings endpoint", async () => {
    mockGetNotificationSettings.mockRejectedValueOnce(new Error("notification load failed"));

    renderSettings("notifications");

    expect(await screen.findByText("notification load failed")).toBeInTheDocument();
    expect(mockGetNotificationSettings).toHaveBeenCalledTimes(1);
    expect(mockGetMeta).not.toHaveBeenCalled();
    expect(mockGetMaintenanceSchedules).not.toHaveBeenCalled();
    expect(mockGetStacks).not.toHaveBeenCalled();
    expect(mockGetHostSettings).not.toHaveBeenCalled();
    expect(mockGetStacklabUpdateOverview).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole("button", { name: "Retry" }));

    expect(await screen.findByLabelText("Enable notifications")).toBeInTheDocument();
    expect(mockGetNotificationSettings).toHaveBeenCalledTimes(2);
    expect(mockGetMeta).not.toHaveBeenCalled();
    expect(mockGetMaintenanceSchedules).not.toHaveBeenCalled();
    expect(mockGetStacks).not.toHaveBeenCalled();
    expect(mockGetHostSettings).not.toHaveBeenCalled();
    expect(mockGetStacklabUpdateOverview).not.toHaveBeenCalled();
  });

  it("saves notification settings", async () => {
    mockUpdateNotificationSettings.mockResolvedValue({
      enabled: true,
      configured: true,
      webhook_url: "https://hooks.example.test/stacklab",
      channels: {
        webhook: { enabled: true, configured: true, url: "https://hooks.example.test/stacklab" },
        telegram: { enabled: false, configured: false, bot_token_configured: false, chat_id: "" },
      },
      events: {
        job_failed: true,
        job_succeeded_with_warnings: true,
        maintenance_succeeded: true,
        post_update_recovery_failed: false,
        stacklab_service_error: true,
        runtime_health_degraded: true,
        runtime_log_error_burst: true,
      },
    } satisfies NotificationSettingsResponse);

    renderSettings("notifications");
    await screen.findByRole("heading", { level: 2, name: "Notifications" });

    fireEvent.click(screen.getByLabelText("Webhook"));
    fireEvent.change(
      screen.getByLabelText("Webhook URL"),
      {
        target: { value: "https://hooks.example.test/stacklab" },
      },
    );
    fireEvent.click(screen.getByText("Maintenance succeeded"));
    fireEvent.click(screen.getByText("A stack becomes unhealthy or enters a restart loop"));
    fireEvent.click(screen.getByText("A stack starts logging repeated errors"));
    fireEvent.click(screen.getByText("Stacklab itself starts logging errors"));
    fireEvent.click(screen.getByText("Save"));

    await waitFor(() => {
      expect(mockUpdateNotificationSettings).toHaveBeenCalledWith(
        expect.objectContaining({
          enabled: true,
          webhook_url: "https://hooks.example.test/stacklab",
          events: expect.objectContaining({
            job_failed: true,
            job_succeeded_with_warnings: true,
            maintenance_succeeded: true,
            stacklab_service_error: true,
            runtime_health_degraded: true,
            runtime_log_error_burst: true,
          }),
        }),
      );
    });

    expect(await screen.findByText("Saved")).toBeInTheDocument();
  });

  it("sends webhook test notification with current draft values", async () => {
    mockGetNotificationSettings.mockResolvedValue({
      enabled: true,
      configured: true,
      webhook_url: "https://hooks.example.test/saved",
      channels: {
        webhook: { enabled: true, configured: true, url: "https://hooks.example.test/saved" },
        telegram: { enabled: false, configured: false, bot_token_configured: false, chat_id: "" },
      },
      events: {
        job_failed: true,
        job_succeeded_with_warnings: true,
        maintenance_succeeded: false,
        post_update_recovery_failed: false,
        stacklab_service_error: true,
        runtime_health_degraded: true,
        runtime_log_error_burst: true,
      },
    } satisfies NotificationSettingsResponse);
    mockSendNotificationTest.mockResolvedValue({ sent: true, channel: 'webhook' });

    renderSettings("notifications");
    await screen.findByRole("heading", { level: 2, name: "Notifications" });

    fireEvent.click(screen.getByLabelText("Enable notifications"));
    fireEvent.change(
      screen.getByLabelText("Webhook URL"),
      {
        target: { value: "https://hooks.example.test/draft" },
      },
    );
    // Click the first "Send test" (webhook card)
    const sendTestButtons = screen.getAllByText("Send test");
    fireEvent.click(sendTestButtons[0]);

    await waitFor(() => {
      expect(mockSendNotificationTest).toHaveBeenCalledWith(
        expect.objectContaining({
          channel: 'webhook',
          webhook_url: "https://hooks.example.test/draft",
          events: expect.objectContaining({
            stacklab_service_error: true,
            runtime_health_degraded: true,
            runtime_log_error_burst: true,
          }),
        }),
      );
    });
  });

  it("keeps a configured Telegram token when its input stays empty", async () => {
    mockGetNotificationSettings.mockResolvedValue({
      enabled: true,
      configured: true,
      webhook_url: "",
      channels: {
        webhook: { enabled: false, configured: false, url: "" },
        telegram: {
          enabled: true,
          configured: true,
          bot_token_configured: true,
          chat_id: "-1001234567890",
        },
      },
      events: {
        job_failed: true,
        job_succeeded_with_warnings: true,
        maintenance_succeeded: false,
        post_update_recovery_failed: false,
        stacklab_service_error: false,
        runtime_health_degraded: false,
        runtime_log_error_burst: false,
      },
    } satisfies NotificationSettingsResponse);
    mockUpdateNotificationSettings.mockResolvedValue({
      enabled: true,
      configured: true,
      webhook_url: "",
      channels: {
        webhook: { enabled: false, configured: false, url: "" },
        telegram: { enabled: true, configured: true, bot_token_configured: true, chat_id: "-1001234567890" },
      },
      events: {
        job_failed: true,
        job_succeeded_with_warnings: true,
        maintenance_succeeded: true,
        post_update_recovery_failed: false,
        stacklab_service_error: false,
        runtime_health_degraded: false,
        runtime_log_error_burst: false,
      },
    } satisfies NotificationSettingsResponse);

    renderSettings("notifications");

    expect(await screen.findByText("(configured)")).toBeInTheDocument();
    expect(screen.getByLabelText(/Bot token/)).toHaveValue("");
    fireEvent.click(screen.getByText("Maintenance succeeded"));
    fireEvent.click(screen.getByRole("button", { name: "Save" }));

    await waitFor(() => {
      expect(mockUpdateNotificationSettings).toHaveBeenCalledWith(
        expect.objectContaining({
          channels: expect.objectContaining({
            telegram: {
              enabled: true,
              bot_token: "",
              chat_id: "-1001234567890",
            },
          }),
        }),
      );
    });
  });

  it("tests ntfy draft values without saving or enabling delivery", async () => {
    mockSendNotificationTest.mockResolvedValue({ sent: true, channel: 'ntfy' });
    renderSettings("notifications");
    await screen.findByLabelText("ntfy topic");
    fireEvent.change(screen.getByLabelText("ntfy server URL"), { target: { value: 'https://ntfy.example.test' } });
    fireEvent.change(screen.getByLabelText("ntfy topic"), { target: { value: 'homelab' } });
    fireEvent.change(screen.getByLabelText(/ntfy access token/), { target: { value: 'tk_private' } });
    fireEvent.click(within(screen.getByRole('region', { name: 'ntfy channel' })).getByRole('button', { name: 'Send test' }));
    await screen.findByText('Test accepted by provider. Check your device.');
    expect(mockSendNotificationTest).toHaveBeenCalledWith(expect.objectContaining({ channel: 'ntfy', channels: expect.objectContaining({ ntfy: { enabled: false, server_url: 'https://ntfy.example.test', topic: 'homelab', access_token: 'tk_private' } }) }));
    expect(mockUpdateNotificationSettings).not.toHaveBeenCalled();
    expect(mockSendNotificationTest.mock.calls[0][0]).not.toHaveProperty('policy');
    expect(mockSendNotificationTest.mock.calls[0][0]).not.toHaveProperty('monitoring');
    expect(Object.keys(mockSendNotificationTest.mock.calls[0][0].channels)).toEqual(['ntfy']);
  });

  it("keeps backup protection independent of failed jobs and persists privacy routing", async () => {
    const settings = await mockGetNotificationSettings();
    mockUpdateNotificationSettings.mockResolvedValue(settings);
    renderSettings("notifications");
    await screen.findByLabelText("Failed jobs");
    fireEvent.click(screen.getByLabelText("Failed jobs"));
    fireEvent.click(screen.getByLabelText("Deliver to enrolled PWA devices"));
    fireEvent.click(screen.getByText('Delivery rules and privacy'));
    fireEvent.change(screen.getByLabelText('Lock-screen details'), { target: { value: 'minimal' } });
    fireEvent.change(screen.getByLabelText('Excluded stack IDs, separated by commas'), { target: { value: 'sandbox, test-stack' } });
    fireEvent.click(screen.getByLabelText('Choose channels by category'));
    fireEvent.click(screen.getByLabelText('Backups via Webhook'));
    fireEvent.click(screen.getByLabelText('Quiet hours'));
    fireEvent.change(screen.getByLabelText('Quiet hours timezone'), { target: { value: 'Europe/Warsaw' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await screen.findByText('Saved');
    const saved = mockUpdateNotificationSettings.mock.calls[0][0];
    expect(saved.events).toEqual(expect.objectContaining({ job_failed: false, backup_protection: true }));
    expect(saved.channels.web_push).toEqual({ enabled: true });
    expect(saved.policy).toEqual(expect.objectContaining({ privacy: 'minimal', excluded_stack_ids: ['sandbox', 'test-stack'], quiet_hours: expect.objectContaining({ enabled: true, timezone: 'Europe/Warsaw' }) }));
    expect(saved.policy.routes.find((route: { category: string }) => route.category === 'backups').channels).toEqual(['telegram', 'ntfy', 'web_push']);
  });

  it("clears a configured ntfy token explicitly and clears secret inputs after saving", async () => {
    const baseline = await mockGetNotificationSettings();
    const settings = { ...baseline, channels: { ...baseline.channels, ntfy: { enabled: true, configured: true, server_url: 'https://ntfy.example.test', topic: 'homelab', access_token_configured: true } } };
    mockGetNotificationSettings.mockResolvedValue(settings);
    mockUpdateNotificationSettings.mockResolvedValue({ ...settings, channels: { ...settings.channels, ntfy: { ...settings.channels.ntfy, access_token_configured: false } } });
    renderSettings("notifications");
    await screen.findByLabelText('Remove saved ntfy token');
    expect(screen.getByLabelText(/ntfy access token/)).toHaveValue('');
    fireEvent.click(screen.getByLabelText('Remove saved ntfy token'));
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await screen.findByText('Saved');
    expect(mockUpdateNotificationSettings.mock.calls[0][0].channels.ntfy).toEqual(expect.objectContaining({ access_token: '', clear_access_token: true }));
    expect(screen.getByLabelText(/ntfy access token/)).toHaveValue('');
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
  });

  it("shows delivery outcomes and retries only a failed target", async () => {
    const common = { event_id: 'event_1', event: 'job_failed', category: 'jobs', severity: 'error', summary: 'Update failed', channel: 'ntfy', target_id: 'ntfy', attempts: 2, occurred_at: '2026-12-05T10:00:00Z', created_at: '2026-12-05T10:00:00Z' };
    mockGetNotificationDeliveries.mockResolvedValue({ items: [{ ...common, id: 'delivery_failed', state: 'failed', job_id: 'job_update' }, { ...common, id: 'delivery_accepted', state: 'accepted', channel: 'telegram' }], stats: { pending: 0, failed: 1, accepted: 1 } });
    renderSettings("notifications");
    const retry = await screen.findByRole('button', { name: 'Retry delivery' });
    expect(screen.getAllByRole('button', { name: 'Retry delivery' })).toHaveLength(1);
    fireEvent.click(retry);
    await screen.findByText('Delivery queued under the current notification rules.');
    expect(mockRetryNotificationDelivery).toHaveBeenCalledWith('delivery_failed');
    fireEvent.click(screen.getByRole('button', { name: 'Open job' }));
    expect(mockOpenJob).toHaveBeenCalledWith('job_update');
  });

  it("keeps a generated monitoring credential out of saved settings and hides it on request", async () => {
    renderSettings("notifications");
    await screen.findByLabelText('Failed jobs');
    fireEvent.click(screen.getByText('Monitoring integration'));
    fireEvent.click(screen.getByRole('button', { name: 'Generate monitoring token' }));
    const token = await screen.findByLabelText('New monitoring token — copy now');
    expect(token).toHaveAttribute('type', 'password');
    expect(token).toHaveValue('test-ingest-token');
    expect(mockUpdateNotificationSettings).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Hide token' }));
    expect(screen.queryByDisplayValue('test-ingest-token')).not.toBeInTheDocument();
  });

  it("opens a notification job deep link without exposing a privileged action", async () => {
    renderSettingsPath('/settings/notifications?job_id=job_update');
    await waitFor(() => expect(mockOpenJob).toHaveBeenCalledWith('job_update'));
  });

  it("exposes maintenance toggle state and job actions to assistive technology", async () => {
    mockGetMaintenanceSchedules.mockResolvedValue({
      timezone: 'host_local',
      update: {
        enabled: false,
        frequency: 'weekly',
        time: '03:30',
        weekdays: ['sat'],
        target: { mode: 'all' },
        options: { pull_images: true, build_images: true, remove_orphans: true, prune_after: false, include_volumes: false },
        status: { last_result: 'succeeded', last_job_id: 'update-job' },
      },
      prune: {
        enabled: false,
        frequency: 'weekly',
        time: '04:30',
        weekdays: ['sun'],
        scope: { images: true, build_cache: true, stopped_containers: true, volumes: false },
        status: { last_result: 'failed', last_job_id: 'cleanup-job' },
      },
    });

    renderSettings("automation");

    const updateFrequency = await screen.findByRole("group", { name: "Stack update frequency" });
    const updateWeekdays = screen.getByRole("group", { name: "Stack update weekdays" });
    expect(screen.getByLabelText("Stack update time")).toHaveAttribute("type", "time");
    expect(screen.getByRole("group", { name: "Cleanup frequency" })).toBeInTheDocument();
    expect(screen.getByRole("group", { name: "Cleanup weekdays" })).toBeInTheDocument();
    expect(screen.getByLabelText("Cleanup time")).toHaveAttribute("type", "time");

    const updateDaily = within(updateFrequency).getByRole("button", { name: "Daily" });
    const updateWeekly = within(updateFrequency).getByRole("button", { name: "Weekly" });
    const updateSaturday = within(updateWeekdays).getByRole("button", { name: "Sat" });
    expect(updateDaily).toHaveAttribute("type", "button");
    expect(updateDaily).toHaveAttribute("aria-pressed", "false");
    expect(updateWeekly).toHaveAttribute("aria-pressed", "true");
    expect(updateSaturday).toHaveAttribute("type", "button");
    expect(updateSaturday).toHaveAttribute("aria-pressed", "true");

    fireEvent.click(updateDaily);
    expect(updateDaily).toHaveAttribute("aria-pressed", "true");
    expect(updateWeekly).toHaveAttribute("aria-pressed", "false");

    const viewJobButtons = screen.getAllByRole("button", { name: "View job" });
    expect(viewJobButtons).toHaveLength(2);
    expect(viewJobButtons[0]).toHaveAttribute("type", "button");
    fireEvent.click(viewJobButtons[0]);
    expect(mockOpenJob).toHaveBeenCalledWith("update-job");
  });

  it("protects and saves a maintenance schedule with selected stacks", async () => {
    mockUpdateMaintenanceSchedules.mockResolvedValue({
      timezone: 'host_local',
      update: {
        enabled: true,
        frequency: 'weekly',
        time: '03:30',
        weekdays: ['sat'],
        target: { mode: 'selected', stack_ids: ['demo'] },
        options: { pull_images: true, build_images: true, remove_orphans: true, prune_after: false, include_volumes: false },
        status: {},
      },
      prune: {
        enabled: false,
        frequency: 'weekly',
        time: '04:30',
        weekdays: ['sun'],
        scope: { images: true, build_cache: true, stopped_containers: true, volumes: false },
        status: {},
      },
    });

    const { router } = renderSettings("automation");
    await screen.findByText("Maintenance schedules");

    fireEvent.click(screen.getByLabelText("Scheduled stack update"));
    fireEvent.click(screen.getByLabelText("Selected stacks"));
    fireEvent.click(screen.getByLabelText("demo"));

    await act(async () => {
      await router.navigate("/outside");
    });
    expect(router.state.location.pathname).toBe("/settings/automation");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));

    fireEvent.click(screen.getByText("Save schedules"));

    await waitFor(() => {
      expect(mockUpdateMaintenanceSchedules).toHaveBeenCalledWith(
        expect.objectContaining({
          update: expect.objectContaining({
            target: { mode: 'selected', stack_ids: ['demo'] },
          }),
        }),
      );
    });
    expect(await screen.findByText("Saved")).toBeInTheDocument();

    await act(async () => {
      await router.navigate("/outside");
    });
    await waitFor(() => expect(router.state.location.pathname).toBe("/outside"));
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("requires a review before scheduling unused volume deletion", async () => {
    mockUpdateMaintenanceSchedules.mockResolvedValue({
      timezone: 'host_local',
      update: {
        enabled: false,
        frequency: 'weekly',
        time: '03:30',
        weekdays: ['sat'],
        target: { mode: 'all' },
        options: { pull_images: true, build_images: true, remove_orphans: true, prune_after: false, include_volumes: false },
        status: {},
      },
      prune: {
        enabled: true,
        frequency: 'weekly',
        time: '04:30',
        weekdays: ['sun'],
        scope: { images: true, build_cache: true, stopped_containers: true, volumes: true },
        status: {},
      },
    });

    renderSettings("automation");
    await screen.findByText("Maintenance schedules");

    fireEvent.click(screen.getByLabelText("Scheduled cleanup"));
    fireEvent.click(screen.getByLabelText("Unused volumes"));
    fireEvent.click(screen.getByText("Save schedules"));

    const dialog = screen.getByRole("dialog", { name: "Enable scheduled volume deletion?" });
    const review = within(dialog).getByRole("region", { name: "Review operation" });
    expect(review).toHaveTextContent("Unused external Docker volumes on this host");
    expect(review).toHaveTextContent("Scheduled cleanup: weekly on Sun at 04:30");
    expect(review).toHaveTextContent("stack-managed volumes are excluded");
    expect(review).toHaveTextContent("runs automatically without another confirmation");
    expect(review).toHaveTextContent("does not create automatic volume snapshots or backups");
    expect(review).toHaveTextContent("Disabling the schedule prevents future runs but cannot undo completed cleanup");
    expect(mockUpdateMaintenanceSchedules).not.toHaveBeenCalled();

    fireEvent.click(within(dialog).getByRole("button", { name: "Save volume cleanup" }));
    await waitFor(() => {
      expect(mockUpdateMaintenanceSchedules).toHaveBeenCalledWith(
        expect.objectContaining({
          prune: expect.objectContaining({
            enabled: true,
            scope: expect.objectContaining({ volumes: true }),
          }),
        }),
      );
    });
  });

  it("does not save scheduled volume deletion when the review is cancelled", async () => {
    renderSettings("automation");
    await screen.findByText("Maintenance schedules");

    fireEvent.click(screen.getByLabelText("Scheduled cleanup"));
    fireEvent.click(screen.getByLabelText("Unused volumes"));
    fireEvent.click(screen.getByText("Save schedules"));
    fireEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Cancel" }));

    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(mockUpdateMaintenanceSchedules).not.toHaveBeenCalled();
  });

  it("blocks maintenance schedule edits when loading schedules fails", async () => {
    mockGetMaintenanceSchedules.mockRejectedValue(new Error("schedule load failed"));

    renderSettings("automation");

    expect(await screen.findByText("schedule load failed")).toBeInTheDocument();
    expect(screen.queryByLabelText("Scheduled stack update")).not.toBeInTheDocument();
    expect(screen.queryByText("Save schedules")).not.toBeInTheDocument();
    expect(mockUpdateMaintenanceSchedules).not.toHaveBeenCalled();
  });

  it("saves host observability settings", async () => {
    renderSettings("security");

    expect(await screen.findByText("Host observability")).toBeInTheDocument();
    fireEvent.click(screen.getByLabelText("Enable public IP lookup"));
    fireEvent.click(screen.getByText("Save host settings"));

    await waitFor(() => {
      expect(mockUpdateHostSettings).toHaveBeenCalledWith({
        public_ip_lookup_enabled: true,
      });
    });
    expect(await screen.findByText("Saved")).toBeInTheDocument();
  });

  it("blocks host observability edits when loading settings fails", async () => {
    mockGetHostSettings.mockRejectedValue(new Error("host load failed"));

    renderSettings("security");

    expect(await screen.findByText("host load failed")).toBeInTheDocument();
    expect(screen.queryByLabelText("Enable public IP lookup")).not.toBeInTheDocument();
    expect(screen.queryByText("Save host settings")).not.toBeInTheDocument();
    expect(mockUpdateHostSettings).not.toHaveBeenCalled();
  });

  it("lazy-loads stack services only after expanding skip services", async () => {
    renderSettings("automation");
    await screen.findByText("Maintenance schedules");

    await waitFor(() => {
      expect(mockGetStacks).toHaveBeenCalled();
    });
    expect(mockGetStack).not.toHaveBeenCalled();

    fireEvent.click(screen.getByLabelText("Show services for demo"));

    await waitFor(() => {
      expect(mockGetStack).toHaveBeenCalledWith("demo");
    });
    expect(await screen.findByText("app")).toBeInTheDocument();

    fireEvent.click(screen.getByLabelText("Hide services for demo"));
    fireEvent.click(screen.getByLabelText("Show services for demo"));

    expect(screen.getByText("app")).toBeInTheDocument();
    expect(mockGetStack).toHaveBeenCalledTimes(1);
  });

  it("retries a failed stack service load without showing a false empty state", async () => {
    mockGetStack.mockRejectedValueOnce(new Error("stack detail unavailable"));

    renderSettings("automation");
    await screen.findByText("Maintenance schedules");
    fireEvent.click(screen.getByLabelText("Show services for demo"));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("Failed to load services: stack detail unavailable");
    expect(screen.queryByText("No services.")).not.toBeInTheDocument();

    fireEvent.click(within(alert).getByRole("button", { name: "Retry services for demo" }));

    expect(await screen.findByLabelText("app")).toBeInTheDocument();
    expect(mockGetStack).toHaveBeenCalledTimes(2);
  });

  it("shows No services only after a successful empty stack detail response", async () => {
    mockGetStack.mockResolvedValueOnce({
      stack: { id: "demo", services: [] },
    });

    renderSettings("automation");
    await screen.findByText("Maintenance schedules");
    fireEvent.click(screen.getByLabelText("Show services for demo"));

    expect(await screen.findByText("No services.")).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("hydrates persisted service exclusions and normalizes them on save", async () => {
    mockGetMaintenanceSchedules.mockResolvedValue({
      timezone: "host_local",
      update: {
        enabled: true,
        frequency: "weekly",
        time: "03:30",
        weekdays: ["sat"],
        target: {
          mode: "selected",
          stack_ids: ["demo"],
          excluded_services: {
            demo: ["worker", "app", "worker", ""],
            removed: ["legacy"],
          },
        },
        options: {
          pull_images: true,
          build_images: true,
          remove_orphans: false,
          prune_after: false,
          include_volumes: false,
        },
        status: {},
      },
      prune: {
        enabled: false,
        frequency: "weekly",
        time: "04:30",
        weekdays: ["sun"],
        scope: {
          images: true,
          build_cache: true,
          stopped_containers: true,
          volumes: false,
        },
        status: {},
      },
    });
    mockGetStack.mockResolvedValue({
      stack: {
        id: "demo",
        name: "demo",
        display_state: "running",
        runtime_state: "running",
        config_state: "in_sync",
        activity_state: "idle",
        health_summary: {
          healthy_container_count: 2,
          unhealthy_container_count: 0,
          unknown_health_container_count: 0,
        },
        capabilities: {
          can_edit_definition: true,
          can_view_logs: true,
          can_view_stats: true,
          can_open_terminal: true,
        },
        available_actions: ["up"],
        services: [
          { name: "worker", mode: "image", healthcheck_present: true },
          { name: "app", mode: "image", healthcheck_present: true },
        ],
        containers: [],
      },
    });
    mockUpdateMaintenanceSchedules.mockResolvedValue({
      timezone: "host_local",
      update: {
        enabled: true,
        frequency: "weekly",
        time: "03:30",
        weekdays: ["sat"],
        target: {
          mode: "selected",
          stack_ids: ["demo"],
          excluded_services: { demo: ["app", "worker"] },
        },
        options: {
          pull_images: true,
          build_images: true,
          remove_orphans: false,
          prune_after: false,
          include_volumes: false,
        },
        status: {},
      },
      prune: {
        enabled: false,
        frequency: "weekly",
        time: "04:30",
        weekdays: ["sun"],
        scope: {
          images: true,
          build_cache: true,
          stopped_containers: true,
          volumes: false,
        },
        status: {},
      },
    });

    renderSettings("automation");

    await waitFor(() => {
      expect(mockGetStack).toHaveBeenCalledTimes(1);
      expect(mockGetStack).toHaveBeenCalledWith("demo");
    });
    expect(await screen.findByLabelText("app")).toBeChecked();
    expect(screen.getByLabelText("worker")).toBeChecked();

    fireEvent.click(screen.getByText("Save schedules"));

    await waitFor(() => {
      expect(mockUpdateMaintenanceSchedules).toHaveBeenCalledWith(
        expect.objectContaining({
          update: expect.objectContaining({
            target: {
              mode: "selected",
              stack_ids: ["demo"],
              excluded_services: { demo: ["app", "worker"] },
            },
          }),
        }),
      );
    });
  });

  it("does not loop failed persisted service loads or drop their exclusions on save", async () => {
    const schedulesWithExclusion = {
      timezone: "host_local",
      update: {
        enabled: true,
        frequency: "weekly",
        time: "03:30",
        weekdays: ["sat"],
        target: {
          mode: "selected",
          stack_ids: ["demo"],
          excluded_services: { demo: ["app"] },
        },
        options: {
          pull_images: true,
          build_images: true,
          remove_orphans: false,
          prune_after: false,
          include_volumes: false,
        },
        status: {},
      },
      prune: {
        enabled: false,
        frequency: "weekly",
        time: "04:30",
        weekdays: ["sun"],
        scope: {
          images: true,
          build_cache: true,
          stopped_containers: true,
          volumes: false,
        },
        status: {},
      },
    };
    mockGetMaintenanceSchedules.mockResolvedValue(schedulesWithExclusion);
    mockGetStack.mockRejectedValue(new Error("service lookup failed"));
    mockUpdateMaintenanceSchedules.mockResolvedValue(schedulesWithExclusion);

    renderSettings("automation");

    expect(await screen.findByRole("alert")).toHaveTextContent("service lookup failed");
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(mockGetStack).toHaveBeenCalledTimes(1);
    expect(screen.queryByText("No services.")).not.toBeInTheDocument();

    fireEvent.click(screen.getByText("Save schedules"));

    await waitFor(() => {
      expect(mockUpdateMaintenanceSchedules).toHaveBeenCalledWith(
        expect.objectContaining({
          update: expect.objectContaining({
            target: {
              mode: "selected",
              stack_ids: ["demo"],
              excluded_services: { demo: ["app"] },
            },
          }),
        }),
      );
    });
    expect(mockGetStack).toHaveBeenCalledTimes(1);
  });

  it("shows validation error when selected stacks is empty", async () => {
    renderSettings("automation");
    await screen.findByText("Maintenance schedules");

    fireEvent.click(screen.getByLabelText("Selected stacks"));
    fireEvent.click(screen.getByText("Save schedules"));

    expect(await screen.findByText("Select at least one stack for scheduled updates")).toBeInTheDocument();
    expect(mockUpdateMaintenanceSchedules).not.toHaveBeenCalled();
  });

  it("shows validation error when a weekly schedule has no weekday", async () => {
    renderSettings("automation");
    await screen.findByText("Maintenance schedules");

    fireEvent.click(screen.getAllByRole("button", { name: "Sat" })[0]);
    fireEvent.click(screen.getByText("Save schedules"));

    expect(await screen.findByText("Select at least one weekday for scheduled updates")).toBeInTheDocument();
    expect(mockUpdateMaintenanceSchedules).not.toHaveBeenCalled();
  });

  it("retries only the failed Stacklab update overview", async () => {
    mockGetStacklabUpdateOverview
      .mockRejectedValueOnce(new Error("update overview unavailable"))
      .mockResolvedValueOnce({
        current_version: "2026.04.0",
        install_mode: "apt",
        package: {
          supported: true,
          name: "stacklab",
          installed_version: "2026.04.0",
          candidate_version: "2026.04.0",
          configured_channel: "stable",
          update_available: false,
        },
        write_capability: { supported: true },
      });

    renderSettings("updates");

    const updateCard = (await screen.findByText("Stacklab update")).closest("section") ?? document.body;
    expect(await within(updateCard).findByRole("alert")).toHaveTextContent("update overview unavailable");
    expect(within(updateCard).queryByRole("button", { name: "Update Stacklab" })).not.toBeInTheDocument();

    await waitFor(() => {
      expect(mockGetStacklabUpdateOverview).toHaveBeenCalledTimes(1);
    });
    expect(mockGetMeta).not.toHaveBeenCalled();
    expect(mockGetNotificationSettings).not.toHaveBeenCalled();
    fireEvent.click(within(updateCard).getByRole("button", { name: "Retry update status" }));

    expect(await within(updateCard).findByText("Stacklab is already up to date.")).toBeInTheDocument();
    expect(mockGetStacklabUpdateOverview).toHaveBeenCalledTimes(2);
    expect(mockGetMeta).not.toHaveBeenCalled();
    expect(mockGetNotificationSettings).not.toHaveBeenCalled();
  });

  it("preserves and disables the Stacklab update overview when its delayed refresh fails", async () => {
    mockGetStacklabUpdateOverview
      .mockResolvedValueOnce({
        current_version: "2026.04.0",
        install_mode: "apt",
        package: {
          supported: true,
          name: "stacklab",
          installed_version: "2026.04.0",
          candidate_version: "2026.04.1",
          configured_channel: "stable",
          update_available: true,
        },
        write_capability: { supported: true },
      })
      .mockRejectedValueOnce(new Error("service restarting"))
      .mockResolvedValueOnce({
        current_version: "2026.04.1",
        install_mode: "apt",
        package: {
          supported: true,
          name: "stacklab",
          installed_version: "2026.04.1",
          candidate_version: "2026.04.1",
          configured_channel: "stable",
          update_available: false,
        },
        write_capability: { supported: true },
      });
    mockApplyStacklabUpdate.mockResolvedValue({
      started: true,
      job: {
        id: "job_update",
        stack_id: null,
        action: "self_update_stacklab",
        state: "running",
      },
      package: {
        supported: true,
        name: "stacklab",
        installed_version: "2026.04.0",
        candidate_version: "2026.04.1",
        configured_channel: "stable",
        update_available: true,
      },
    });

    renderSettings("updates");
    expect(await screen.findByText("Update available: 2026.04.1")).toBeInTheDocument();
    const updateCard = screen.getByText("Stacklab update").closest("section") ?? document.body;

    vi.useFakeTimers();
    fireEvent.click(within(updateCard).getByRole("button", { name: "Update Stacklab" }));
    fireEvent.click(
      within(screen.getByRole("dialog", { name: "Update Stacklab?" })).getByRole("button", {
        name: "Update Stacklab",
      }),
    );
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(within(updateCard).getByRole("status")).toHaveTextContent("Refreshing…");
    expect(within(updateCard).getByRole("button", { name: "Updating..." })).toBeDisabled();
    expect(mockApplyStacklabUpdate).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(2_000);
    });

    const alert = within(updateCard).getByRole("alert");
    expect(alert).toHaveTextContent("service restarting");
    expect(alert).toHaveTextContent("Showing the last successfully loaded data.");
    expect(within(updateCard).getByText("Update available: 2026.04.1")).toBeInTheDocument();
    expect(within(updateCard).getByRole("button", { name: "Updating..." })).toBeDisabled();

    await act(async () => {
      fireEvent.click(within(updateCard).getByRole("button", { name: "Retry update status" }));
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(within(updateCard).getByText("Stacklab is already up to date.")).toBeInTheDocument();
    expect(within(updateCard).queryByRole("alert")).not.toBeInTheDocument();
    expect(mockGetStacklabUpdateOverview).toHaveBeenCalledTimes(3);
  });

  it("starts stacklab self-update and opens the job drawer", async () => {
    mockGetStacklabUpdateOverview.mockResolvedValue({
      current_version: "2026.04.0",
      install_mode: "apt",
      package: {
        supported: true,
        name: "stacklab",
        installed_version: "2026.04.0",
        candidate_version: "2026.04.1",
        configured_channel: "stable",
        update_available: true,
      },
      write_capability: {
        supported: true,
      },
    });
    mockApplyStacklabUpdate.mockResolvedValue({
      started: true,
      job: {
        id: "job_update",
        stack_id: null,
        action: "self_update_stacklab",
        state: "running",
      },
      package: {
        supported: true,
        name: "stacklab",
        installed_version: "2026.04.0",
        candidate_version: "2026.04.1",
        configured_channel: "stable",
        update_available: true,
      },
    });

    renderSettings("updates");

    expect(await screen.findByText("Update available: 2026.04.1")).toBeInTheDocument();
    fireEvent.click(screen.getByText("Update Stacklab"));
    const dialog = screen.getByRole("dialog", { name: "Update Stacklab?" });
    const review = within(dialog).getByRole("region", { name: "Review operation" });
    expect(review).toHaveTextContent("stacklab 2026.04.0 → 2026.04.1");
    expect(review).toHaveTextContent("Refresh the APT package index from the stable channel.");
    expect(review).toHaveTextContent("UI and API connections may disconnect briefly");
    expect(review).toHaveTextContent("No automatic package snapshot is created.");
    expect(review).toHaveTextContent("Rollback is manual");
    expect(mockApplyStacklabUpdate).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole("button", { name: "Update Stacklab" }));

    await waitFor(() => {
      expect(mockApplyStacklabUpdate).toHaveBeenCalledWith({
        expected_candidate_version: "2026.04.1",
        refresh_package_index: true,
      });
      expect(mockOpenJob).toHaveBeenCalledWith("job_update");
    });
  });

  it("refreshes self-update overview exactly once two seconds after a successful start", async () => {
    mockGetStacklabUpdateOverview.mockResolvedValue({
      current_version: "2026.04.0",
      install_mode: "apt",
      package: {
        supported: true,
        name: "stacklab",
        installed_version: "2026.04.0",
        candidate_version: "2026.04.1",
        configured_channel: "stable",
        update_available: true,
      },
      write_capability: { supported: true },
    });
    mockApplyStacklabUpdate.mockResolvedValue({
      started: true,
      job: {
        id: "job_update",
        stack_id: null,
        action: "self_update_stacklab",
        state: "running",
      },
      package: {
        supported: true,
        name: "stacklab",
        installed_version: "2026.04.0",
        candidate_version: "2026.04.1",
        configured_channel: "stable",
        update_available: true,
      },
    });

    const { unmount } = renderSettings("updates");
    expect(await screen.findByText("Update available: 2026.04.1")).toBeInTheDocument();
    expect(mockGetStacklabUpdateOverview).toHaveBeenCalledTimes(1);

    vi.useFakeTimers();
    fireEvent.click(screen.getByText("Update Stacklab"));
    fireEvent.click(
      within(screen.getByRole("dialog", { name: "Update Stacklab?" })).getByRole("button", {
        name: "Update Stacklab",
      }),
    );
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(mockApplyStacklabUpdate).toHaveBeenCalledTimes(1);
    const updateCard = screen.getByText("Stacklab update").closest("section") ?? document.body;
    expect(within(updateCard).getByRole("button", { name: "Updating..." })).toBeDisabled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1_999);
    });
    expect(mockGetStacklabUpdateOverview).toHaveBeenCalledTimes(1);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(1);
    });
    expect(mockGetStacklabUpdateOverview).toHaveBeenCalledTimes(2);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000);
    });
    expect(mockGetStacklabUpdateOverview).toHaveBeenCalledTimes(2);

    unmount();
  });

  it("cancels the delayed Stacklab update refresh when the section unmounts", async () => {
    mockGetStacklabUpdateOverview.mockResolvedValue({
      current_version: "2026.04.0",
      install_mode: "apt",
      package: {
        supported: true,
        name: "stacklab",
        installed_version: "2026.04.0",
        candidate_version: "2026.04.1",
        configured_channel: "stable",
        update_available: true,
      },
      write_capability: { supported: true },
    });
    mockApplyStacklabUpdate.mockResolvedValue({
      started: true,
      job: {
        id: "job_update",
        stack_id: null,
        action: "self_update_stacklab",
        state: "running",
      },
      package: {
        supported: true,
        name: "stacklab",
        installed_version: "2026.04.0",
        candidate_version: "2026.04.1",
        configured_channel: "stable",
        update_available: true,
      },
    });

    const { unmount } = renderSettings("updates");
    expect(await screen.findByText("Update available: 2026.04.1")).toBeInTheDocument();

    vi.useFakeTimers();
    fireEvent.click(screen.getByText("Update Stacklab"));
    fireEvent.click(
      within(screen.getByRole("dialog", { name: "Update Stacklab?" })).getByRole("button", {
        name: "Update Stacklab",
      }),
    );
    await act(async () => {
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(mockGetStacklabUpdateOverview).toHaveBeenCalledTimes(1);

    unmount();
    await vi.advanceTimersByTimeAsync(2_000);

    expect(mockGetStacklabUpdateOverview).toHaveBeenCalledTimes(1);
  });

  it("allows long nightly self-update versions to wrap on mobile", async () => {
    const currentVersion = "2026.08.0~nightly20260707+r123.g0f60ce54verylongsuffix";
    const candidateVersion = "2026.08.0~nightly20260708+r124.gabcdef1234567890verylongsuffix";
    mockGetStacklabUpdateOverview.mockResolvedValue({
      current_version: currentVersion,
      install_mode: "apt",
      package: {
        supported: true,
        name: "stacklab",
        installed_version: currentVersion,
        candidate_version: candidateVersion,
        configured_channel: "nightly",
        update_available: true,
      },
      write_capability: {
        supported: true,
      },
    });

    renderSettings("updates");

    const currentVersionNodes = await screen.findAllByText(currentVersion);
    expect(currentVersionNodes.some((node) => node.className.includes("break-all"))).toBe(true);
    expect(screen.getByText(candidateVersion).className).toContain("break-all");
    expect(screen.getByText(`Update available: ${candidateVersion}`).className).toContain("break-all");
  });

  it("keeps stacklab self-update disabled while runtime job is active", async () => {
    mockGetStacklabUpdateOverview.mockResolvedValue({
      current_version: "2026.04.0",
      install_mode: "apt",
      package: {
        supported: true,
        name: "stacklab",
        installed_version: "2026.04.0",
        candidate_version: "2026.04.1",
        configured_channel: "stable",
        update_available: true,
      },
      write_capability: {
        supported: true,
      },
      runtime: {
        job_id: "job_update",
        pending_finalize: false,
        requested_version: "2026.04.1",
        started_at: "2026-04-11T09:00:00Z",
      },
    });

    renderSettings("updates");

    expect(await screen.findByText("running")).toBeInTheDocument();
    expect(screen.getByText("Updating...")).toBeDisabled();
  });
});
