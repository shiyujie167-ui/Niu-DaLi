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
  flexRender,
  getCoreRowModel,
  useReactTable,
} from '@tanstack/react-table'
import { cleanup, render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
} from '@/stores/system-config-store'

import { usageLogSchema, type UsageLog } from '../../data/schema'
import { getLogCsvRow } from '../../lib/export'
import { useCommonLogsColumns } from '../columns/common-logs-columns'
import { CommonLogsStats } from '../common-logs-stats'
import { DetailsDialog } from '../dialogs/details-dialog'
import { UserInfoDialog } from '../dialogs/user-info-dialog'
import { UsageLogsProvider } from '../usage-logs-provider'

vi.mock('@tanstack/react-router', async (original) => ({
  ...(await original<typeof import('@tanstack/react-router')>()),
  getRouteApi: () => ({ useSearch: () => ({}) }),
}))

function makeLog(quota: number, other: object): UsageLog {
  return usageLogSchema.parse({
    id: 1,
    user_id: 2,
    created_at: 1788840000,
    type: 2,
    content: '',
    model_name: 'claude-opus-5-5',
    quota,
    other: JSON.stringify({
      billing_mode: 'tiered_expr',
      expr_b64: btoa('tier("base", p * 5 + c * 25)'),
      matched_tier: 'base',
      ...other,
    }),
  })
}

const usdLog = makeLog(0, {
  billing_currency: 'USD',
  usd_calculated_units: 18328,
})

function Row(props: { log: UsageLog }) {
  const table = useReactTable({
    data: [props.log],
    columns: useCommonLogsColumns(false, false),
    getCoreRowModel: getCoreRowModel(),
  })
  return table
    .getRowModel()
    .rows[0].getAllCells()
    .filter((cell) => ['quota', 'content'].includes(cell.column.id))
    .map((cell) => (
      <div key={cell.id} data-testid={cell.column.id}>
        {flexRender(cell.column.columnDef.cell, cell.getContext())}
      </div>
    ))
}

function renderLogs(children: ReactNode) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  return render(
    <QueryClientProvider client={client}>
      <UsageLogsProvider>{children}</UsageLogsProvider>
    </QueryClientProvider>
  )
}

function respondWith(data: object) {
  vi.spyOn(api, 'get').mockResolvedValue({ data: { success: true, data } })
}

// A site that shows quota in CNY must not convert what is paid in USD.
beforeEach(() => {
  useSystemConfigStore.getState().setConfig({
    currency: {
      ...DEFAULT_CURRENCY_CONFIG,
      quotaDisplayType: 'CNY',
      usdExchangeRate: 7.3,
    },
  })
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useSystemConfigStore.setState(useSystemConfigStore.getInitialState(), true)
})

test('a log paid in USD shows its charge and prices in dollars, other logs stay in CNY', () => {
  const { unmount } = renderLogs(<Row log={usdLog} />)
  expect(screen.getByTestId('quota')).toHaveTextContent('$0.036656')
  expect(screen.getByTestId('content')).toHaveTextContent('$5 / $25/M')
  unmount()

  renderLogs(<Row log={makeLog(18328, {})} />)
  expect(screen.getByTestId('quota')).toHaveTextContent('¥0.267589')
  expect(screen.getByTestId('content')).toHaveTextContent('¥36.5 / ¥182.5/M')
})

test('the details of a log paid in USD have no amount in CNY', async () => {
  respondWith([])
  renderLogs(
    <DetailsDialog
      log={usdLog}
      isAdmin={false}
      isRoot={false}
      open
      onOpenChange={() => {}}
    />
  )
  const dialog = await screen.findByRole('dialog')
  expect(dialog).toHaveTextContent('Total Cost$0.036656')
  expect(dialog).toHaveTextContent('Input$5/M')
  expect(dialog).toHaveTextContent('$5.0000')
  expect(dialog).not.toHaveTextContent('¥')
})

test('the exported file has the USD charge in the cost column', () => {
  expect(getLogCsvRow(usdLog, false, (key) => key)).toContain('$0.036656')
})

test('the log statistics list USD usage next to CNY usage only when there is some', async () => {
  respondWith({ quota: 500000, usd_used: '1234.5678', rpm: 3, tpm: 4 })
  const { unmount } = renderLogs(<CommonLogsStats />)
  expect(await screen.findByText('$1,234.5678')).toBeVisible()
  expect(screen.getByText('USD Usage')).toBeVisible()
  expect(screen.getByText('¥7.3')).toBeVisible()
  unmount()

  respondWith({ quota: 500000, usd_used: '0', rpm: 3, tpm: 4 })
  renderLogs(<CommonLogsStats />)
  expect(await screen.findByText('¥7.3')).toBeVisible()
  expect(screen.queryByText('USD Usage')).toBeNull()
})

test('the user dialog adds the USD wallet of a customer who has one', async () => {
  const user = {
    id: 2,
    username: 'fixture',
    quota: 500000,
    used_quota: 1000000,
    request_count: 1,
  }
  const dialog = <UserInfoDialog open userId={2} onOpenChange={() => {}} />
  respondWith({
    ...user,
    usd_billing: true,
    usd_balance: '9637.789',
    usd_used: '4862.211',
  })
  const { unmount } = renderLogs(dialog)
  expect(await screen.findByText('$9,637.79')).toBeVisible()
  expect(screen.getByText('$4,862.21')).toBeVisible()
  expect(screen.getByText('¥7.3')).toBeVisible()
  unmount()

  respondWith(user)
  renderLogs(dialog)
  expect(await screen.findByText('¥7.3')).toBeVisible()
  expect(screen.queryByText('USD Balance')).toBeNull()
})
