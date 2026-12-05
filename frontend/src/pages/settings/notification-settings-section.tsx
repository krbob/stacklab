import { useCallback, useEffect, useState } from 'react'
import { StatusMessage } from '@/components/status-message'
import { getNotificationSettings, rotateNotificationMonitoringToken, sendNotificationTest, updateNotificationSettings } from '@/lib/api-client'
import type { NotificationEventTogglesRequest, NotificationPolicy, NotificationSettingsResponse, NotificationSettingsUpdateRequest } from '@/lib/api-types'
import { SettingsLoadError } from '@/pages/settings/settings-card'
import { useSettingsDraft } from '@/pages/settings/settings-draft-context'
import { NotificationPolicyFields } from './notification-policy-fields'
import { defaultNotificationPolicy, notificationButtonClass, notificationCardClass, notificationInputClass } from './notification-shared'
import { NotificationHistory } from './notification-history'
import { NotificationPushDevices } from './notification-push-devices'

type Channel = 'webhook' | 'telegram' | 'ntfy'
type Feedback = { type: 'success' | 'error'; text: string }
interface Draft {
  webhookEnabled: boolean; webhookUrl: string; webPushEnabled: boolean
  telegramEnabled: boolean; telegramBotToken: string; telegramChatId: string; clearBotToken: boolean
  ntfyEnabled: boolean; ntfyServerUrl: string; ntfyTopic: string; ntfyAccessToken: string; clearNtfyToken: boolean
  events: NotificationEventTogglesRequest
  policy: NotificationPolicy
  monitoringEnabled: boolean
  monitoringHost: string
}
const eventGroups: { name: string; events: { key: keyof NotificationEventTogglesRequest; label: string }[] }[] = [
  { name: 'Jobs and schedules', events: [
    { key: 'job_failed', label: 'Failed jobs' },
    { key: 'job_succeeded_with_warnings', label: 'Succeeded with warnings' },
    { key: 'schedule_failed', label: 'Scheduled work could not start' },
  ] },
  { name: 'Backups and updates', events: [
    { key: 'backup_protection', label: 'Backup copies overdue, protection paused and recovery' },
    { key: 'maintenance_succeeded', label: 'Maintenance succeeded' },
    { key: 'post_update_recovery_failed', label: 'Update finished but stack did not recover' },
  ] },
  { name: 'Runtime', events: [
    { key: 'runtime_health_degraded', label: 'A stack becomes unhealthy or enters a restart loop' },
    { key: 'runtime_health_recovered', label: 'A stack recovers after a health alert' },
    { key: 'runtime_log_error_burst', label: 'A stack starts logging repeated errors' },
  ] },
  { name: 'Host and Stacklab', events: [
    { key: 'host_rebooted', label: 'Host reboot detected' },
    { key: 'monitoring_alert', label: 'Hardware and resource alerts from monitoring' },
    { key: 'stacklab_service_error', label: 'Stacklab itself starts logging errors' },
  ] },
]

function draftFromSettings(s: NotificationSettingsResponse): Draft {
  return {
    webhookEnabled: s.channels?.webhook.enabled ?? s.enabled,
    webPushEnabled: s.channels?.web_push?.enabled ?? false,
    webhookUrl: s.channels?.webhook.url ?? s.webhook_url,
    telegramEnabled: s.channels?.telegram.enabled ?? false,
    telegramBotToken: '', telegramChatId: s.channels?.telegram.chat_id ?? '', clearBotToken: false,
    ntfyEnabled: s.channels?.ntfy?.enabled ?? false, ntfyServerUrl: s.channels?.ntfy?.server_url ?? '',
    ntfyTopic: s.channels?.ntfy?.topic ?? '', ntfyAccessToken: '', clearNtfyToken: false,
    events: {
      job_failed: s.events.job_failed, job_succeeded_with_warnings: s.events.job_succeeded_with_warnings,
      maintenance_succeeded: s.events.maintenance_succeeded, post_update_recovery_failed: s.events.post_update_recovery_failed ?? false,
      stacklab_service_error: s.events.stacklab_service_error ?? false, runtime_health_degraded: s.events.runtime_health_degraded ?? false,
      runtime_log_error_burst: s.events.runtime_log_error_burst ?? false, backup_protection: s.events.backup_protection ?? s.events.job_failed,
      runtime_health_recovered: s.events.runtime_health_recovered ?? false, host_rebooted: s.events.host_rebooted ?? false,
      monitoring_alert: s.events.monitoring_alert ?? false, schedule_failed: s.events.schedule_failed ?? false,
    },
    policy: s.policy ?? defaultNotificationPolicy(),
    monitoringEnabled: s.monitoring?.enabled ?? false,
    monitoringHost: s.monitoring?.host ?? '',
  }
}

