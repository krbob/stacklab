import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { applyHosts, getHosts, previewHosts } from '@/lib/api-client'
import { HostsPage } from './hosts-page'

vi.mock('@/lib/api-client', () => ({ getHosts: vi.fn(), previewHosts: vi.fn(), applyHosts: vi.fn() }))

const initial = {
  current: '127.0.0.1 localhost\n192.0.2.1 s3.example.org # OVH\n',
  content: '', managed: '', movable: [2], exists: false, revision: 'start', writable: true, can_restore: false,
}
const preview = {
  current: '127.0.0.1 localhost\n# BEGIN STACKLAB\n192.0.2.1 s3.example.org # OVH\n# END STACKLAB\n',
  content: '192.0.2.1 s3.example.org # OVH\n', target: 'reviewed',
}

describe('Hosts', () => {
  beforeEach(() => {
    vi.resetAllMocks()
    vi.mocked(getHosts).mockResolvedValue(initial)
    vi.mocked(previewHosts).mockResolvedValue(preview)
    vi.mocked(applyHosts).mockResolvedValue(preview)
  })

  it('moves an existing entry only after review and confirms the exact preview', async () => {
    render(<MemoryRouter><HostsPage /></MemoryRouter>)
    fireEvent.click(await screen.findByRole('checkbox', { name: /s3.example.org/ }))
    fireEvent.click(screen.getByText(/Preview changes/))
    const save = await screen.findByText('Save and apply')
    const body = { move: [2], content: '', revision: 'start', restore: false }
    expect(previewHosts).toHaveBeenCalledWith(body)
    expect(applyHosts).not.toHaveBeenCalled()
    fireEvent.click(save)
    expect(await screen.findByText('Hosts configuration applied.')).toBeInTheDocument()
    expect(applyHosts).toHaveBeenCalledWith({ ...body, target: 'reviewed' })
  })

  it('keeps comments and aliases across editor modes and blocks apply without the helper', async () => {
    vi.mocked(getHosts).mockResolvedValue({ ...initial, writable: false })
    render(<MemoryRouter><HostsPage /></MemoryRouter>)
    fireEvent.click(await screen.findByText('Add entry'))
    fireEvent.change(screen.getByLabelText('IP address'), { target: { value: '2001:db8::1' } })
    fireEvent.change(screen.getByLabelText('Hostname and aliases'), { target: { value: 'nas.home nas' } })
    fireEvent.change(screen.getByLabelText('Comment'), { target: { value: 'storage' } })
    fireEvent.click(screen.getByText('Text'))
    expect(screen.getByLabelText('Managed hosts')).toHaveValue('2001:db8::1 nas.home nas # storage\n')
    fireEvent.click(screen.getByText('Table'))
    expect(screen.getByLabelText('Hostname and aliases')).toHaveValue('nas.home nas')
    fireEvent.click(screen.getByText('Preview changes'))
    expect(await screen.findByText('Save and apply')).toBeDisabled()
  })

  it('discards the previous preview on edit and shows stale version errors', async () => {
    vi.mocked(getHosts).mockResolvedValue({ ...initial, can_restore: true })
    vi.mocked(applyHosts).mockRejectedValue(new Error('File changed on disk'))
    render(<MemoryRouter><HostsPage /></MemoryRouter>)
    fireEvent.click(await screen.findByText('Preview previous version'))
    fireEvent.click(await screen.findByText('Back to editor'))
    expect(screen.queryByText('Restore previous version')).toBeNull()
    fireEvent.click(screen.getByText('Preview previous version'))
    fireEvent.click(await screen.findByText('Restore previous version'))
    await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('File changed on disk'))
    expect(applyHosts).toHaveBeenCalledWith({ move: [], restore: true, content: '', revision: 'start', target: 'reviewed' })
  })
})
