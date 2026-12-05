import { fireEvent, render as renderComponent, screen, waitFor, within } from '@testing-library/react'
import type { ReactElement } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { MaintenancePage } from './maintenance-page'
import type { StackListResponse } from '@/lib/api-types'

const mockUpdateStacksMaintenance = vi.fn()
const mockRunMaintenancePrune = vi.fn()
const mockUseApi = vi.fn()
const mockUseJobStream = vi.fn()
const mockPruneRefetch = vi.fn()
const mockAuditRefetch = vi.fn()
const mockStacksRefetch = vi.fn()

const render = (ui: ReactElement) => renderComponent(ui, { wrapper: MemoryRouter })
vi.mock('./backups/update-protection-overview', () => ({ UpdateProtectionOverview: () => <div>Recovery settings overview</div> }))

let stacksStateOverride: {
  data: StackListResponse | null
  error: Error | null
  loading: boolean
} | null = null

let auditStateOverride: {
  data: unknown
  error: Error | null
  loading: boolean
} | null = null

vi.mock('@/lib/api-client', () => ({
  getGlobalAudit: vi.fn(),
  getStacks: vi.fn(),
  updateStacksMaintenance: (...args: unknown[]) => mockUpdateStacksMaintenance(...args),
  getMaintenanceImages: vi.fn(),
  getMaintenancePrunePreview: vi.fn(),
  runMaintenancePrune: (...args: unknown[]) => mockRunMaintenancePrune(...args),
}))

vi.mock('@/hooks/use-api', () => ({
  useApi: (...args: unknown[]) => mockUseApi(...args),
}))

vi.mock('@/hooks/use-job-stream', () => ({
  useJobStream: (...args: unknown[]) => mockUseJobStream(...args),
}))

const stacksData: StackListResponse = {
  items: [
    {
      id: 'builder',
      name: 'builder',
      created_at: '2026-07-09T08:00:00Z',
      updated_at: '2026-07-09T08:00:00Z',
      metadata: null,
      display_state: 'defined',
      runtime_state: 'defined',
      config_state: 'unknown',
      activity_state: 'idle',
      health_summary: {
        healthy_container_count: 0,
        unhealthy_container_count: 0,
        unknown_health_container_count: 0,
      },
      service_count: { defined: 1, running: 0 },
      last_action: null,
      stats: null,
      updates: null,
    },
    {
      id: 'demo',
      name: 'demo',
      created_at: '2026-07-09T08:00:00Z',
      updated_at: '2026-07-09T08:00:00Z',
      metadata: null,
      display_state: 'running',
      runtime_state: 'running',
      config_state: 'in_sync',
      activity_state: 'idle',
      health_summary: {
        healthy_container_count: 1,
        unhealthy_container_count: 0,
        unknown_health_container_count: 0,
      },
      service_count: { defined: 1, running: 1 },
      last_action: null,
      stats: null,
      updates: null,
    },
  ],
  summary: {
    stack_count: 2,
    defined_count: 1,
    running_count: 1,
    stopped_count: 0,
    error_count: 0,
    orphaned_count: 0,
    container_count: { running: 1, total: 1 },
  },
}

const maintenanceAuditData = {
  items: [
    {
      id: 'audit-update',
      stack_id: null,
      job_id: 'job-update-history',
      action: 'update_stacks',
      requested_by: 'local',
      result: 'succeeded',
      requested_at: '2026-07-11T10:00:00Z',
      finished_at: '2026-07-11T10:01:00Z',
      duration_ms: 60_000,
    },
    {
      id: 'audit-prune',
      stack_id: null,
      job_id: 'job-prune-history',
      action: 'prune',
      requested_by: 'local',
      result: 'failed',
      requested_at: '2026-07-10T10:00:00Z',
      finished_at: '2026-07-10T10:00:10Z',
      duration_ms: 10_000,
    },
    {
      id: 'audit-login',
      stack_id: null,
      job_id: null,
      action: 'login',
      requested_by: 'local',
      result: 'succeeded',
      requested_at: '2026-07-09T10:00:00Z',
      finished_at: '2026-07-09T10:00:00Z',
      duration_ms: 1,
    },
  ],
  next_cursor: null,
}

