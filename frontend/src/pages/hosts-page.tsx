import { useState } from 'react'
import { Link } from 'react-router-dom'
import { Plus, Trash2 } from 'lucide-react'
import { DiffView } from '@/components/diff-view'
import { PageHeader } from '@/components/page-header'
import { useApi } from '@/hooks/use-api'
import { applyHosts, getHosts, previewHosts } from '@/lib/api-client'
import type { HostsPreview, HostsRequest, HostsState } from '@/lib/api-types'

const panel = 'min-w-0 space-y-4 rounded-lg border border-[var(--panel-border)] bg-[var(--panel)] p-4 sm:p-5'
const button = 'rounded-md border border-[var(--panel-border)] px-3 py-2 text-sm hover:text-[var(--accent)] aria-pressed:border-[var(--accent)] aria-pressed:text-[var(--accent)] disabled:opacity-40'
const primary = 'rounded-md bg-[var(--accent)] px-4 py-2 text-sm font-semibold text-black disabled:opacity-40'
const input = 'min-w-0 w-full rounded-md border border-[var(--panel-border)] bg-black/10 p-2 font-mono text-sm'
const hint = 'text-sm text-[var(--muted)]'

export function HostsPage() {
  const { data, error, loading, refetch } = useApi(getHosts)
  const [message, setMessage] = useState('')
  return (
    <div className="flex flex-col gap-4">
      <section className={panel}>
        <PageHeader kicker="Host" title="Hosts" actions={<Link className={button} to="/host">Back to Host</Link>}
          meta="These mappings affect name resolution on this server. Containers and other devices use their own settings." />
      </section>
      {message && <p role="status" className="text-sm text-[var(--ok)]">{message}</p>}
      {loading ? <p role="status">Loading /etc/hosts…</p> : error ? (
        <div role="alert" className={panel}>{error.message} <button className={button} onClick={refetch}>Retry</button></div>
      ) : data && <HostsEditor state={data} reload={(result) => { setMessage(result); refetch() }} />}
    </div>
  )
}

