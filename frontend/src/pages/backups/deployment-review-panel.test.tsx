import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { reviewDeployment, acceptDeployment, type DeploymentReview } from '@/lib/backup-api'
import { DeploymentReviewPanel } from './deployment-review-panel'

vi.mock('@/lib/backup-api', () => ({ reviewDeployment: vi.fn(), acceptDeployment: vi.fn() }))

const ready: DeploymentReview = {
  status: 'ready', revision: 'snapshot', manual_only: true,
  services: [{ name: 'worker', status: 'digest', digest: 'sha256:example', environment_keys: ['PROCESSOR'] },
    { name: 'db', status: 'unchanged' }],
}
const accepted = vi.fn()
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(reviewDeployment).mockResolvedValue(ready)
  vi.mocked(acceptDeployment).mockResolvedValue({ ...ready, status: 'accepted' })
})

function show() {
  render(<DeploymentReviewPanel stackId="demo" disabled={false} onPending={vi.fn()} onAccepted={accepted} />, { wrapper: MemoryRouter })
  fireEvent.click(screen.getByRole('button', { name: 'Review deployment' }))
}

it('shows per-service changes and submits the reviewed snapshot only on acceptance', async () => {
  show()
  expect(await screen.findByText(/PROCESSOR/)).toBeVisible()
  expect(screen.getByText('Unchanged')).toBeVisible()
  expect(screen.getByText('sha256:example')).toBeVisible()
  expect(acceptDeployment).not.toHaveBeenCalled()
  fireEvent.click(screen.getByRole('button', { name: 'Accept current deployment' }))
  expect(await screen.findByText(/Deployment accepted/)).toBeVisible()
  expect(acceptDeployment).toHaveBeenCalledWith('demo', 'snapshot')
  expect(accepted).toHaveBeenCalledOnce()
  expect(screen.queryByText('Accept current deployment')).not.toBeInTheDocument()
})

it('clears stale approvals and allows another read-only review', async () => {
  vi.mocked(acceptDeployment).mockRejectedValueOnce(new Error('Deployment changed'))
  show()
  fireEvent.click(await screen.findByText('Accept current deployment'))
  expect(await screen.findByRole('alert')).toHaveTextContent('Deployment changed')
  expect(screen.queryByText('Accept current deployment')).not.toBeInTheDocument()
  vi.mocked(reviewDeployment).mockResolvedValueOnce({ status: 'blocked', manual_only: false, services: [], reason: 'Missing evidence' })
  fireEvent.click(screen.getByText('Review deployment'))
  expect(await screen.findByText('Missing evidence')).toBeVisible()
  expect(screen.queryByText('Accept current deployment')).not.toBeInTheDocument()
  expect(accepted).not.toHaveBeenCalled()
})

it('disables the action until verification completes', async () => {
  vi.mocked(reviewDeployment).mockImplementation(() => new Promise(() => {}))
  show()
  await waitFor(() => expect(screen.getByText('Checking services…')).toBeDisabled())
})