function confirmStackUpdate() {
  fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Start update' }))
}

describe('MaintenancePage', () => {
  beforeEach(() => {
    mockUseApi.mockReset()
    mockUseJobStream.mockReset()
    mockUpdateStacksMaintenance.mockReset()
    mockRunMaintenancePrune.mockReset()
    mockPruneRefetch.mockReset()
    mockAuditRefetch.mockReset()
    mockStacksRefetch.mockReset()
    stacksStateOverride = null
    auditStateOverride = null

    mockUseApi.mockImplementation((factory?: unknown) => {
      const source = String(factory ?? '')

      if (source.includes('getStacks')) {
        if (stacksStateOverride) {
          return {
            ...stacksStateOverride,
            refetch: mockStacksRefetch,
          }
        }

        return {
          data: stacksData,
          error: null,
          loading: false,
          refetch: mockStacksRefetch,
        }
      }

      if (source.includes('getGlobalAudit')) {
        if (auditStateOverride) {
          return {
            ...auditStateOverride,
            refetch: mockAuditRefetch,
          }
        }

        return {
          data: maintenanceAuditData,
          error: null,
          loading: false,
          refetch: mockAuditRefetch,
        }
      }

      if (source.includes('getMaintenanceImages')) {
        return {
          data: { items: [] },
          error: null,
          loading: false,
          refetch: vi.fn(),
        }
      }

      if (source.includes('getMaintenancePrunePreview')) {
        return {
          data: {
            preview: {
              images: { count: 2, reclaimable_bytes: 1024 },
              build_cache: { count: 1, reclaimable_bytes: 2048 },
              stopped_containers: { count: 0, reclaimable_bytes: 0 },
              volumes: { count: 0, reclaimable_bytes: 0 },
              total_reclaimable_bytes: 3072,
            },
          },
          error: null,
          loading: false,
          updatedAt: 1,
          refetch: mockPruneRefetch,
        }
      }

      return {
        data: {
          items: [],
        },
        error: null,
        loading: false,
        refetch: vi.fn(),
      }
    })
    mockUseJobStream.mockImplementation(({ jobId }: { jobId: string | null }) => (
      jobId
        ? {
            events: [
              {
                job_id: jobId,
                stack_id: null,
                action: 'update_stacks',
                state: 'running',
                event: 'job_step_started',
                message: 'Starting pull for demo.',
                data: null,
                step: { index: 1, total: 2, action: 'pull', target_stack_id: 'demo' },
                timestamp: '2026-04-04T16:00:00Z',
              },
            ],
            state: 'running',
            clear: vi.fn(),
          }
        : {
            events: [],
            state: null,
            clear: vi.fn(),
          }
    ))
  })

  it('shows a stack-list failure with Retry instead of a false zero-stack scope', () => {
    stacksStateOverride = {
      data: null,
      error: new Error('stack endpoint unavailable'),
      loading: false,
    }

    render(<MaintenancePage />)

    expect(screen.getByRole('alert')).toHaveTextContent(
      'Failed to load stacks: stack endpoint unavailable',
    )
    expect(screen.queryByText('All stacks (0)')).not.toBeInTheDocument()
    expect(screen.queryByText('0 stacks in scope')).not.toBeInTheDocument()
    expect(screen.getByTestId('maintenance-start')).toBeDisabled()

    fireEvent.click(screen.getByRole('button', { name: 'Retry stack list' }))
    expect(mockStacksRefetch).toHaveBeenCalledTimes(1)
  })

  it('shows stack loading without presenting an empty scope', () => {
    stacksStateOverride = {
      data: null,
      error: null,
      loading: true,
    }

    render(<MaintenancePage />)

    expect(screen.getByRole('status')).toHaveTextContent('Loading stack update scope.')
    expect(screen.getByTestId('maintenance-stacks-loading')).toBeInTheDocument()
    expect(screen.queryByText('All stacks (0)')).not.toBeInTheDocument()
    expect(screen.queryByText('0 stacks in scope')).not.toBeInTheDocument()
  })

  it('shows an empty scope only after a successful stack-list response', () => {
    stacksStateOverride = {
      data: {
        ...stacksData,
        items: [],
        summary: {
          ...stacksData.summary,
          stack_count: 0,
        },
      },
      error: null,
      loading: false,
    }

    render(<MaintenancePage />)

    expect(screen.getByText('No stacks available to update.')).toBeInTheDocument()
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    expect(screen.queryByText('All stacks (0)')).not.toBeInTheDocument()
    expect(screen.getByTestId('maintenance-start')).toBeDisabled()
  })

  it('starts selected-stack maintenance and renders step progress', async () => {
    mockUpdateStacksMaintenance.mockResolvedValue({
      job: { id: 'job_maint_123', stack_id: null, action: 'update_stacks', state: 'running' },
    })

    render(<MaintenancePage />)

    fireEvent.click(screen.getByLabelText('Selected stacks'))
    fireEvent.click(screen.getByLabelText(/demo/))
    fireEvent.click(screen.getByTestId('maintenance-start'))
    confirmStackUpdate()

    await waitFor(() => {
      expect(mockUpdateStacksMaintenance).toHaveBeenCalledWith({
        target: {
          mode: 'selected',
          stack_ids: ['demo'],
        },
        options: {
          pull_images: true,
          build_images: true,
          remove_orphans: true,
          prune_after: {
            enabled: false,
            include_volumes: false,
          },
        },
      })
    })

    expect(await screen.findAllByText('Running')).toHaveLength(2) // job header + step card
    // Step card should show action, target stack, and step counter
    expect(screen.getByText('pull')).toBeInTheDocument()
    expect(screen.getByText('1/2')).toBeInTheDocument()
  })

  it('exposes maintenance views as keyboard-operated tabs', () => {
    render(<MaintenancePage />)

    expect(screen.getByRole('tablist', { name: 'Maintenance views' })).toBeInTheDocument()
    const updateTab = screen.getByRole('tab', { name: 'Update' })
    const protectionTab = screen.getByRole('tab', { name: 'Update protection' })
    expect(updateTab).toHaveAttribute('aria-selected', 'true')
    expect(updateTab).toHaveAttribute('tabindex', '0')
    expect(screen.getByRole('tabpanel', { name: 'Update' })).toBeVisible()

    updateTab.focus()
    fireEvent.keyDown(updateTab, { key: 'ArrowRight' })

    expect(protectionTab).toHaveFocus()
    expect(protectionTab).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByRole('tabpanel', { name: 'Update protection' })).toBeVisible()
    fireEvent.keyDown(protectionTab, { key: 'ArrowRight' })
    expect(screen.getByRole('tabpanel', { name: 'Images' })).toBeVisible()
  })

  it('opens the recovery overview from the settings link', () => {
    renderComponent(<MemoryRouter initialEntries={['/maintenance?view=protection']}><MaintenancePage /></MemoryRouter>)
    expect(screen.getByRole('tab', { name: 'Update protection' })).toHaveAttribute('aria-selected', 'true')
    expect(screen.getByRole('tabpanel', { name: 'Update protection' })).toHaveTextContent('Recovery settings overview')
  })

  it('mounts inventory tabs only after their first activation', () => {
    render(<MaintenancePage />)

    expect(mockUseApi.mock.calls.map((call) => String(call[0])).some((source) => source.includes('getMaintenanceImages'))).toBe(false)

    fireEvent.click(screen.getByRole('tab', { name: 'Images' }))

    expect(mockUseApi.mock.calls.map((call) => String(call[0])).some((source) => source.includes('getMaintenanceImages'))).toBe(true)
    expect(screen.getByRole('tabpanel', { name: 'Images' })).toBeVisible()
  })

  it('shows stack runtime status and a useful idle summary with recent runs', () => {
    render(<MaintenancePage />)

    expect(screen.getByText('2 stacks in scope')).toBeInTheDocument()
    expect(screen.getByText('✓ Pull images')).toBeInTheDocument()
    const recent = within(screen.getByTestId('recent-maintenance'))
    expect(recent.getByText('Recent maintenance')).toBeInTheDocument()
    expect(recent.getByText('Update stacks')).toBeInTheDocument()
    expect(recent.getByText('Cleanup')).toBeInTheDocument()
    expect(recent.queryByText('login')).not.toBeInTheDocument()

    fireEvent.click(screen.getByLabelText('Selected stacks'))
    expect(screen.getByText('defined · 0/1')).toBeInTheDocument()
    expect(screen.getByText('running · 1/1')).toBeInTheDocument()
  })

  it('shows a retryable recent maintenance error without a false empty state', () => {
    auditStateOverride = {
      data: null,
      error: new Error('audit service unavailable'),
      loading: false,
    }

    render(<MaintenancePage />)

    const recent = within(screen.getByTestId('recent-maintenance'))
    expect(recent.getByRole('alert')).toHaveTextContent(
      'Failed to load recent maintenance: audit service unavailable',
    )
    expect(recent.queryByText('No update or cleanup run has finished yet.')).not.toBeInTheDocument()
    expect(recent.queryByText('Update stacks')).not.toBeInTheDocument()

    fireEvent.click(recent.getByRole('button', { name: 'Retry recent maintenance' }))
    expect(mockAuditRefetch).toHaveBeenCalledTimes(1)
  })

  it('preserves recent maintenance entries while refreshing and after a refresh error', () => {
    auditStateOverride = {
      data: maintenanceAuditData,
      error: new Error('audit refresh failed'),
      loading: false,
    }

    const { rerender } = render(<MaintenancePage />)
    let recent = within(screen.getByTestId('recent-maintenance'))

    expect(recent.getByText('Update stacks')).toBeInTheDocument()
    expect(recent.getByText('Cleanup')).toBeInTheDocument()
    expect(recent.getByRole('alert')).toHaveTextContent('Showing the last successfully loaded data.')

    auditStateOverride = {
      data: maintenanceAuditData,
      error: null,
      loading: true,
    }
    rerender(<MaintenancePage />)
    recent = within(screen.getByTestId('recent-maintenance'))

    expect(screen.getByTestId('recent-maintenance')).toHaveAttribute('aria-busy', 'true')
    expect(recent.getByRole('status')).toHaveTextContent('Refreshing…')
    expect(recent.getByText('Update stacks')).toBeInTheDocument()
    expect(recent.getByText('Cleanup')).toBeInTheDocument()
  })

  it('shows an empty recent maintenance state only after a successful audit response', () => {
    auditStateOverride = {
      data: {
        items: [maintenanceAuditData.items[2]],
        next_cursor: null,
      },
      error: null,
      loading: false,
    }

    render(<MaintenancePage />)

    const recent = within(screen.getByTestId('recent-maintenance'))
    expect(recent.getByText('No update or cleanup run has finished yet.')).toBeInTheDocument()
    expect(recent.queryByText('Update stacks')).not.toBeInTheDocument()
    expect(recent.queryByText('Cleanup')).not.toBeInTheDocument()
  })

  it('never sends include_volumes when prune_after is disabled', async () => {
    mockUpdateStacksMaintenance.mockResolvedValue({
      job: { id: 'job_maint_456', stack_id: null, action: 'update_stacks', state: 'running' },
    })

    render(<MaintenancePage />)

    fireEvent.click(screen.getByText('Run prune after update'))
    fireEvent.click(screen.getByText('Include volumes in prune'))
    fireEvent.click(screen.getByText('Run prune after update'))
    fireEvent.click(screen.getByTestId('maintenance-start'))
    confirmStackUpdate()

    await waitFor(() => {
      expect(mockUpdateStacksMaintenance).toHaveBeenCalledWith(expect.objectContaining({
        options: expect.objectContaining({
          prune_after: {
            enabled: false,
            include_volumes: false,
          },
        }),
      }))
    })
  })

  it('starts all-stacks maintenance with correct payload', async () => {
    mockUpdateStacksMaintenance.mockResolvedValue({
      job: { id: 'job_all', stack_id: null, action: 'update_stacks', state: 'running' },
    })

    render(<MaintenancePage />)

    // "All stacks" is default
    fireEvent.click(screen.getByTestId('maintenance-start'))
    confirmStackUpdate()

    await waitFor(() => {
      expect(mockUpdateStacksMaintenance).toHaveBeenCalledWith(expect.objectContaining({
        target: { mode: 'all', stack_ids: undefined },
      }))
    })
  })

  it('reviews the all-stack target, restart impact, snapshot, and recovery', () => {
    render(<MaintenancePage />)

    fireEvent.click(screen.getByTestId('maintenance-start'))

    expect(screen.getByRole('dialog', { name: 'Review stack update' })).toBeInTheDocument()
    const review = screen.getByRole('region', { name: 'Review operation' })
    expect(review).toHaveTextContent('All 2 stacks')
    expect(review).toHaveTextContent('Stacks that are already active will be deployed again and services may restart.')
    expect(review).toHaveTextContent('Stopped and never-started stacks may pull or build images, but are not started.')
    expect(review).toHaveTextContent('verified pre-update backup is required only where configured')
    expect(review).toHaveTextContent('Image recovery keeps current data')
    expect(review).toHaveTextContent('approved data recovery replaces selected sources and loses writes')
    expect(mockUpdateStacksMaintenance).not.toHaveBeenCalled()
  })

  it('requires confirmation before update prunes Docker volumes', async () => {
    mockUpdateStacksMaintenance.mockResolvedValue({
      job: { id: 'job_prune_after', stack_id: null, action: 'update_stacks', state: 'running' },
    })

    render(<MaintenancePage />)

    fireEvent.click(screen.getByText('Run prune after update'))
    fireEvent.click(screen.getByText('Include volumes in prune'))
    fireEvent.click(screen.getByTestId('maintenance-start'))

    expect(mockUpdateStacksMaintenance).not.toHaveBeenCalled()
    const dialog = screen.getByRole('dialog', { name: 'Start update and prune volumes?' })
    expect(within(dialog).getByRole('region', { name: 'Review operation' })).toHaveTextContent(
      'Prune unused Docker resources after update, including volumes.',
    )

    fireEvent.click(within(dialog).getByRole('button', { name: 'Start update' }))

    await waitFor(() => {
      expect(mockUpdateStacksMaintenance).toHaveBeenCalledWith(expect.objectContaining({
        options: expect.objectContaining({
          prune_after: {
            enabled: true,
            include_volumes: true,
          },
        }),
      }))
    })
  })

  it('shows error when maintenance request fails', async () => {
    mockUpdateStacksMaintenance.mockRejectedValue(new Error('Docker unavailable'))

    render(<MaintenancePage />)

    fireEvent.click(screen.getByTestId('maintenance-start'))
    confirmStackUpdate()

    expect(await screen.findByText('Docker unavailable')).toBeInTheDocument()
  })

  it('disables start button while job is running', async () => {
    mockUpdateStacksMaintenance.mockResolvedValue({
      job: { id: 'job_run', stack_id: null, action: 'update_stacks', state: 'running' },
    })

    render(<MaintenancePage />)
    fireEvent.click(screen.getByTestId('maintenance-start'))
    confirmStackUpdate()

    await waitFor(() => {
      expect(mockUpdateStacksMaintenance).toHaveBeenCalled()
    })

    expect(screen.getByTestId('maintenance-start')).toBeDisabled()
    expect(screen.getByText('Running...')).toBeInTheDocument()
  })

  it('preserves cleanup job progress when switching tabs', async () => {
    mockRunMaintenancePrune.mockResolvedValue({
      job: { id: 'job_prune_123', stack_id: null, action: 'prune', state: 'running' },
    })

    render(<MaintenancePage />)

    fireEvent.click(screen.getByRole('tab', { name: 'Cleanup' }))
    fireEvent.click(screen.getByTestId('maintenance-prune'))
    fireEvent.click(screen.getByRole('button', { name: 'Confirm cleanup' }))

    await waitFor(() => {
      expect(mockRunMaintenancePrune).toHaveBeenCalledWith({
        scope: {
          images: true,
          build_cache: true,
          stopped_containers: false,
          volumes: false,
        },
      })
    })

    expect(screen.getByText('Cleaning...')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('tab', { name: 'Images' }))
    fireEvent.click(screen.getByRole('tab', { name: 'Cleanup' }))
    expect(screen.getByText('Cleaning...')).toBeInTheDocument()
  })
})
