import { expect, it } from 'vitest'
import type { BackupPlan } from '@/lib/backup-api'
import { sourceCoverage } from './source-coverage'

const child = { id: 'db', kind: 'service_mount', path: '/srv/data/db' }
const parent = { id: 'root', kind: 'service_mount', path: '/srv/data' }
const plan: BackupPlan = {
  id: 'daily', name: 'Daily', enabled: true, consistency: 'files', sources: [parent],
  destinations: [{ destination_id: 'nas', enabled: true, schedule: { frequency: 'manual' }, retention: { daily: 7, weekly: 4, monthly: 12 } }],
  staging_max_bytes: 1024 ** 3, staging_ttl_hours: 24, stop_timeout_seconds: 300,
}
const match = { plan_id: plan.id, source_id: parent.id }
const coverage = { inherited: [match] }

it('requires an enabled assignment and honors parent exclusions', () => {
  expect(sourceCoverage(child, [plan], coverage).state).toBe('configured')
  expect(sourceCoverage(child, [{ ...plan, enabled: false }], coverage).state).toBe('disabled')
  expect(sourceCoverage(child, [{ ...plan, destinations: [] }], coverage).state).toBe('disabled')
  expect(sourceCoverage(child, [plan], { inherited: [{ ...match, partial: true }] }).state).toBe('partial')
  expect(sourceCoverage(child, [plan], { inherited: [{ ...match, plan_id: 'another' }] }).state).toBe('unconfigured')
})

it('preserves active coverage and changed mount warnings over a saved preference', () => {
  const ignored = { ...coverage, ignored: true }
  expect(sourceCoverage(child, [], ignored).state).toBe('ignored')
  expect(sourceCoverage(child, [plan], ignored).state).toBe('configured')
  const changed = { ...plan, sources: [parent, { ...child, path: '/previous' }] }
  expect(sourceCoverage(child, [changed], ignored).state).toBe('source_changed')
})
