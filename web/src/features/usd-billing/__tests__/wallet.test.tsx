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

import { Wallet } from '@/features/wallet'
import { api } from '@/lib/api'
import { STATUS_QUERY_KEY } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'
import { useSystemConfigStore } from '@/stores/system-config-store'

import type { UsdAccount } from '../api'

const account: UsdAccount = {
  enabled: true,
  version: 1,
  balance: '29.12345678',
  groups: ['team'],
  rates: { team: 2510 },
  price_version: 'prices-v1',
  models: ['model-1'],
  entries: [],
  has_more: false,
}
const self = {
  id: 7,
  username: 'example',
  role: 1,
  quota: 500000,
  usd_billing: true,
}
let client: QueryClient

type Page = Partial<UsdAccount> | null

/** Answers with the given ledger pages in turn, and top-ups apart from them. */
function mockAccount(pages: Page[], topUps: UsdAccount['entries'] = []) {
  const remaining = [...pages]
  return vi.spyOn(api, 'get').mockImplementation(async (url, config) => {
    if (url === '/api/user/self') {
      return { data: { success: true, data: self } }
    }
    const { kind, offset = 0 } = (config?.params ?? {}) as {
      kind?: string
      offset?: number
    }
    if (kind === 'credit') {
      return {
        data: {
          success: true,
          data: {
            ...account,
            entries: topUps.slice(offset, offset + 1),
            has_more: topUps.length > offset + 1,
          },
        },
      }
    }
    const page = remaining.length > 1 ? remaining.shift() : remaining[0]
    if (!page) return { data: { success: false, message: 'Invalid request' } }
    return { data: { success: true, data: { ...account, ...page } } }
  })
}

beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(STATUS_QUERY_KEY, { usd_billing_enabled: true })
  useAuthStore.getState().auth.setUser(self)
  const state = useSystemConfigStore.getState()
  useSystemConfigStore.setState({
    config: {
      ...state.config,
      currency: {
        ...state.config.currency,
        quotaDisplayType: 'CNY',
        usdExchangeRate: 7,
      },
    },
  })
  vi.spyOn(api, 'post').mockRejectedValue(new Error('No write expected'))
})

afterEach(() => {
  cleanup()
  client.clear()
  useAuthStore.getState().auth.reset()
  useSystemConfigStore.setState(useSystemConfigStore.getInitialState(), true)
  vi.restoreAllMocks()
})

function renderWallet() {
  return render(
    <QueryClientProvider client={client}>
      <Wallet />
    </QueryClientProvider>
  )
}

it('keeps USD values exact under a CNY site config and never mounts the old payment controls', async () => {
  const row = {
    id: 2,
    kind: 'settle' as const,
    reference: `req-${'a'.repeat(120)}`,
    model: 'model-1',
    group: 'team',
    rate_bps: 2500,
    amount: '0.10000999',
    delta: '-0.00000999',
    balance: '29.12345678',
    created_at: 1700000000,
    price_version: 'v0',
  }
  const get = mockAccount([
    { entries: [row], has_more: true },
    { entries: [row, { ...row, id: 1, reference: 'req-1', kind: 'reserve' }] },
  ])
  renderWallet()
  const ledger = within(
    await screen.findByRole('table', { name: 'USD ledger' })
  )
  expect(screen.getByText('29.12345678 USD')).toBeVisible()
  expect(screen.getByText('team · 25.1%')).toBeVisible()
  expect(ledger.getByText('team 25%')).toBeVisible()
  expect(ledger.getByText(row.reference)).toBeVisible()
  expect(ledger.getByText('-0.00000999 USD')).toBeVisible()
  expect(screen.getByText(/Original wallet:/)).toHaveTextContent('¥7')
  expect(screen.queryByRole('button', { name: 'Credit USD' })).toBeNull()
  await userEvent.click(screen.getByRole('button', { name: 'More' }))
  await ledger.findByText('req-1')
  expect(ledger.getAllByRole('row')).toHaveLength(3)
  expect(get).toHaveBeenLastCalledWith(
    '/api/user/self/usd',
    expect.objectContaining({ params: { limit: 30, offset: 1 } })
  )
  expect(get).not.toHaveBeenCalledWith('/api/user/topup/info')
  expect(api.post).not.toHaveBeenCalled()
})

