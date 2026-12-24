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
import {
  act,
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import dayjs from '@/lib/dayjs'

import { BalanceMonitor } from '..'
import type {
  BalanceMonitorSite,
  BalanceMonitorSiteDetail,
  BalanceMonitorState,
} from '../types'

// The balance trend chart is outside these time range checks.
vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))
vi.mock('@visactor/vchart', () => ({
  ThemeManager: { setCurrentTheme: vi.fn() },
}))

const END = 1_700_000_000
const SIX_HOURS = 6 * 3600

// A six-hour time range with samples for half of it, so the coverage text shows
// whether it is counted against the chosen range or a fixed 24 hours.
const site: BalanceMonitorSite = {
  id: 3,
  name: 'Upstream A',
  base_url: 'https://upstream-a.example.com',
  kind: 'sub2api',
  unit: 'cny',
  cny_per_usd: 0,
  enabled: true,
  user_id: 1,
  has_token: true,
  has_cookie: false,
  credential_expires_at: 0,
  alert_threshold: 0,
  alert_repeat_minutes: 0,
  alerting: false,
  channel_ids: [7],
  created_time: END,
  updated_time: END,
  window: {
    start: END - SIX_HOURS,
    end: END,
    hours: 6,
    available: true,
    revenue_cny: 12,
    revenue_usd: 0,
    cost_cny: 5,
    profit_cny: 7,
    topup_cny: 0,
    margin: 0.58,
    covered_hours: 3,
    full: false,
    requests: 40,
    samples: 37,
    channels: [],
  },
}

const state: BalanceMonitorState = {
  currency: 'CNY',
  exchange_rate: 7.3,
  cny_per_billed_usd: 6.65,
  quota_per_unit: 500_000,
  sample_interval: 300,
  updated_at: END,
  start_timestamp: END - SIX_HOURS,
  end_timestamp: END,
  totals: {
    balance_cny: 100,
    revenue_cny: 12,
    revenue_usd: 0,
    cost_cny: 5,
    profit_cny: 7,
    topup_cny: 0,
    sites: 1,
    online: 1,
    covered_hours: 3,
  },
  sites: [site],
}

const detail: BalanceMonitorSiteDetail = {
  site,
  history: [],
  start_timestamp: END - SIX_HOURS,
  end_timestamp: END,
  currency: 'CNY',
  exchange_rate: 7.3,
  quota_per_unit: 500_000,
  sample_interval: 300,
}

function renderMonitor(revenueUSD = 0) {
  const paidInUSD: BalanceMonitorSite = {
    ...site,
    window: {
      ...site.window,
      revenue_usd: revenueUSD,
      channels: [
        {
          channel_id: 7,
          name: 'Channel A',
          type: 14,
          status: 1,
          quota: 0,
          requests: 40,
          revenue_cny: 12,
          revenue_usd: revenueUSD,
        },
      ],
    },
  }
  const get = vi.spyOn(api, 'get').mockImplementation(async (url: string) => ({
    data: {
      success: true,
      message: '',
      data:
        url === '/api/balance-monitor/'
          ? {
              ...state,
              totals: { ...state.totals, revenue_usd: revenueUSD },
              sites: [paidInUSD],
              updated_at: Math.floor(Date.now() / 1000),
            }
          : { ...detail, site: paidInUSD },
    },
  }))
  render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <BalanceMonitor />
    </QueryClientProvider>
  )
  return get
}

/** The time range params of the last request to the given address. */
function lastRangeParams(get: ReturnType<typeof renderMonitor>, url: string) {
  const calls = get.mock.calls.filter((call) => call[0] === url)
  return (calls.at(-1)?.[1] as { params?: unknown } | undefined)?.params
}

/** Today from midnight; the server fills in the current time as the end. */
function todaySoFar() {
  return {
    start_timestamp: dayjs().startOf('day').unix(),
    end_timestamp: undefined,
  }
}

const lastSevenDays = {
  start_timestamp: dayjs().subtract(6, 'day').startOf('day').unix(),
  end_timestamp: dayjs().endOf('day').unix(),
}

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

