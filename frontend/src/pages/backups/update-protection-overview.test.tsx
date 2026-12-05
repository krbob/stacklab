import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import type { StackListItem } from '@/lib/api-types'
import { applyUpdateProtection, previewUpdateProtection, type UpdateProtectionPolicy, type UpdateProtectionPreview } from '@/lib/backup-api'
import { UpdateProtectionOverview } from './update-protection-overview'
import { dataLossConsentLabel } from './update-protection-policy'

vi.mock('@/lib/backup-api', () => ({ previewUpdateProtection: vi.fn(), applyUpdateProtection: vi.fn() }))

const stacks: StackListItem[] = ['database', 'web'].map(id => ({
  id, name: id, created_at: '', updated_at: '', metadata: null, display_state: 'running', runtime_state: 'running',
  config_state: 'in_sync', activity_state: 'idle',
  health_summary: { healthy_container_count: 1, unhealthy_container_count: 0, unknown_health_container_count: 0 },
  service_count: { defined: 1, running: 1 }, last_action: null, stats: null, updates: null,
}))
const policy: UpdateProtectionPolicy = {
  revision: 'stack-v1', defaults_revision: 'defaults-v1', defaults_mode: 'off',
  auto_rollback: true, mode: 'image', effective_mode: 'image', service_modes: { worker: 'off' }, data_loss_consent: false,
  effective_services: [{ name: 'db', mode: 'image', readiness: 'healthy', blocked_reasons: [] }],
}
const current: UpdateProtectionPreview = { items: [{ stack_id: 'database', policy, warnings: [] }] }
const dataPolicy: UpdateProtectionPolicy = {
  ...policy, mode: 'image_and_data', effective_mode: 'image_and_data',
  backup_plan_id: 'db-backup', backup_plan_fingerprint: 'scope-v1', backup_source_ids: ['data', 'definition'], restore_source_ids: ['data'],
  effective_services: [{ name: 'db', mode: 'image_and_data', readiness: 'healthy', blocked_reasons: [] }],
  recovery_group: { services: ['db'], backup_plan_id: 'db-backup', backup_source_ids: ['data', 'definition'], restore_source_ids: ['data'] },
}

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(previewUpdateProtection).mockResolvedValue(current)
  vi.mocked(applyUpdateProtection).mockResolvedValue({ items: [{ stack_id: 'database', status: 'applied', policy }] })
})

async function show() {
  render(<UpdateProtectionOverview stacks={stacks} />, { wrapper: MemoryRouter })
  await waitFor(() => expect(screen.getByRole('button', { name: 'Preview changes' })).toBeEnabled())
}

it('inspects current settings without edits and invalidates a reviewed preview when selection or mode changes', async () => {
  await show()
  expect(previewUpdateProtection).toHaveBeenCalledWith({ target: { mode: 'all' } }, expect.any(AbortSignal))
  expect(applyUpdateProtection).not.toHaveBeenCalled()
  fireEvent.change(screen.getByRole('combobox', { name: 'Stacks to change' }), { target: { value: 'selected' } })
  expect(screen.getByRole('button', { name: 'Preview changes' })).toBeDisabled()
  fireEvent.click(screen.getByRole('checkbox', { name: 'database' }))
  fireEvent.click(screen.getByRole('button', { name: 'Preview changes' }))
  expect(await screen.findByRole('button', { name: 'Save reviewed settings (1)' })).toBeEnabled()
  expect(previewUpdateProtection).toHaveBeenLastCalledWith({ target: { mode: 'selected', stack_ids: ['database'] }, mode: 'image' })
  fireEvent.change(screen.getByRole('combobox', { name: 'Proposed recovery' }), { target: { value: 'off' } })
  expect(screen.queryByRole('button', { name: /Save reviewed/ })).not.toBeInTheDocument()
  expect(applyUpdateProtection).not.toHaveBeenCalled()
})

it('sends only reviewed valid rows with both revisions and preserves partial conflicts', async () => {
  const otherPolicy = { ...policy, revision: 'web-v1', mode: 'inherit' as const, effective_mode: 'off' as const, data_loss_consent: true }
  vi.mocked(previewUpdateProtection).mockResolvedValueOnce(current).mockResolvedValueOnce({ items: [
    ...current.items, { stack_id: 'web', policy: otherPolicy, warnings: [] },
    { stack_id: 'gone', policy: { auto_rollback: false }, warnings: [], error: 'Stack no longer exists' },
  ] })
  vi.mocked(applyUpdateProtection).mockResolvedValue({ items: [
    { stack_id: 'database', status: 'applied', policy }, { stack_id: 'web', status: 'conflict', error: 'Changed since review' },
  ] })
  await show()
  fireEvent.click(screen.getByRole('button', { name: 'Preview changes' }))
  expect(await screen.findByText('Settings unavailable')).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: 'Save reviewed settings (2)' }))
  await waitFor(() => expect(applyUpdateProtection).toHaveBeenCalledWith({ items: [
    { stack_id: 'database', policy: { revision: 'stack-v1', defaults_revision: 'defaults-v1', auto_rollback: true, mode: 'image', service_modes: { worker: 'off' }, data_loss_consent: false } },
    { stack_id: 'web', policy: { revision: 'web-v1', defaults_revision: 'defaults-v1', auto_rollback: true, mode: 'inherit', service_modes: { worker: 'off' }, data_loss_consent: true } },
  ] }))
  expect(await screen.findByText('database: Saved')).toBeVisible()
  expect(screen.getByText(/web: Changed elsewhere — review again/)).toHaveTextContent('Changed since review')
  expect(screen.queryByRole('button', { name: /Save reviewed/ })).not.toBeInTheDocument()
})

it('requires explicit consent, obtains a new preview and preserves the exact approved restore subset', async () => {
  vi.mocked(previewUpdateProtection).mockResolvedValueOnce(current)
    .mockResolvedValueOnce({ items: [{ stack_id: 'database', policy: dataPolicy, warnings: [], error: 'Data loss permission required' }] })
    .mockResolvedValueOnce({ items: [{ stack_id: 'database', policy: { ...dataPolicy, data_loss_consent: true }, warnings: [] }] })
  await show()
  fireEvent.change(screen.getByRole('combobox', { name: 'Proposed recovery' }), { target: { value: 'image_and_data' } })
  fireEvent.click(screen.getByRole('button', { name: 'Preview changes' }))
  expect(await screen.findByRole('button', { name: 'Save reviewed settings (0)' })).toBeDisabled()
  expect(applyUpdateProtection).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole('checkbox', { name: dataLossConsentLabel }))
  const save = await screen.findByRole('button', { name: 'Save reviewed settings (1)' })
  await waitFor(() => expect(save).toBeEnabled())
  expect(previewUpdateProtection).toHaveBeenLastCalledWith({ target: { mode: 'all' }, mode: 'image_and_data', data_loss_consent: true })
  fireEvent.click(save)
  await waitFor(() => expect(applyUpdateProtection).toHaveBeenCalledWith({ items: [{ stack_id: 'database', policy: {
    revision: 'stack-v1', defaults_revision: 'defaults-v1', auto_rollback: true, mode: 'image_and_data', service_modes: { worker: 'off' },
    data_loss_consent: true, backup_plan_id: 'db-backup', backup_plan_fingerprint: 'scope-v1',
    backup_source_ids: ['data', 'definition'], restore_source_ids: ['data'],
  } }] }))
})
