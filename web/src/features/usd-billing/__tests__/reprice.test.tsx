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
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'

import type { UsdReprice, UsdRepricePreview } from '../api'
import { UsdAccountPanel } from '../components/UsdAccountPanel'

const preview: UsdRepricePreview = {
  since: 0,
  until: 1_700_009_400,
  version: 3,
  entries: 1200,
  skipped: 0,
  charged: '100.5',
  corrected: '112.75',
  difference: '12.25',
  groups: [
    {
      group: 'vip',
      old_rate_bps: 2500,
      new_rate_bps: 2800,
      entries: 1200,
      charged: '100.5',
      corrected: '112.75',
      difference: '12.25',
    },
  ],
}
const finished: UsdReprice = {
  id: 9,
  status: 'applied',
  rewritten: 1200,
  created_at: 1_700_010_000,
  entries: 1200,
  charged: '100.5',
  corrected: '112.75',
  difference: '12.25',
}
let client: QueryClient
let found: UsdRepricePreview
let lists: UsdReprice[][]
const account = {
  enabled: true,
  version: 3,
  balance: '500',
  groups: ['vip'],
  rates: { vip: 2800 },
  price_version: 'list-1',
  models: ['model-1'],
  entries: [
    {
      id: 4,
      kind: 'reprice',
      reference: 'reprice-9',
      model: '',
      group: '',
      rate_bps: 0,
      amount: '12.25',
      delta: '-12.25',
      balance: '487.75',
      created_at: 1_700_010_000,
      price_version: '',
    },
  ],
  has_more: false,
}

beforeEach(() => {
  found = preview
  lists = [[]]
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    let data: unknown = account
    if (url.endsWith('/preview')) data = found
    else if (url.endsWith('/reprices')) {
      data = lists.length > 1 ? lists.shift() : lists[0]
    }
    return { data: { success: true, data } }
  })
})

afterEach(() => {
  cleanup()
  client.clear()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

function show(adminUsername?: string) {
  render(
    <QueryClientProvider client={client}>
      <UsdAccountPanel id={7} adminUsername={adminUsername} />
    </QueryClientProvider>
  )
}

const button = (name: string) => screen.findByRole('button', { name })

it('deducts only after the previewed difference is confirmed, then follows the rewriting', async () => {
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  show('dollar')
  await userEvent.click(await button('Preview'))
  const table = await screen.findByRole('table', {
    name: 'Recalculate past charges',
  })
  expect(table).toHaveTextContent('25% → 28%')
  expect(table).toHaveTextContent('100.5 → 112.75 USD')
  expect(api.get).toHaveBeenCalledWith(
    '/api/user/7/usd/reprices/preview',
    expect.objectContaining({ params: { since: undefined, until: undefined } })
  )
  lists = [[{ ...finished, status: 'applying', rewritten: 500 }], [finished]]
  await userEvent.click(await button('Recalculate past charges'))
  const dialog = within(await screen.findByRole('alertdialog'))
  expect(dialog.getByText('dollar (ID: 7)')).toBeVisible()
  expect(
    dialog.getByText('Deducted from the USD balance: 12.25 USD')
  ).toBeVisible()
  expect(post).not.toHaveBeenCalled()
  await userEvent.click(dialog.getByRole('button', { name: 'Confirm' }))
  expect(post).toHaveBeenCalledExactlyOnceWith(
    '/api/user/7/usd/reprices',
    {
      since: 0,
      until: 1_700_009_400,
      version: 3,
      entries: 1200,
      difference: '12.25',
    },
    expect.anything()
  )
  // While records are rewritten nothing else can be started.
  expect(
    await screen.findByText(/Rewriting records 500 \/ 1,200/)
  ).toBeVisible()
  expect(await button('Preview')).toBeDisabled()
  expect(
    screen.queryByRole('button', { name: 'Restore original charges' })
  ).toBeNull()
  expect(
    await screen.findByText(/Completed/, undefined, { timeout: 4000 })
  ).toBeVisible()
  expect(await button('Preview')).toBeEnabled()
})

it('restores only the latest correction and says where the money goes', async () => {
  lists = [
    [
      { ...finished, id: 11, status: 'restored' },
      { ...finished, id: 10 },
      finished,
    ],
  ]
  const post = vi
    .spyOn(api, 'post')
    .mockResolvedValue({ data: { success: true } })
  show('dollar')
  await userEvent.click(await button('Restore original charges'))
  const dialog = within(await screen.findByRole('alertdialog'))
  expect(
    dialog.getByText('Returned to the USD balance: 12.25 USD')
  ).toBeVisible()
  await userEvent.click(dialog.getByRole('button', { name: 'Confirm' }))
  expect(post).toHaveBeenCalledExactlyOnceWith(
    '/api/user/7/usd/reprices/10/restore',
    undefined,
    expect.anything()
  )
})

it('returns money when the rates got lower and offers nothing without charges', async () => {
  found = { ...preview, difference: '-12.5', skipped: 2 }
  show('dollar')
  await userEvent.click(await button('Preview'))
  expect(
    await screen.findByText(/amount does not follow from the list price: 2/)
  ).toBeVisible()
  await userEvent.click(await button('Recalculate past charges'))
  const dialog = within(await screen.findByRole('alertdialog'))
  expect(
    dialog.getByText('Returned to the USD balance: 12.5 USD')
  ).toBeVisible()
  await userEvent.click(dialog.getByRole('button', { name: 'Cancel' }))
  found = { ...preview, entries: 0, groups: [], difference: '0' }
  await userEvent.click(await button('Preview'))
  expect(
    await screen.findByText('No charges need to be corrected.')
  ).toBeVisible()
  expect(
    screen.queryByRole('button', { name: 'Recalculate past charges' })
  ).toBeNull()
})

it('shows customers the correction in their ledger, not the tool', async () => {
  show()
  expect(await screen.findByText('Price correction')).toBeVisible()
  expect(screen.getByText('-12.25 USD')).toBeVisible()
  expect(screen.queryByRole('button', { name: 'Preview' })).toBeNull()
  expect(api.get).not.toHaveBeenCalledWith(
    expect.stringContaining('reprices'),
    expect.anything()
  )
})