test('opening the monitor asks for today up to now and shows no reset button', async () => {
  const get = renderMonitor()

  await screen.findByText('Upstream A')

  expect(lastRangeParams(get, '/api/balance-monitor/')).toEqual(todaySoFar())
  expect(screen.getByRole('button', { name: / ~ / })).toHaveTextContent(
    dayjs().startOf('day').format('YYYY-MM-DD HH:mm:ss')
  )
  expect(screen.queryByRole('button', { name: 'Today' })).toBeNull()
})

test('a monitor left open past midnight moves on to the new day', async () => {
  vi.useFakeTimers({ shouldAdvanceTime: true })
  vi.setSystemTime(new Date(2026, 11, 15, 23, 59, 50))
  const get = renderMonitor()
  await screen.findByText('Upstream A')
  expect(lastRangeParams(get, '/api/balance-monitor/')).toEqual({
    start_timestamp: new Date(2026, 11, 15).getTime() / 1000,
    end_timestamp: undefined,
  })

  await act(() => vi.advanceTimersByTimeAsync(31_000))

  await waitFor(() =>
    expect(lastRangeParams(get, '/api/balance-monitor/')).toEqual({
      start_timestamp: new Date(2026, 11, 16).getTime() / 1000,
      end_timestamp: undefined,
    })
  )
})

test('coverage on the summary and the card is counted against the chosen time range', async () => {
  renderMonitor()

  expect(await screen.findAllByText('3.0h of 6h covered')).toHaveLength(2)
})

test('revenue names the part that USD customers paid, and stays as it was without one', async () => {
  renderMonitor(1.5)

  expect(await screen.findByText('Incl. $1.5 at ¥6.65 per $1')).toBeVisible()
  expect(screen.getByText('Incl. $1.5')).toBeVisible()
  await userEvent.click(screen.getByRole('button', { name: 'Details' }))
  const sheet = await screen.findByRole('dialog', { name: /Upstream A/ })
  expect(await within(sheet).findAllByText('Incl. $1.5')).toHaveLength(2)

  cleanup()
  renderMonitor()

  expect(await screen.findByText('Net quota of bound channels')).toBeVisible()
  expect(screen.queryByText(/^Incl\./)).toBeNull()
})

test('choosing another time range asks for it, and Today goes back to the default', async () => {
  const get = renderMonitor()
  await screen.findByText('Upstream A')

  await userEvent.click(screen.getByRole('button', { name: / ~ / }))
  await userEvent.click(await screen.findByRole('button', { name: '7 Days' }))
  await waitFor(() =>
    expect(lastRangeParams(get, '/api/balance-monitor/')).toEqual(lastSevenDays)
  )

  await userEvent.click(screen.getByRole('button', { name: 'Today' }))

  await waitFor(() =>
    expect(lastRangeParams(get, '/api/balance-monitor/')).toEqual(todaySoFar())
  )
  expect(screen.queryByRole('button', { name: 'Today' })).toBeNull()
})

test('choosing Today in the calendar keeps following the current time', async () => {
  const get = renderMonitor()
  await screen.findByText('Upstream A')
  await userEvent.click(screen.getByRole('button', { name: / ~ / }))
  await userEvent.click(await screen.findByRole('button', { name: '7 Days' }))
  await userEvent.click(screen.getByRole('button', { name: / ~ / }))

  // The reset button next to the calendar has the same name, so look in the calendar.
  const calendar = await screen.findByRole('dialog')
  await userEvent.click(within(calendar).getByRole('button', { name: 'Today' }))

  await waitFor(() =>
    expect(lastRangeParams(get, '/api/balance-monitor/')).toEqual(todaySoFar())
  )
})

test('the details of an upstream use the time range chosen on the page', async () => {
  const get = renderMonitor()
  await screen.findByText('Upstream A')
  await userEvent.click(screen.getByRole('button', { name: / ~ / }))
  await userEvent.click(await screen.findByRole('button', { name: '7 Days' }))

  await userEvent.click(screen.getByRole('button', { name: 'Details' }))

  const sheet = await screen.findByRole('dialog', { name: /Upstream A/ })
  await waitFor(() =>
    expect(lastRangeParams(get, '/api/balance-monitor/sites/3')).toEqual(
      lastSevenDays
    )
  )
  expect(within(sheet).getByRole('button', { name: 'Today' })).toBeVisible()
})