function requestFromDraft(draft: Draft): NotificationSettingsUpdateRequest {
  return {
    enabled: draft.webhookEnabled, webhook_url: draft.webhookUrl, events: draft.events,
    channels: {
      webhook: { enabled: draft.webhookEnabled, url: draft.webhookUrl },
      web_push: { enabled: draft.webPushEnabled },
      telegram: { enabled: draft.telegramEnabled, bot_token: draft.telegramBotToken, chat_id: draft.telegramChatId, ...(draft.clearBotToken ? { clear_bot_token: true } : {}) },
      ntfy: { enabled: draft.ntfyEnabled, server_url: draft.ntfyServerUrl, topic: draft.ntfyTopic, access_token: draft.ntfyAccessToken, ...(draft.clearNtfyToken ? { clear_access_token: true } : {}) },
    },
    policy: { ...draft.policy, excluded_stack_ids: draft.policy.excluded_stack_ids.map((id) => id.trim()).filter(Boolean) },
    monitoring: { enabled: draft.monitoringEnabled, host: draft.monitoringHost },
  }
}

export function NotificationsSection() {
  const [loading, setLoading] = useState(true)
  const [loadError, setLoadError] = useState<string | null>(null)
  const [draft, setDraft] = useState<Draft | null>(null)
  const [savedState, setSavedState] = useState('')
  const [botTokenConfigured, setBotTokenConfigured] = useState(false)
  const [ntfyTokenConfigured, setNtfyTokenConfigured] = useState(false)
  const [monitoringTokenConfigured, setMonitoringTokenConfigured] = useState(false)
  const [recoveryReviewRequired, setRecoveryReviewRequired] = useState(false)
  const [showBotToken, setShowBotToken] = useState(false)
  const [saving, setSaving] = useState(false)
  const [saveResult, setSaveResult] = useState<Feedback | null>(null)
  const [testResults, setTestResults] = useState<Partial<Record<Channel, Feedback>>>({})
  const [testing, setTesting] = useState<Channel | null>(null)
  const [monitoringToken, setMonitoringToken] = useState('')
  const [tokenBusy, setTokenBusy] = useState(false)
  const [tokenError, setTokenError] = useState<string | null>(null)
  const isDirty = draft !== null && JSON.stringify(draft) !== savedState
  useSettingsDraft('notifications', !loading && !loadError && Boolean(savedState) && isDirty)

  const acceptSettings = useCallback((settings: NotificationSettingsResponse) => {
    const next = draftFromSettings(settings)
    setDraft(next)
    setSavedState(JSON.stringify(next))
    setBotTokenConfigured(settings.channels?.telegram.bot_token_configured ?? false)
    setNtfyTokenConfigured(settings.channels?.ntfy?.access_token_configured ?? false)
    setMonitoringTokenConfigured(settings.monitoring?.token_configured ?? false)
    setRecoveryReviewRequired(settings.recovery_review_required ?? false)
    setShowBotToken(false)
  }, [])
  const loadSettings = useCallback(async () => {
    setLoading(true); setLoadError(null); setSaveResult(null); setTestResults({})
    try { acceptSettings(await getNotificationSettings()) }
    catch (error) { setSavedState(''); setLoadError(error instanceof Error ? error.message : 'Failed to load notification settings') }
    finally { setLoading(false) }
  }, [acceptSettings])
  useEffect(() => { void loadSettings() }, [loadSettings])

  const save = async () => {
    if (!draft || loadError) return
    setSaving(true); setSaveResult(null)
    try {
      acceptSettings(await updateNotificationSettings(requestFromDraft(draft)))
      setSaveResult({ type: 'success', text: 'Saved' })
    } catch (error) { setSaveResult({ type: 'error', text: error instanceof Error ? error.message : 'Save failed' }) }
    finally { setSaving(false) }
  }
  const test = async (channel: Channel) => {
    if (!draft || loadError) return
    setTesting(channel); setTestResults((results) => ({ ...results, [channel]: undefined }))
    try {
      const request = requestFromDraft(draft)
      await sendNotificationTest({ channel, enabled: request.enabled, webhook_url: request.webhook_url, events: request.events, channels: { [channel]: request.channels?.[channel] } })
      setTestResults((results) => ({ ...results, [channel]: { type: 'success', text: 'Test accepted by provider. Check your device.' } }))
    } catch (error) { setTestResults((results) => ({ ...results, [channel]: { type: 'error', text: error instanceof Error ? error.message : 'Test failed' } })) }
    finally { setTesting(null) }
  }
  const generateToken = async () => {
    setTokenBusy(true); setTokenError(null); setMonitoringToken('')
    try { const result = await rotateNotificationMonitoringToken(); setMonitoringToken(result.token); setMonitoringTokenConfigured(true) }
    catch (error) { setTokenError(error instanceof Error ? error.message : 'Could not generate monitoring token') }
    finally { setTokenBusy(false) }
  }

  if (loading) return <div aria-busy="true"><h2 className="text-sm font-medium text-[var(--text)]">Notifications</h2><p role="status" className="mt-3 text-xs text-[var(--muted)]">Loading notification settings…</p></div>
  if (loadError || !draft) return <SettingsLoadError title="Notifications" message={loadError ?? 'Settings are unavailable'} onRetry={() => { void loadSettings() }} />
  const update = (patch: Partial<Draft>) => setDraft({ ...draft, ...patch })
  const feedback = (channel: Channel) => testResults[channel] && <StatusMessage className={testResults[channel]?.type === 'error' ? 'text-xs text-[var(--danger)]' : 'text-xs text-[var(--ok)]'}>{testResults[channel]?.text}</StatusMessage>
  const testButton = (channel: Channel, disabled: boolean) => <button type="button" className={notificationButtonClass} disabled={disabled || testing !== null} onClick={() => { void test(channel) }}>{testing === channel ? 'Sending…' : 'Send test'}</button>

  return <div className="space-y-5">
    <div><h2 className="text-sm font-medium text-[var(--text)]">Notifications</h2><p className="mt-1 text-xs text-[var(--muted)]">Choose events and channels. Failed deliveries retry while relevant; history shows each provider’s result.</p></div>
    {recoveryReviewRequired && <StatusMessage className="rounded-md border border-[var(--warning)]/30 p-3 text-xs text-[var(--text)]">Notification settings require review. Check channels before enabling delivery; re-enroll push devices after restoring state. Save with notifications enabled after reviewing these settings.</StatusMessage>}
    <fieldset disabled={saving || testing !== null} className="min-w-0 space-y-4">
      <legend className="sr-only">Notification settings</legend>
      <label className="flex items-center gap-2 text-sm text-[var(--text)]"><input type="checkbox" checked={draft.policy.delivery_enabled} onChange={(e) => update({ policy: { ...draft.policy, delivery_enabled: e.target.checked } })} /> Enable notifications</label>
      {!draft.policy.delivery_enabled && <p className="text-xs text-[var(--muted)]">Delivery is disabled. Save to apply this change; channel tests still work.</p>}
      <div className="grid items-start gap-4 md:grid-cols-2">
        <section className={notificationCardClass} aria-label="Webhook channel">
          <label className="flex items-center gap-2 text-xs font-medium text-[var(--text)]"><input type="checkbox" checked={draft.webhookEnabled} onChange={(e) => update({ webhookEnabled: e.target.checked })} /> Webhook</label>
          <label className="block text-xs text-[var(--muted)]">Webhook URL<input type="url" value={draft.webhookUrl} onChange={(e) => update({ webhookUrl: e.target.value })} placeholder="https://hooks.example.com/stacklab" className={`mt-1 ${notificationInputClass}`} /></label>
          {feedback('webhook')}{testButton('webhook', !draft.webhookUrl.trim())}
        </section>
        <section className={notificationCardClass} aria-label="Telegram channel">
          <label className="flex items-center gap-2 text-xs font-medium text-[var(--text)]"><input type="checkbox" checked={draft.telegramEnabled} onChange={(e) => update({ telegramEnabled: e.target.checked, clearBotToken: false })} /> Telegram</label>
          <div><label htmlFor="notification-telegram-bot-token" className="mb-1 block text-xs text-[var(--muted)]">Bot token {botTokenConfigured && !draft.telegramBotToken && !draft.clearBotToken && <span className="text-[var(--ok)]">(configured)</span>}</label>
            <div className="flex gap-2"><input id="notification-telegram-bot-token" type={showBotToken ? 'text' : 'password'} value={draft.telegramBotToken} onChange={(e) => update({ telegramBotToken: e.target.value, clearBotToken: false })} autoComplete="new-password" placeholder={botTokenConfigured ? '(leave empty to keep current)' : '123456:ABC-DEF1234'} className={`min-w-0 flex-1 ${notificationInputClass}`} /><button type="button" aria-label={`${showBotToken ? 'Hide' : 'Show'} bot token`} aria-controls="notification-telegram-bot-token" aria-pressed={showBotToken} className={notificationButtonClass} onClick={() => setShowBotToken(!showBotToken)}>{showBotToken ? 'Hide' : 'Show'}</button></div>
          </div>
          <label className="block text-xs text-[var(--muted)]">Chat ID<input type="text" value={draft.telegramChatId} onChange={(e) => update({ telegramChatId: e.target.value })} className={`mt-1 ${notificationInputClass}`} placeholder="-1001234567890" /></label>
          {botTokenConfigured && <label className="flex items-center gap-2 text-xs text-[var(--muted)]"><input type="checkbox" checked={draft.clearBotToken} onChange={(e) => update({ clearBotToken: e.target.checked, ...(e.target.checked ? { telegramEnabled: false, telegramBotToken: '', telegramChatId: '' } : {}) })} /> Remove saved bot token</label>}
          {feedback('telegram')}{testButton('telegram', (!draft.telegramBotToken && (!botTokenConfigured || draft.clearBotToken)) || !draft.telegramChatId.trim())}
        </section>
        <section className={notificationCardClass} aria-label="ntfy channel">
          <label className="flex items-center gap-2 text-xs font-medium text-[var(--text)]"><input type="checkbox" checked={draft.ntfyEnabled} onChange={(e) => update({ ntfyEnabled: e.target.checked, ntfyServerUrl: e.target.checked && !draft.ntfyServerUrl ? 'https://ntfy.sh' : draft.ntfyServerUrl })} /> ntfy</label>
          <label className="block text-xs text-[var(--muted)]">ntfy server URL<input type="url" value={draft.ntfyServerUrl} onChange={(e) => update({ ntfyServerUrl: e.target.value })} className={`mt-1 ${notificationInputClass}`} placeholder="https://ntfy.sh" /></label>
          <label className="block text-xs text-[var(--muted)]">ntfy topic<input value={draft.ntfyTopic} onChange={(e) => update({ ntfyTopic: e.target.value })} className={`mt-1 ${notificationInputClass}`} placeholder="stacklab-alerts" /></label>
          <label className="block text-xs text-[var(--muted)]">ntfy access token {ntfyTokenConfigured && !draft.clearNtfyToken ? '(configured)' : '(optional)'}<input type="password" autoComplete="new-password" value={draft.ntfyAccessToken} onChange={(e) => update({ ntfyAccessToken: e.target.value, clearNtfyToken: false })} className={`mt-1 ${notificationInputClass}`} placeholder={ntfyTokenConfigured ? '(leave empty to keep current)' : 'tk_…'} /></label>
          {ntfyTokenConfigured && <label className="flex items-center gap-2 text-xs text-[var(--muted)]"><input type="checkbox" checked={draft.clearNtfyToken} onChange={(e) => update({ clearNtfyToken: e.target.checked, ntfyAccessToken: '' })} /> Remove saved ntfy token</label>}
          <p className="text-xs text-[var(--muted)]">Subscribe to this server and topic in the ntfy app. Protect the topic with access controls; its name alone is not a password. Self-hosted iOS delivery needs ntfy’s upstream push setup and phone access to your server.</p>
          {feedback('ntfy')}{testButton('ntfy', !draft.ntfyServerUrl.trim() || !draft.ntfyTopic.trim())}
        </section>
        <section className={notificationCardClass} aria-label="PWA channel">
          <label className="flex items-center gap-2 text-xs font-medium text-[var(--text)]"><input type="checkbox" checked={draft.webPushEnabled} onChange={(e) => update({ webPushEnabled: e.target.checked })} /> Deliver to enrolled PWA devices</label>
          <p className="text-xs text-[var(--muted)]">Enable and save this channel, then enroll each phone or browser below. Device enrollment and tests do not change your event or delivery rules.</p>
          <a href="#notification-devices" className="text-xs text-[var(--accent)] underline">Manage PWA devices</a>
        </section>
      </div>
      <section className={notificationCardClass} aria-label="Notification events"><h3 className="text-sm font-medium text-[var(--text)]">What to send</h3><div className="grid gap-5 md:grid-cols-2">{eventGroups.map((group) => <fieldset key={group.name} className="space-y-2"><legend className="mb-2 text-xs font-medium text-[var(--muted)]">{group.name}</legend>{group.events.map(({ key, label }) => <label key={key} className="flex items-center gap-2 text-xs text-[var(--text)]"><input type="checkbox" checked={draft.events[key] ?? false} onChange={(e) => update({ events: { ...draft.events, [key]: e.target.checked } })} />{label}</label>)}</fieldset>)}</div></section>
      <NotificationPolicyFields policy={draft.policy} onChange={(policy) => update({ policy })} />
      <details className={notificationCardClass}><summary className="cursor-pointer text-sm font-medium text-[var(--text)]">Monitoring integration</summary><div className="space-y-3 pt-2">
        <p className="text-xs text-[var(--muted)]">Forward existing Alertmanager hardware and resource alerts to Stacklab. Keep an independent receiver outside this host for complete host outages.</p>
        <label className="flex items-center gap-2 text-xs text-[var(--text)]"><input type="checkbox" checked={draft.monitoringEnabled} onChange={(e) => update({ monitoringEnabled: e.target.checked })} /> Accept Alertmanager events</label>
        <label className="block max-w-md text-xs text-[var(--muted)]">Monitoring host label<input value={draft.monitoringHost} onChange={(e) => update({ monitoringHost: e.target.value })} className={`mt-1 ${notificationInputClass}`} placeholder="Host label used by Prometheus" /></label>
        <p className="text-xs text-[var(--muted)]">Receiver: <code className="break-all">/api/integrations/alertmanager/events</code>. Use bearer-token authentication and enable resolved messages. Also select “Hardware and resource alerts from monitoring” above.</p>
        <button type="button" className={notificationButtonClass} disabled={tokenBusy} onClick={() => { void generateToken() }}>{tokenBusy ? 'Generating…' : monitoringTokenConfigured ? 'Replace monitoring token' : 'Generate monitoring token'}</button>
        {monitoringTokenConfigured && <p className="text-xs text-[var(--muted)]">Replacing the token immediately invalidates the previous receiver credential.</p>}
        {tokenError && <StatusMessage className="text-xs text-[var(--danger)]">{tokenError}</StatusMessage>}
        {monitoringToken && <div className="space-y-2"><label className="block text-xs text-[var(--muted)]">New monitoring token — copy now<input readOnly value={monitoringToken} type="password" autoComplete="off" className={`mt-1 ${notificationInputClass}`} onFocus={(e) => e.target.select()} /></label><div className="flex gap-2"><button type="button" className={notificationButtonClass} onClick={() => { void (navigator.clipboard?.writeText(monitoringToken) ?? Promise.reject(new Error('Clipboard unavailable'))).catch(() => setTokenError('Copy was unavailable. Select and copy the token field.')) }}>Copy token</button><button type="button" className={notificationButtonClass} onClick={() => setMonitoringToken('')}>Hide token</button></div></div>}
      </div></details>
      {saveResult && <StatusMessage className={saveResult.type === 'error' ? 'text-xs text-[var(--danger)]' : 'text-xs text-[var(--ok)]'}>{saveResult.text}</StatusMessage>}
      <button type="button" onClick={() => { void save() }} disabled={saving || !isDirty} className="rounded-md border border-[rgba(245,165,36,0.35)] bg-[rgba(245,165,36,0.14)] px-4 py-2 text-xs text-[var(--text)] disabled:opacity-40">{saving ? 'Saving…' : 'Save'}</button>
    </fieldset>
    <NotificationPushDevices />
    <NotificationHistory />
  </div>
}
