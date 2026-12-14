import type { BackupPlan, BackupSource, BackupSourceCoverage } from '@/lib/backup-api'

export function sourceCoverage(source: BackupSource, plans: BackupPlan[], coverage?: BackupSourceCoverage) {
  const selected = plans.flatMap((plan) =>
    plan.sources.flatMap((item) => {
      const inherited = coverage?.inherited?.find((parent) => parent.plan_id === plan.id && parent.source_id === item.id)
      const shared = source.kind === 'service_mount' && item.kind === 'service_mount' && source.path && item.path === source.path
      if (item.id !== source.id && !shared && !inherited) return []
      return [{ plan, source: item, inherited }]
    }),
  )
  const active = selected.filter(
    ({ plan }) => plan.enabled && plan.destinations.some((destination) => destination.enabled),
  )
  const changed = active.some((item) => item.source.id === source.id && item.source.path !== source.path)
  const configured = active.some((item) => item.inherited ? !item.inherited.partial : item.source.path === source.path)
  let state = 'unconfigured'
  if (changed && source.kind !== 'managed_config') state = 'source_changed'
  else if (configured) state = 'configured'
  else if (coverage?.ignored) state = 'ignored'
  else if (active.length) state = 'partial'
  else if (selected.length) state = 'disabled'
  return { selected, state }
}
