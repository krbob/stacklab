import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, expect, it, vi } from 'vitest'
import { ApiClientError } from '@/lib/api-client'
import { getUpdateProtectionDefaults, saveUpdateProtectionDefaults } from '@/lib/backup-api'
import { UpdateProtectionDefaultsSection } from './update-protection-defaults'

vi.mock('@/lib/backup-api', () => ({ getUpdateProtectionDefaults: vi.fn(), saveUpdateProtectionDefaults: vi.fn() }))
beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(getUpdateProtectionDefaults).mockResolvedValue({ mode: 'off', revision: 'v1' })
  vi.mocked(saveUpdateProtectionDefaults).mockImplementation(async input => ({ ...input, revision: 'v2' }))
})

it('saves a default with its reviewed revision without granting data restore consent', async () => {
  render(<UpdateProtectionDefaultsSection />, { wrapper: MemoryRouter })
  fireEvent.change(await screen.findByRole('combobox'), { target: { value: 'image_and_data' } })
  expect(screen.getByText(/This default does not grant that permission/)).toBeVisible()
  fireEvent.click(screen.getByRole('button', { name: 'Save recovery default' }))
  await waitFor(() => expect(saveUpdateProtectionDefaults).toHaveBeenCalledWith({ revision: 'v1', mode: 'image_and_data' }))
  expect(await screen.findByText('Saved')).toBeVisible()
  expect(screen.getByRole('button', { name: 'Save recovery default' })).toBeDisabled()
  expect(screen.getByRole('link', { name: 'Review recovery for all stacks' })).toHaveAttribute('href', '/maintenance?view=protection')
})

it('requires reviewing a concurrent default change before another save', async () => {
  vi.mocked(saveUpdateProtectionDefaults).mockRejectedValueOnce(new ApiClientError(409, 'conflict', 'Default changed elsewhere'))
  vi.mocked(getUpdateProtectionDefaults).mockResolvedValueOnce({ revision: 'v1', mode: 'off' }).mockResolvedValueOnce({ revision: 'other', mode: 'image' })
  render(<UpdateProtectionDefaultsSection />, { wrapper: MemoryRouter })
  fireEvent.change(await screen.findByRole('combobox'), { target: { value: 'image_and_data' } })
  fireEvent.click(screen.getByRole('button', { name: 'Save recovery default' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('Default changed elsewhere')
  expect(screen.getByRole('button', { name: 'Save recovery default' })).toBeDisabled()
  fireEvent.click(screen.getByRole('button', { name: 'Reload current default' }))
  await waitFor(() => expect(screen.getByRole('combobox')).toHaveValue('image'))
  expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  fireEvent.change(screen.getByRole('combobox'), { target: { value: 'off' } })
  fireEvent.click(screen.getByRole('button', { name: 'Save recovery default' }))
  await waitFor(() => expect(saveUpdateProtectionDefaults).toHaveBeenLastCalledWith({ revision: 'other', mode: 'off' }))
})