it('a failed ledger load never falls back to legacy payments; retry shows the empty state', async () => {
  mockAccount([null, { rates: {} }])
  renderWallet()
  await userEvent.click(await screen.findByRole('button', { name: 'Retry' }))
  const ledger = await screen.findByRole('table', { name: 'USD ledger' })
  expect(within(ledger).getByText('No records')).toBeVisible()
  expect(screen.getByText('No rates: all requests are blocked.')).toBeVisible()
  expect(api.get).not.toHaveBeenCalledWith('/api/user/topup/info')
})

it('an unenrolled user keeps the original wallet with no USD account request', async () => {
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/user/self') {
      return { data: { success: true, data: { ...self, usd_billing: false } } }
    }
    return { data: { success: true, data: null } }
  })
  renderWallet()
  await screen.findByText('Current Balance')
  expect(screen.queryByText('USD wallet')).toBeNull()
  expect(api.get).toHaveBeenCalledWith('/api/user/topup/info')
  expect(api.get).not.toHaveBeenCalledWith(
    '/api/user/self/usd',
    expect.anything()
  )
})

it('a disabled catalog keeps an existing USD ledger read-only with no new top-up instructions', async () => {
  client.setQueryData(STATUS_QUERY_KEY, {
    usd_billing_enabled: false,
    usd_billing_readonly: true,
  })
  mockAccount([{ held: '0.02', models: [], price_version: '' }])
  renderWallet()
  await screen.findByText('USD billing unavailable')
  expect(screen.getByText('Pre-consumed: 0.02 USD')).toBeVisible()
  expect(screen.getByRole('table', { name: 'USD ledger' })).toBeInTheDocument()
  expect(screen.queryByText(/Manual top-up/)).toBeNull()
  expect(api.get).not.toHaveBeenCalledWith('/api/user/topup/info')
})

it('shows only the server-provided settlement list price without reversing the rate or rounding', async () => {
  const entry = {
    kind: 'settle' as const,
    model: 'model-1',
    group: 'team',
    rate_bps: 2500,
    amount: '1',
    delta: '-1',
    balance: '5',
    created_at: 1700000000,
    price_version: 'v0',
  }
  const entries = [
    { ...entry, id: 3, reference: 'settled', list_usd: '4.00000001' },
    { ...entry, id: 2, reference: 'no-list-price' },
    {
      ...entry,
      id: 1,
      reference: 'reserved',
      kind: 'reserve' as const,
      list_usd: '5',
    },
  ]
  mockAccount([{ entries }])
  renderWallet()
  const ledger = within(
    await screen.findByRole('table', { name: 'USD ledger' })
  )
  const settled = within(ledger.getByRole('row', { name: /settled/ }))
  expect(settled.getByText('1 USD')).toBeVisible()
  expect(settled.getByText('List price: 4.00000001 USD')).toBeVisible()
  expect(ledger.getAllByText(/^List price:/)).toHaveLength(1)
})

it('lists the top-ups apart from the charges, and refreshes both', async () => {
  const topUp = {
    kind: 'credit' as const,
    model: '',
    group: '',
    rate_bps: 0,
    amount: '10000',
    delta: '10000',
    balance: '10000.5',
    created_at: 1700000000,
    price_version: '',
  }
  const get = mockAccount(
    [{}],
    [
      { ...topUp, id: 9, reference: 'order-9' },
      { ...topUp, id: 1, reference: 'order-1', amount: '250' },
    ]
  )
  renderWallet()
  const topUps = within(
    await screen.findByRole('table', { name: 'Top-up records' })
  )
  const row = topUps.getByRole('row', { name: /order-9/ })
  expect(row).toHaveTextContent('10000 USD')
  expect(row).toHaveTextContent('10000.5 USD')
  await userEvent.click(screen.getByRole('button', { name: 'More' }))
  await topUps.findByText('order-1')
  expect(topUps.getAllByRole('row')).toHaveLength(3)
  expect(screen.queryByRole('button', { name: 'More' })).toBeNull()

  get.mockClear()
  await userEvent.click(screen.getByRole('button', { name: 'Refresh' }))
  for (const kind of [undefined, 'credit']) {
    await vi.waitFor(() =>
      expect(get).toHaveBeenCalledWith(
        '/api/user/self/usd',
        expect.objectContaining({ params: { limit: 30, offset: 0, kind } })
      )
    )
  }
})
