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
import { afterEach, describe, expect, test } from 'vitest'

import type { QuotaDataItem } from '@/features/dashboard/types'
import type { TimeGranularity } from '@/lib/time'
import {
  DEFAULT_CURRENCY_CONFIG,
  useSystemConfigStore,
} from '@/stores/system-config-store'

import { processChartData, processUserChartData } from '../charts'
import { calculateDashboardStats, usageCurrencies } from '../stats'

const cases: Array<{
  granularity: TimeGranularity
  start: string
  interval: number
  labels: string[]
}> = [
  {
    granularity: 'hour',
    start: '2025-12-31T20:00:00',
    interval: 3600,
    labels: [
      '12-31 20:00',
      '12-31 21:00',
      '12-31 22:00',
      '12-31 23:00',
      '01-01 00:00',
      '01-01 01:00',
      '01-01 02:00',
      '01-01 03:00',
    ],
  },
  {
    granularity: 'day',
    start: '2025-12-27T12:00:00',
    interval: 86400,
    labels: [
      '12-27',
      '12-28',
      '12-29',
      '12-30',
      '12-31',
      '01-01',
      '01-02',
      '01-03',
    ],
  },
  {
    granularity: 'week',
    start: '2025-11-29T12:00:00',
    interval: 604800,
    labels: [
      '11-29 - 12-05',
      '12-06 - 12-12',
      '12-13 - 12-19',
      '12-20 - 12-26',
      '12-27 - 01-02',
      '01-03 - 01-09',
      '01-10 - 01-16',
      '01-17 - 01-23',
    ],
  },
]

function unorderedUsage(start: string, interval: number): QuotaDataItem[] {
  const first = new Date(start).getTime() / 1000
  const rows = Array.from({ length: 8 }, (_, i) => ({
    created_at: first + i * interval,
    model_name: 'model-a',
    username: 'alice',
    quota: (i + 1) * 500000,
    count: i + 1,
  }))
  // Same hour, or a second hourly record within the same day/week label.
  const duplicate = {
    ...rows[0],
    created_at: first + (interval === 3600 ? 0 : 3600),
    quota: 5000000,
    count: 10,
  }
  return [
    rows[7],
    rows[2],
    duplicate,
    rows[5],
    rows[0],
    rows[6],
    rows[1],
    rows[4],
    rows[3],
  ]
}

describe.each(cases)('dashboard $granularity chart chronology', (scenario) => {
  test('orders model buckets across New Year while aggregating repeated labels', () => {
    const data = unorderedUsage(scenario.start, scenario.interval)
    const original = structuredClone(data)
    const result = processChartData(data, scenario.granularity)

    for (const key of ['spec_line', 'spec_area', 'spec_model_line'] as const) {
      const values: Array<{ Time: string; rawQuota: number; Count: number }> =
        result[key].data[0].values
      expect(values.map((row) => row.Time)).toEqual(scenario.labels)
      expect(
        values.map((row) =>
          key === 'spec_model_line' ? row.Count : row.rawQuota / 500000
        )
      ).toEqual([11, 2, 3, 4, 5, 6, 7, 8])
    }
    expect(data).toEqual(original)
  })

  test('orders user buckets across New Year while aggregating repeated labels', () => {
    const data = unorderedUsage(scenario.start, scenario.interval)
    const original = structuredClone(data)
    const result = processUserChartData(data, scenario.granularity)
    const values: Array<{ Time: string; rawQuota: number }> =
      result.spec_user_trend.data[0].values

    expect(values.map((row) => row.Time)).toEqual(scenario.labels)
    expect(values.map((row) => row.rawQuota / 500000)).toEqual([
      11, 2, 3, 4, 5, 6, 7, 8,
    ])
    expect(data).toEqual(original)
  })

  test('keeps the existing seven padded model buckets in chronological order', () => {
    const data = [unorderedUsage(scenario.start, scenario.interval)[0]]
    const result = processChartData(data, scenario.granularity)

    for (const key of ['spec_line', 'spec_area', 'spec_model_line'] as const) {
      const values: Array<{ Time: string; rawQuota: number; Count: number }> =
        result[key].data[0].values
      expect(values.map((row) => row.Time)).toEqual(scenario.labels.slice(1))
      expect(
        values.map((row) =>
          key === 'spec_model_line' ? row.Count : row.rawQuota / 500000
        )
      ).toEqual([0, 0, 0, 0, 0, 0, 8])
    }
  })
})

describe('usage paid from two kinds of wallets', () => {
  const quotaRow: QuotaDataItem = {
    created_at: 1_700_000_000,
    model_name: 'model-a',
    username: 'yuan',
    quota: 500_000,
    count: 3,
  }
  const usdRow: QuotaDataItem = {
    created_at: 1_700_000_000,
    model_name: 'model-b',
    username: 'dollar',
    quota: 0,
    count: 2,
    usd_units: 6_172_500,
  }

  afterEach(() => {
    useSystemConfigStore.setState(useSystemConfigStore.getInitialState(), true)
  })

  test('draws each currency by itself and never converts the dollars', () => {
    useSystemConfigStore.getState().setConfig({
      currency: {
        ...DEFAULT_CURRENCY_CONFIG,
        quotaDisplayType: 'CNY',
        usdExchangeRate: 7.3,
      },
    })
    const data = [quotaRow, usdRow]
    const usageOf = (spec: { data: { values: { Usage: number }[] }[] }) =>
      spec.data[0].values.map((value) => value.Usage).filter(Boolean)

    // Without the USD customer, the quota chart shows the same amounts.
    for (const rows of [data, [quotaRow]]) {
      const quota = processChartData(rows, 'day')
      expect(quota.totalQuotaDisplay).toBe('¥7.30')
      expect(usageOf(quota.spec_line as never)).toEqual([1])
    }
    const usd = processChartData(data, 'day', undefined, undefined, 'usd')
    expect(usd.totalQuotaDisplay).toBe('$12.35')
    expect(usageOf(usd.spec_line as never)).toEqual([12.345])
    expect(usageOf(usd.spec_area as never)).toEqual([12.345])
    for (const spec of [usd.spec_line, usd.spec_area]) {
      const values: { Model: string }[] = spec.data[0].values
      expect(new Set(values.map((value) => value.Model))).toEqual(
        new Set(['model-b'])
      )
    }
    expect(usd.totalCountDisplay).toBe('5')

    const users = processUserChartData(data, 'day', undefined, 10, 'usd')
    expect(users.spec_user_rank.data[0].values).toEqual([
      { User: 'dollar', rawQuota: 6_172_500, Usage: 12.345 },
    ])
    expect(users.spec_user_trend.title.subtext).toBe('Total: $12.35')
  })

  test('offers dollars only when there are any, and first when there is nothing else', () => {
    expect(usageCurrencies([])).toEqual(['quota'])
    expect(usageCurrencies([quotaRow])).toEqual(['quota'])
    expect(usageCurrencies([usdRow, quotaRow])).toEqual(['quota', 'usd'])
    expect(usageCurrencies([usdRow])).toEqual(['usd'])
    expect(calculateDashboardStats([quotaRow, usdRow, usdRow])).toMatchObject({
      totalQuota: 500_000,
      totalUSDUnits: 12_345_000,
    })
  })
})
