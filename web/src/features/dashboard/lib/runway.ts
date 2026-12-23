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
import type { TFunction } from 'i18next'

import type { QuotaDataItem } from '@/features/dashboard/types'
import { formatNumber } from '@/lib/format'

const SECONDS_PER_DAY = 24 * 3600

/** How many days a balance lasts at this usage; null when that is unknown. */
export function getRunwayDays(
  remaining: number,
  dailyUsage: number
): number | null {
  if (remaining <= 0 || dailyUsage <= 0) return null
  const days = remaining / dailyUsage
  if (!Number.isFinite(days)) return null
  return days
}

export function formatRunway(
  t: TFunction,
  remaining: number,
  dailyUsage: number
): string {
  if (remaining <= 0) return t('Balance depleted')
  const days = getRunwayDays(remaining, dailyUsage)
  if (days === null) return t('No recent usage')
  if (days < 1) return t('Less than 1 day left')
  if (days > 999) return `999+ ${t('days')}`
  return `~${formatNumber(Math.floor(days))} ${t('days')}`
}

export type HealthLevel = 'healthy' | 'caution' | 'critical'

export function getHealthLevel(
  remaining: number,
  dailyUsage: number
): HealthLevel {
  if (remaining <= 0) return 'critical'
  const days = getRunwayDays(remaining, dailyUsage)
  if (days !== null && days < 3) return 'caution'
  return 'healthy'
}

export const HEALTH_CONFIG: Record<
  HealthLevel,
  { dotClass: string; labelKey: string }
> = {
  healthy: {
    dotClass: 'bg-success',
    labelKey: 'Healthy',
  },
  caution: {
    dotClass: 'bg-warning',
    labelKey: 'Low balance',
  },
  critical: {
    dotClass: 'bg-destructive',
    labelKey: 'Balance depleted',
  },
}

/**
 * What a customer spends in USD a day, from the last 24 hours of hourly usage.
 * On the day of the switch the USD charges cover only part of those hours, so
 * they count for the time since the first one. `now` is in seconds.
 */
export function getDailyUSDUnits(
  rows: readonly QuotaDataItem[],
  now: number
): number {
  let units = 0
  let first = now
  let switched = false
  for (const row of rows) {
    const charged = Number(row.usd_units) || 0
    units += charged
    if (charged > 0) first = Math.min(first, Number(row.created_at))
    if (Number(row.quota) > 0) switched = true
  }
  if (!switched) return units
  const seconds = Math.min(SECONDS_PER_DAY, Math.max(3600, now - first))
  return (units * SECONDS_PER_DAY) / seconds
}
