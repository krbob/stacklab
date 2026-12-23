import { checkGitSync, clearGitSync } from '@/hooks/use-git-sync'
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { createMemoryRouter, RouterProvider } from 'react-router-dom'
import { StrictMode } from 'react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { ConfigRemotePage } from './config-remote-page'
import type { GitIncomingDiffResponse, GitIncomingResponse, GitPullReceipt } from '@/lib/api-types'
import * as api from '@/lib/api-client'

vi.mock('@/lib/api-client', () => ({ getGitReconcile: vi.fn(), discardGitReconcile: vi.fn(), checkGitIncoming: vi.fn(), getGitIncomingDiff: vi.fn(), getStacks: vi.fn(), invokeAction: vi.fn(), pullGitWorkspace: vi.fn() }))
vi.mock('@/hooks/use-job-stream', () => ({ useJobStream: () => ({ state: 'running', events: [] }) }))
vi.mock('@/components/progress-panel', () => ({ ProgressPanel: ({ jobId }: { jobId: string }) => <div>Job progress: {jobId}</div> }))

const incoming: GitIncomingResponse = {
  available: true, branch: 'main', upstream_name: 'origin/main', head_commit: 'a'.repeat(40), target_commit: 'b'.repeat(40),
  ahead_count: 0, behind_count: 1, checked_at: '2026-11-21T12:00:00Z', can_pull: true, expected_state: 'review-token',
  files: [{ path: 'config/demo/app.conf', status: 'M', stack_id: 'demo', managed: true }, { path: 'README.md', status: 'M', stack_id: null, managed: false }],
}
const receipt: GitPullReceipt = { branch: 'main', base_commit: incoming.head_commit, head_commit: incoming.target_commit, downloaded_at: incoming.checked_at, files: incoming.files }
const current = { ...incoming, behind_count: 0, can_pull: false, blocked_reason: 'up_to_date', files: [], last_pull: receipt }
const oldDraft = {
  id: 'old', revision: 1, expected_state: 'previous-review', branch: 'main', created_at: incoming.checked_at,
  local_commit: 'c'.repeat(40), remote_commit: 'd'.repeat(40), ready: false, applied: false,
  files: incoming.files, conflicts: [{ path: incoming.files[0].path, resolved: false }],
}

function router() { return createMemoryRouter([{ path: '*', element: <ConfigRemotePage /> }]) }
async function page() {
  render(<RouterProvider router={router()} />)
  await waitFor(() => expect(screen.getByRole('button', { name: 'Check remote' })).toBeEnabled())
}