function rowsOf(content: string) {
  if (!content) return []
  return content.replace(/\n$/, '').split('\n').map((raw) => {
    const [, ip, names, comment] = /^\s*([^#\s]*)\s*([^#]*?)(?:\s*#\s*(.*))?$/.exec(raw.trim()) ?? []
    return { raw, ip: ip ?? '', names: names ?? '', comment: comment ?? '' }
  })
}

type Row = ReturnType<typeof rowsOf>[number]

function HostsTable({ rows, update }: { rows: Row[], update: (rows: Row[]) => void }) {
  function edit(index: number, field: 'ip' | 'names' | 'comment', value: string) {
    const row = { ...rows[index], [field]: value }
    row.raw = [row.ip.trim(), row.names.trim(), row.comment ? `# ${row.comment}` : ''].filter(Boolean).join(' ')
    update(rows.map((item, i) => i === index ? row : item))
  }
  const fields = [['ip', 'IP address'], ['names', 'Hostname and aliases'], ['comment', 'Comment']] as const
  return (
    <div className="space-y-2">
      {rows.map((row, i) => (
        <div key={i} className="grid items-end gap-2 rounded-md border border-[var(--panel-border)] p-2 md:grid-cols-[1fr_1.6fr_1fr_auto] md:border-0 md:p-0">
          {fields.map(([name, label]) => (
            <label key={name} className="min-w-0 text-xs text-[var(--muted)]">
              <span className={i ? 'md:sr-only' : ''}>{label}</span>
              <input className={input + " text-[var(--text)]"} value={row[name]} onChange={(e) => edit(i, name, e.target.value)} />
            </label>
          ))}
          <button className={button} aria-label={`Remove line ${i + 1}`} onClick={() => update(rows.filter((_, n) => n !== i))}><Trash2 size={16} /></button>
        </div>
      ))}
      <button className={button} onClick={() => update([...rows, { raw: '', ip: '', names: '', comment: '' }])}>
        <Plus size={15} className="mr-1 inline" /> Add entry
      </button>
    </div>
  )
}

// Show a single replacement hunk, retaining the exact whitespace of each line.
function Changes({ path, before, after }: { path: string, before: string, after: string }) {
  if (before === after) return <p className={hint}>{path} is unchanged.</p>
  const oldLines = before.split('\n')
  const newLines = after.split('\n')
  let start = 0
  while (oldLines[start] === newLines[start]) start++
  while (oldLines.length > start && newLines.length > start && oldLines.at(-1) === newLines.at(-1)) {
    oldLines.pop()
    newLines.pop()
  }
  const diff = [`@@ line ${start + 1} @@`, ...oldLines.slice(start).map(line => '-' + line), ...newLines.slice(start).map(line => '+' + line)]
  return <div className="space-y-2"><h3 className="font-mono text-sm">{path}</h3>
    <div className="max-h-80 overflow-auto whitespace-pre"><DiffView diff={diff.join('\n')} /></div></div>
}

function HostsEditor({ state, reload }: { state: HostsState, reload: (message: string) => void }) {
  const [content, setContent] = useState(state.content)
  const [rows, setRows] = useState<Row[] | null>(() => state.content.length > 8192 ? null : rowsOf(state.content))
  const [move, setMove] = useState<number[]>([])
  const [review, setReview] = useState<{ request: HostsRequest, preview: HostsPreview } | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState('')
  const movable = new Set(state.movable)
  const changed = review && (review.preview.current !== state.current || review.preview.content !== state.content || !state.exists)

  async function submit(action: 'preview' | 'restore' | 'apply') {
    setBusy(true)
    setError('')
    try {
      if (action === 'apply' && review) {
        await applyHosts({ ...review.request, target: review.preview.target })
        reload(review.request.restore ? 'Previous hosts file restored and configuration updated.' : 'Hosts configuration applied.')
      } else {
        const restore = action === 'restore'
        const request = { revision: state.revision, content: restore ? '' : content, move: restore ? [] : move, restore }
        setReview({ request, preview: await previewHosts(request) })
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : 'Hosts operation failed.')
      setReview(null)
    } finally {
      setBusy(false)
    }
  }

  return (
    <fieldset disabled={busy} className="min-w-0 space-y-4">
      {!state.writable && <p className={hint}>Preview only. Applying changes requires <code className="break-all">STACKLAB_HOSTS_HELPER_PATH</code> and the hosts sudoers rule on the server.</p>}
      {review ? (
        <section className={panel}>
          <h2 tabIndex={-1} ref={(heading) => { heading?.focus() }} className="font-semibold">{review.request.restore ? 'Review restore' : 'Review changes'}</h2>
          <Changes path="/etc/hosts" before={state.current} after={review.preview.current} />
          <Changes path="config/host/hosts" before={state.exists ? state.content : ''} after={review.preview.content} />
          {!state.exists && <p className={hint}>Stacklab will create config/host/hosts.</p>}
          {review.preview.current !== state.current && <p className={hint}>Stacklab will back up the current /etc/hosts before replacing it. This replaces the previous backup.</p>}
          <div className="flex flex-wrap gap-2">
            <button className={button} onClick={() => setReview(null)}>Back to editor</button>
            <button className={primary} disabled={!state.writable || !changed} onClick={() => submit('apply')}>
              {review.request.restore ? 'Restore previous version' : 'Save and apply'}
            </button>
          </div>
        </section>
      ) : (
        <>
          <section className={panel}>
            <div className="flex flex-wrap items-center justify-between gap-2">
              <h2 className="font-semibold">Managed entries</h2>
              <div className="flex gap-1">
                <button className={button} aria-pressed={rows !== null} onClick={() => setRows(rows ?? rowsOf(content))}>Table</button>
                <button className={button} aria-pressed={rows === null} onClick={() => setRows(null)}>Text</button>
              </div>
            </div>
            <p className={hint}>Edit <code>config/host/hosts</code> here. Applying replaces the Stacklab section in <code>/etc/hosts</code>. Leave out the section markers.</p>
            {state.content !== state.managed && <p className="text-sm text-[var(--warning)]">Saved configuration differs from the active section. Review both files before applying.</p>}
            {rows ? <HostsTable rows={rows} update={(next) => {
              setRows(next)
              setContent(next.map(row => row.raw + '\n').join(''))
            }} /> : <textarea aria-label="Managed hosts" className={input} rows={8} spellCheck={false} value={content}
              placeholder="192.0.2.10 storage.example.org storage" onChange={(e) => setContent(e.target.value)} />}
          </section>
          <section className={panel}>
            <h2 className="font-semibold">Current /etc/hosts</h2>
            <p className={hint}>Select existing entries to move into the managed section on apply. Unselected lines outside the section stay in place.</p>
            <div className="max-h-72 overflow-auto rounded-md border border-[var(--panel-border)] bg-black/10 p-3 font-mono text-xs leading-6">
              {state.current.split('\n').map((line, i) => (
                <label key={i} className="flex min-h-6 items-start gap-3 whitespace-pre-wrap [overflow-wrap:anywhere]">
                  {movable.has(i + 1) ? <input type="checkbox" className="mt-1.5 shrink-0" checked={move.includes(i + 1)} onChange={(e) =>
                    setMove(e.target.checked ? [...move, i + 1] : move.filter(n => n !== i + 1))} /> : <span className="w-3 shrink-0" />}
                  <span>{line}</span>
                </label>
              ))}
            </div>
          </section>
          {error && <p role="alert" className="text-sm text-[var(--danger)]">{error}</p>}
          <div className="flex flex-wrap gap-2">
            <button className={primary} onClick={() => submit('preview')}>Preview changes{move.length ? ` · Move ${move.length}` : ''}</button>
            <button className={button} onClick={() => reload('')}>Discard edits and reload</button>
            {state.can_restore && <button className={button} onClick={() => submit('restore')}>Preview previous version</button>}
          </div>
        </>
      )}
    </fieldset>
  )
}
