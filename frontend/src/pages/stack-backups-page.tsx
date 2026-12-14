import { Link, useParams } from 'react-router-dom'
import { AsyncState } from '@/components/async-state'
import { useApi } from '@/hooks/use-api'
import { getStackBackups } from '@/lib/backup-api'
import { BackupPanel, BackupStatus, buttonClass, primaryClass } from './backups/backup-primitives'
import { CoverageToggle } from './backups/coverage-toggle'
import { SourceLabel } from './backups/source-label'
import { sourceCoverage } from './backups/source-coverage'
import { UpdateProtectionPanel } from './backups/update-protection-panel'

export function StackBackupsPage() {
  const { stackId = '' } = useParams()
  const state = useApi((signal) => getStackBackups(stackId, signal), [stackId])
  const data = state.data
  return (
    <div className="space-y-4">
      <UpdateProtectionPanel key={stackId} stackId={stackId} plans={data?.plans ?? []}
        destinations={data?.destinations ?? []} refreshPlans={state.refetch} />
      <BackupPanel
        title="Backup coverage"
        actions={
          <>
            <Link className={primaryClass} to={`/backups?view=plans&stack=${encodeURIComponent(stackId)}`}>
              Manage backup plans
            </Link>
            <Link className={buttonClass} to="/backups?view=recovery">
              Recover data
            </Link>
          </>
        }
      >
        <p className="mb-4 text-sm leading-6 text-[var(--muted)]">
          Coverage includes paths inside selected directories. Check Backups for successful copies and restore tests.
          Ignoring a source hides its coverage gap. It does not exclude data from backup plans.
        </p>
        <AsyncState
          loading={state.loading}
          error={state.error}
          hasData={data !== null}
          isEmpty={data?.sources.length === 0}
          loadingLabel="Discovering stack backup sources…"
          emptyMessage="No selectable backup sources found."
          onRetry={state.refetch}
          loadingFallback={<p className="text-sm text-[var(--muted)]">Discovering sources…</p>}
        >
          <div className="space-y-3">
            {data?.sources.map((source) => {
              const { selected, state: status } = sourceCoverage(source, data.plans, data.coverage?.[source.id])
              return (
                <div key={source.id} className="rounded-md border border-[var(--panel-border)] p-3">
                  <div className="flex flex-wrap items-start justify-between gap-2 text-sm text-[var(--text)]">
                    <SourceLabel source={source} />
                    <BackupStatus value={status} />
                  </div>
                  {status === 'source_changed' && (
                    <p className="mt-2 text-xs text-[var(--warning)]">
                      The mount identity changed. Re-select this source in the plan before the next capture.
                    </p>
                  )}
                  {status === 'partial' && (
                    <p className="mt-2 text-xs text-[var(--warning)]">
                      Review the selected path and exclusions. The plan may cover only part of this source.
                    </p>
                  )}
                  {selected.map((selection) => (
                    <p key={`${selection.plan.id}:${selection.source.id}`} className="mt-2 break-all text-xs text-[var(--muted)]">
                      <Link
                        className="text-[var(--accent)] underline underline-offset-4"
                        to={`/backups?view=plans&plan=${encodeURIComponent(selection.plan.id)}`}
                      >
                        {selection.plan.name}
                      </Link>{' '}
                      {selection.inherited && <>via {selection.source.path} </>}
                      · {selection.plan.consistency === 'stop' ? 'Stop writers' : 'Live file capture'}
                      {selection.source.excludes?.length ? ` · Excluded: ${selection.source.excludes.join(', ')}` : ''}
                    </p>
                  ))}
                  {status !== 'configured' && status !== 'source_changed' && (
                    <div className="mt-2">
                      <CoverageToggle source={source} ignored={status === 'ignored'} refresh={state.refetch} />
                    </div>
                  )}
                </div>
              )
            })}
          </div>
        </AsyncState>
      </BackupPanel>
      <p className="text-xs leading-5 text-[var(--muted)]">
        Container writable layers and image layers are outside this selection. Repository integrity checks and isolated
        restore tests are tracked separately for each destination.
      </p>
    </div>
  )
}
