import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { getUpdateProtection, saveUpdateProtection, type BackupPlan, type UpdateProtectionPolicy } from '@/lib/backup-api'
import { UpdateProtectionPanel } from './update-protection-panel'
import { dataLossConsentLabel } from './update-protection-policy'

vi.mock('@/lib/backup-api', () => ({ getUpdateProtection: vi.fn(), saveUpdateProtection: vi.fn() }))

const policy: UpdateProtectionPolicy = {
  revision: 'stack-v1', defaults_revision: 'defaults-v1', defaults_mode: 'image', auto_rollback: true,
  mode: 'inherit', effective_mode: 'image', service_modes: {},
  effective_services: [
    { name: 'db', mode: 'image', readiness: 'healthy', blocked_reasons: [] },
    { name: 'web', mode: 'image', readiness: 'unknown', blocked_reasons: [] },
  ],
}
const plan: BackupPlan = {
  id: 'database', name: 'Database and configuration', enabled: true, consistency: 'stop',
  update_backup_fingerprint: 'scope-v1', staging_max_bytes: 1024, staging_ttl_hours: 24, stop_timeout_seconds: 300,
  sources: [
    { id: 'db-data', stack_id: 'demo', kind: 'service_mount', service: 'db', mount: '/data', path: 'db_data' },
    { id: 'web-cache', stack_id: 'demo', kind: 'service_mount', service: 'web', mount: '/cache', path: 'web_cache', excludes: ['downloads'] },
    { id: 'definition', stack_id: 'demo', kind: 'stack_definition', path: 'compose.yaml' },
  ], destinations: [],
}
const refreshPlans = vi.fn()

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(getUpdateProtection).mockResolvedValue(policy)
  vi.mocked(saveUpdateProtection).mockImplementation(async (_id, input) => ({ ...input, revision: 'stack-v2' }))
})

function show(plans = [plan]) {
  return render(<UpdateProtectionPanel stackId="demo" plans={plans} destinations={[]} refreshPlans={refreshPlans} />, { wrapper: MemoryRouter })
}

it('requires explicit source and data-loss approval, keeps the full backup plan and a narrower recovery group', async () => {
  show()
  fireEvent.change(await screen.findByRole('combobox', { name: 'Recovery for db' }), { target: { value: 'image_and_data' } })
  fireEvent.change(screen.getByRole('combobox', { name: 'Required backup before deployment' }), { target: { value: 'database' } })
  expect(screen.getByText('Readiness not confirmed')).toBeVisible()
  expect(screen.getByText(/Data recovery services: db/)).toBeVisible()
  expect(screen.getByRole('checkbox', { name: 'Restore web /cache' })).toBeDisabled()
  expect(screen.getByRole('checkbox', { name: 'Restore compose.yaml' })).toBeDisabled()
  const save = screen.getByRole('button', { name: 'Save update protection' })
  expect(save).toBeDisabled()
  fireEvent.click(screen.getByRole('checkbox', { name: 'Restore db /data' }))
  expect(save).toBeDisabled()
  fireEvent.click(screen.getByRole('checkbox', { name: dataLossConsentLabel }))
  expect(save).toBeEnabled()
  fireEvent.click(save)
  await waitFor(() => expect(saveUpdateProtection).toHaveBeenCalledWith('demo', {
    revision: 'stack-v1', defaults_revision: 'defaults-v1', mode: 'inherit', auto_rollback: false,
    service_modes: { db: 'image_and_data' }, data_loss_consent: true, restore_source_ids: ['db-data'],
    backup_plan_id: 'database', backup_plan_fingerprint: 'scope-v1', backup_source_ids: ['db-data', 'web-cache', 'definition'],
  }))
  expect(await screen.findByText('Saved')).toBeVisible()
})

it('withdraws consent when service scope changes and never makes a live plan eligible for data recovery', async () => {
  show([{ ...plan, id: 'live', name: 'Live backup', consistency: 'files' }, plan])
  fireEvent.change(await screen.findByRole('combobox', { name: 'Recovery after a failed update' }), { target: { value: 'image_and_data' } })
  fireEvent.change(screen.getByRole('combobox', { name: 'Required backup before deployment' }), { target: { value: 'live' } })
  expect(screen.getByRole('checkbox', { name: 'Restore db /data' })).toBeDisabled()
  fireEvent.click(screen.getByRole('checkbox', { name: dataLossConsentLabel }))
  expect(screen.getByRole('button', { name: 'Save update protection' })).toBeDisabled()
  fireEvent.change(screen.getByRole('combobox', { name: 'Required backup before deployment' }), { target: { value: 'database' } })
  expect(screen.getByRole('checkbox', { name: dataLossConsentLabel })).not.toBeChecked()
  fireEvent.click(screen.getByRole('checkbox', { name: 'Restore db /data' }))
  fireEvent.click(screen.getByRole('checkbox', { name: dataLossConsentLabel }))
  expect(screen.getByRole('button', { name: 'Save update protection' })).toBeEnabled()
  fireEvent.change(screen.getByRole('combobox', { name: 'Recovery for web' }), { target: { value: 'image' } })
  expect(screen.getByRole('checkbox', { name: dataLossConsentLabel })).not.toBeChecked()
  expect(screen.getByRole('button', { name: 'Save update protection' })).toBeDisabled()
  expect(saveUpdateProtection).not.toHaveBeenCalled()
})

it('requires fresh consent when a changed plan arrives after the policy was loaded', async () => {
  vi.mocked(getUpdateProtection).mockResolvedValue({ ...policy, mode: 'image_and_data', effective_services: [],
    backup_plan_id: plan.id, backup_plan_fingerprint: 'old-scope', backup_source_ids: ['db-data'],
    restore_source_ids: ['db-data'], data_loss_consent: true,
  })
  const view = show([])
  expect(await screen.findByRole('button', { name: 'Save update protection' })).toBeDisabled()
  view.rerender(<UpdateProtectionPanel stackId="demo" plans={[plan]} destinations={[]} refreshPlans={refreshPlans} />)
  expect(screen.getByRole('checkbox', { name: dataLossConsentLabel })).not.toBeChecked()
  expect(screen.getByText(/The plan has changed/)).toBeVisible()
  expect(screen.getByRole('button', { name: 'Save update protection' })).toBeDisabled()
  fireEvent.click(screen.getByRole('checkbox', { name: dataLossConsentLabel }))
  fireEvent.click(screen.getByRole('button', { name: 'Save update protection' }))
  await waitFor(() => expect(saveUpdateProtection).toHaveBeenCalledWith('demo', expect.objectContaining({
    defaults_revision: 'defaults-v1', backup_plan_fingerprint: 'scope-v1', data_loss_consent: true,
    backup_source_ids: ['db-data', 'web-cache', 'definition'], restore_source_ids: ['db-data'],
  })))
})