describe('Remote configuration updates', () => {
  beforeEach(() => {
    clearGitSync()
    vi.resetAllMocks()
    vi.mocked(api.getGitReconcile).mockResolvedValue({ draft: null })
    vi.mocked(api.checkGitIncoming).mockResolvedValue(incoming)
    vi.mocked(api.getGitIncomingDiff).mockResolvedValue({ path: incoming.files[0].path, diff: '-old\n+new', truncated: false })
    vi.mocked(api.getStacks).mockResolvedValue({ items: [{ id: 'demo', runtime_state: 'running', config_state: 'in_sync', activity_state: 'idle' }] } as Awaited<ReturnType<typeof api.getStacks>>)
    vi.mocked(api.pullGitWorkspace).mockResolvedValue({ updated: true, receipt })
    vi.mocked(api.invokeAction).mockResolvedValue({ job: { id: 'job-reload' } } as Awaited<ReturnType<typeof api.invokeAction>>)
  })

  it('finishes the initial check before reading the draft even with cached results and StrictMode replay', async () => {
    await checkGitSync()
    let finishCheck!: (result: GitIncomingResponse) => void
    let finishDraft!: (result: { draft: null }) => void
    vi.mocked(api.checkGitIncoming).mockClear().mockImplementationOnce(() => new Promise((resolve) => { finishCheck = resolve }))
    vi.mocked(api.getGitReconcile).mockImplementationOnce(() => new Promise((resolve) => { finishDraft = resolve }))
    render(<StrictMode><RouterProvider router={router()} /></StrictMode>)
    await waitFor(() => expect(api.checkGitIncoming).toHaveBeenCalledTimes(1))
    expect(api.getGitReconcile).not.toHaveBeenCalled()
    await act(async () => finishCheck(incoming))
    expect(api.getGitReconcile).toHaveBeenCalledTimes(1)
    expect(screen.getByRole('button', { name: 'Check remote' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Download reviewed changes' })).toBeDisabled()
    await act(async () => finishDraft({ draft: null }))
    expect(screen.getByRole('button', { name: 'Download reviewed changes' })).toBeEnabled()
  })

  it('keeps an obsolete draft separate from a fast-forward and the resulting up-to-date checkout', async () => {
    vi.mocked(api.getGitReconcile).mockResolvedValue({ draft: oldDraft })
    vi.mocked(api.checkGitIncoming).mockResolvedValueOnce(incoming).mockResolvedValue(current)
    await page()
    expect(await screen.findByText(/download the reviewed changes without resolving this draft/i)).toBeInTheDocument()
    expect(screen.queryByText(/1 unresolved conflict/)).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Review and apply merge' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Download reviewed changes' }))
    fireEvent.click(screen.getByRole('button', { name: 'Download configuration' }))
    expect(await screen.findByText(/no merge is needed/i)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Discard draft' })).toBeEnabled()
    expect(api.discardGitReconcile).not.toHaveBeenCalled()
  })

  it('allows draft recovery after a failed check without trusting cached results', async () => {
    await checkGitSync()
    vi.mocked(api.checkGitIncoming).mockRejectedValue(new Error('Another Git operation is in progress.'))
    vi.mocked(api.getGitReconcile).mockResolvedValue({ draft: { ...oldDraft, expected_state: incoming.expected_state, ready: true } })
    await page()
    expect(await screen.findByRole('button', { name: 'Discard draft' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Reload draft' })).toBeEnabled()
    expect(screen.getByRole('button', { name: 'Download reviewed changes' })).toBeDisabled()
    expect(screen.queryByRole('button', { name: 'Review and apply merge' })).not.toBeInTheDocument()
    expect(screen.queryByText(/download the reviewed changes without resolving this draft/i)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Discard draft' }))
    expect(api.discardGitReconcile).not.toHaveBeenCalled()
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Discard draft' }))
    await waitFor(() => expect(api.discardGitReconcile).toHaveBeenCalledWith({ id: 'old', revision: 1 }))
  })

  it('reviews external files, downloads only after confirmation, then explicitly reloads a stack', async () => {
    await page()
    fireEvent.click(await screen.findByRole('button', { name: /config\/demo\/app.conf/ }))
    expect(await screen.findByText('+new')).toBeInTheDocument()
    expect(api.getGitIncomingDiff).toHaveBeenCalledWith('config/demo/app.conf', 'review-token')
    expect(screen.getByText('Other repository file')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Download reviewed changes' }))
    expect(api.pullGitWorkspace).not.toHaveBeenCalled()
    const dialog = screen.getByRole('dialog')
    expect(within(dialog).getByText('README.md')).toBeInTheDocument()
    vi.mocked(api.checkGitIncoming).mockResolvedValue(current)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Download configuration' }))
    const reload = await screen.findByRole('button', { name: 'Reload configuration' })
    await waitFor(() => expect(reload).toBeEnabled())
    expect(api.pullGitWorkspace).toHaveBeenCalledWith('review-token')
    expect(api.invokeAction).not.toHaveBeenCalled()
    fireEvent.click(reload)
    expect(screen.getByRole('dialog')).toHaveTextContent('Running services will be interrupted')
    fireEvent.click(screen.getByRole('button', { name: 'Apply configuration' }))
    await waitFor(() => expect(api.invokeAction).toHaveBeenCalledWith('demo', 'recreate'))
    expect(await screen.findByText('Job progress: job-reload')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Reload configuration' })).toBeDisabled()
  })

  it.each(['local_changes', 'diverged', 'checkout_conflict'])('shows why %s blocks downloading', async (blocked) => {
    vi.mocked(api.checkGitIncoming).mockResolvedValue({ ...incoming, can_pull: false, blocked_reason: blocked })
    await page()
    expect(await screen.findByRole('button', { name: 'Download reviewed changes' })).toBeDisabled()
    expect(api.pullGitWorkspace).not.toHaveBeenCalled()
    if (blocked === 'checkout_conflict') expect(screen.getByText(/Git cannot safely update one or more incoming paths/)).toBeInTheDocument()
  })

  it('allows a safe download with unrelated runtime files and local edits', async () => {
    vi.mocked(api.checkGitIncoming).mockResolvedValue({ ...incoming, local_changes: 491 })
    await page()
    const download = await screen.findByRole('button', { name: 'Download reviewed changes' })
    expect(download).toBeEnabled()
    expect(screen.getByText(/491 uncommitted files.*Unrelated local files and edits will be preserved/)).toBeInTheDocument()
    fireEvent.click(download)
    expect(api.pullGitWorkspace).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Download configuration' }))
    await waitFor(() => expect(api.pullGitWorkspace).toHaveBeenCalledWith('review-token'))
  })

  it('keeps the review and error after a rejected download without starting containers', async () => {
    vi.mocked(api.pullGitWorkspace).mockRejectedValue(new Error('The branch or reviewed commits changed.'))
    await page()
    fireEvent.click(await screen.findByRole('button', { name: 'Download reviewed changes' }))
    fireEvent.click(screen.getByRole('button', { name: 'Download configuration' }))
    expect(await screen.findByText('The branch or reviewed commits changed.')).toBeInTheDocument()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(api.invokeAction).not.toHaveBeenCalled()
  })

  it('disables a previously valid download when a new remote check fails', async () => {
    await page()
    expect(await screen.findByRole('button', { name: 'Download reviewed changes' })).toBeEnabled()
    vi.mocked(api.checkGitIncoming).mockRejectedValue(new Error('Remote unavailable'))
    fireEvent.click(screen.getByRole('button', { name: 'Check remote' }))
    expect(await screen.findByText(/Remote unavailable/)).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Download reviewed changes' })).toBeDisabled()
  })

  it('restores download history on page entry and uses Deploy for a newly defined stack', async () => {
    vi.mocked(api.checkGitIncoming).mockResolvedValue(current)
    vi.mocked(api.getStacks).mockResolvedValue({ items: [{ id: 'demo', runtime_state: 'defined', config_state: 'unknown', activity_state: 'idle' }] } as Awaited<ReturnType<typeof api.getStacks>>)
    await page()
    fireEvent.click(await screen.findByRole('button', { name: 'Deploy configuration' }))
    fireEvent.click(screen.getByRole('button', { name: 'Apply configuration' }))
    await waitFor(() => expect(api.invokeAction).toHaveBeenCalledWith('demo', 'up'))
    expect(api.pullGitWorkspace).not.toHaveBeenCalled()
  })

  it('discards a late diff response when the reviewed version is refreshed', async () => {
    let resolve!: (value: GitIncomingDiffResponse) => void
    vi.mocked(api.getGitIncomingDiff).mockReturnValue(new Promise((done) => { resolve = done }))
    await page()
    fireEvent.click(await screen.findByRole('button', { name: /config\/demo\/app.conf/ }))
    fireEvent.click(screen.getByRole('button', { name: 'Check remote' }))
    await waitFor(() => expect(api.checkGitIncoming).toHaveBeenCalledTimes(2))
    await act(async () => resolve({ path: 'config/demo/app.conf', diff: '+old remote version', truncated: false }))
    expect(screen.queryByText('+old remote version')).not.toBeInTheDocument()
  })
})
