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
import { expect, it } from 'vitest'

import { getDailyUSDUnits, getHealthLevel, getRunwayDays } from './runway'

const HOUR = 3600
const now = 1_000 * HOUR

it('takes the last 24 hours as one day of USD usage', () => {
  const rows = [
    { created_at: now - 20 * HOUR, quota: 0, usd_units: 300 },
    { created_at: now - 2 * HOUR, quota: 0, usd_units: 100 },
  ]
  expect(getDailyUSDUnits(rows, now)).toBe(400)
  expect(getDailyUSDUnits([], now)).toBe(0)
})

it('does not stretch a balance over the hours before the switch to USD', () => {
  const rows = [
    { created_at: now - 20 * HOUR, quota: 9_000, usd_units: 0 },
    { created_at: now - 6 * HOUR, quota: 9_000, usd_units: 100 },
    { created_at: now - HOUR, quota: 0, usd_units: 200 },
  ]
  // 300 units in 6 hours
  expect(getDailyUSDUnits(rows, now)).toBe(1_200)
  expect(getRunwayDays(2_400, getDailyUSDUnits(rows, now))).toBe(2)
  expect(getHealthLevel(2_400, getDailyUSDUnits(rows, now))).toBe('caution')
  // The first minutes after the switch must not become an absurd rate.
  const justSwitched = [
    { created_at: now - HOUR, quota: 9_000, usd_units: 0 },
    { created_at: now, quota: 0, usd_units: 10 },
  ]
  expect(getDailyUSDUnits(justSwitched, now)).toBe(240)
})
