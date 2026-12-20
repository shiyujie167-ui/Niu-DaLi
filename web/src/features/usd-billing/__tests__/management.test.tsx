/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { Row } from '@tanstack/react-table'
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { DataTableRowActions } from '@/features/users/components/data-table-row-actions'
import { UsersProvider } from '@/features/users/components/users-provider'
import type { User } from '@/features/users/types'
import { api } from '@/lib/api'
import { STATUS_QUERY_KEY } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'

import type { UsdAccount } from '../api'

const account: UsdAccount = {
  enabled: false,
  version: 0,
  balance: '0',
  groups: ['dev.team', 'alpha'],
  rates: {},
  price_version: 'list-1',
  models: ['model-1'],
  entries: [],
  has_more: false,
}
let client: QueryClient

afterEach(() => {
  cleanup()
  client.clear()
  useAuthStore.getState().auth.reset()
  vi.restoreAllMocks()
})

async function openMenu(
  mode = { operator: 100, target: 1, active: 1, enabled: true }
) {
  useAuthStore
    .getState()
    .auth.setUser({ id: 1, role: mode.operator, username: 'operator' })
  const row = {
    original: {
      id: 7,
      username: 'test-user',
      role: mode.target,
      status: mode.active,
    },
  } as Row<User>
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(STATUS_QUERY_KEY, { usd_billing_enabled: mode.enabled })
  render(
    <QueryClientProvider client={client}>
      <UsersProvider>
        <DataTableRowActions row={row} />
      </UsersProvider>
    </QueryClientProvider>
  )
  await userEvent.click(screen.getByRole('button', { name: 'Open menu' }))
  await screen.findByRole('menu')
}

it.each([
  { operator: 10, target: 1, active: 1, enabled: true },
  { operator: 100, target: 1, active: 1, enabled: false },
  { operator: 100, target: 10, active: 1, enabled: true },
  { operator: 100, target: 1, active: 2, enabled: true },
])(
  'hides the management action when not allowed ($operator / $target / $active / $enabled)',
  async (mode) => {
    const get = vi
      .spyOn(api, 'get')
      .mockResolvedValue({ data: { success: true, data: {} } })
    await openMenu(mode)
    expect(screen.queryByRole('menuitem', { name: 'USD billing' })).toBeNull()
    expect(get).not.toHaveBeenCalledWith('/api/user/7/usd', expect.anything())
  }
)

it('confirms enrollment, sends only nonempty groups, then refreshes before showing credit', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValueOnce({ data: { success: true, data: account } })
    .mockResolvedValue({
      data: {
        success: true,
        data: {
          ...account,
          enabled: true,
          version: 1,
          rates: { 'dev.team': 2500 },
        },
      },
    })
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  await openMenu()
  await userEvent.click(screen.getByRole('menuitem', { name: 'USD billing' }))
  const input = await screen.findByLabelText('dev.team (%)')
  expect(screen.queryByRole('button', { name: 'Credit USD' })).toBeNull()
  await userEvent.click(
    screen.getByRole('button', { name: 'Enable USD billing' })
  )
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Set at least one group rate'
  )
  expect(screen.queryByRole('alertdialog')).toBeNull()
  await userEvent.type(input, '101')
  await userEvent.click(
    screen.getByRole('button', { name: 'Enable USD billing' })
  )
  await waitFor(() => expect(input).toHaveAttribute('aria-invalid', 'true'))
  await userEvent.clear(input)
  await userEvent.type(input, '25{Enter}')
  const confirm = within(await screen.findByRole('alertdialog'))
  expect(confirm.getByText('dev.team: 25%')).toBeVisible()
  expect(put).not.toHaveBeenCalled()
  await userEvent.click(confirm.getByRole('button', { name: 'Confirm' }))
  await screen.findByRole('button', { name: 'Credit USD' })
  expect(put).toHaveBeenCalledWith(
    '/api/user/7/usd',
    { version: 0, rates: { 'dev.team': 2500 } },
    expect.objectContaining({ skipAuthRefresh: true })
  )
  expect(get).toHaveBeenLastCalledWith('/api/user/7/usd', expect.anything())
  expect(screen.getByRole('button', { name: 'Save changes' })).toBeDisabled()
})

it('warns before blocking every group, allows cancel and submits an explicit empty profile', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: { ...account, enabled: true, version: 3, rates: { alpha: 8000 } },
    },
  })
  const put = vi
    .spyOn(api, 'put')
    .mockResolvedValue({ data: { success: true } })
  await openMenu()
  await userEvent.click(screen.getByRole('menuitem', { name: 'USD billing' }))
  const button = await screen.findByRole('button', {
    name: 'Save changes',
  })
  await userEvent.clear(screen.getByLabelText('alpha (%)'))
  await userEvent.click(button)
  expect(await screen.findByRole('alertdialog')).toHaveTextContent(
    'No rates: all requests are blocked.'
  )
  await userEvent.keyboard('{Escape}')
  await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
  expect(put).not.toHaveBeenCalled()
  await userEvent.click(button)
  await userEvent.click(await screen.findByRole('button', { name: 'Confirm' }))
  expect(put).toHaveBeenCalledWith(
    '/api/user/7/usd',
    { version: 3, rates: {} },
    expect.anything()
  )
})

it('keeps the exact receipt on failure, never retries automatically, and clears it after confirmation succeeds', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { ...account, enabled: true, version: 4 } },
  })
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValueOnce({
      data: { success: false, message: 'Invalid request' },
    })
    .mockResolvedValue({ data: { success: true } })
  await openMenu()
  await userEvent.click(screen.getByRole('menuitem', { name: 'USD billing' }))
  const receipt = await screen.findByLabelText('Order ID')
  await userEvent.type(receipt, 'REF-12_3')
  await userEvent.type(screen.getByLabelText('Amount (U)'), '10.20')
  const button = screen.getByRole('button', { name: 'Credit USD' })
  await userEvent.click(button)
  const dialog = await screen.findByRole('alertdialog')
  expect(dialog).toHaveTextContent('10.20 U → 10.20 USD')
  expect(dialog).toHaveTextContent('REF-12_3')
  expect(post).not.toHaveBeenCalled()
  await userEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }))
  await screen.findByRole('alert')
  expect(receipt).toHaveValue('REF-12_3')
  expect(post).toHaveBeenCalledTimes(1)
  await userEvent.click(button)
  await userEvent.click(await screen.findByRole('button', { name: 'Confirm' }))
  await waitFor(() => expect(receipt).toHaveValue(''))
  expect(post).toHaveBeenCalledTimes(2)
  for (const call of post.mock.calls) {
    expect(call).toEqual([
      '/api/user/7/usd/credit',
      { amount: '10.20', receipt: 'REF-12_3' },
      { skipAuthRefresh: true },
    ])
  }
})
