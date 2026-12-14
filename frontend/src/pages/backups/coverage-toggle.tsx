import { useState } from 'react'
import { setBackupCoverageIgnored, type BackupSource } from '@/lib/backup-api'
import { BackupError, buttonClass } from './backup-primitives'

export function CoverageToggle({ source, ignored, refresh }: {
  source: BackupSource
  ignored: boolean
  refresh: () => void
}) {
  const [pending, setPending] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function toggle() {
    setPending(true)
    setError(null)
    try {
      await setBackupCoverageIgnored({
        stack_id: source.stack_id,
        source_id: source.id,
        path: source.path,
        ignored: !ignored,
      })
      refresh()
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'Could not save coverage preference.')
    } finally {
      setPending(false)
    }
  }

  return (
    <div className="space-y-2">
      <button type="button" className={buttonClass} disabled={pending} onClick={toggle}>
        {pending ? 'Saving…' : ignored ? 'Resume monitoring' : 'Ignore in coverage'}
      </button>
      <BackupError error={error} />
    </div>
  )
}
