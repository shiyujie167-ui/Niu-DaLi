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
import { useQuery } from '@tanstack/react-query'
import { Link } from '@tanstack/react-router'
import {
  Activity,
  ArrowRight,
  Flame,
  ShieldCheck,
  TrendingDown,
  TrendingUp,
} from 'lucide-react'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  Card,
  CardAction,
  CardContent,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { getUserQuotaDates } from '@/features/dashboard/api'
import { calculateDashboardStats } from '@/features/dashboard/lib'
import {
  formatRunway,
  getDailyUSDUnits,
  getHealthLevel,
  HEALTH_CONFIG,
} from '@/features/dashboard/lib/runway'
import type { UsdOwner } from '@/features/usd-billing/api'
import {
  formatUSDAmount,
  formatUSDUnits,
  USD_UNITS_PER_DOLLAR,
} from '@/lib/currency'
import { formatNumber } from '@/lib/format'
import { requireServerSuccess } from '@/lib/server-error-message'
import { computeTimeRange } from '@/lib/time'

import { StatCard } from '../ui/stat-card'

/** What SummaryCards shows, for someone who pays in USD. */
export function USDWalletCard(props: { owner: UsdOwner }) {
  const { t } = useTranslation()
  const timeRange = useMemo(() => computeTimeRange(1), [])
  const recentUsage = useQuery({
    queryKey: ['dashboard', 'overview', 'usd-usage', timeRange],
    queryFn: async () =>
      requireServerSuccess(
        await getUserQuotaDates({ ...timeRange, default_time: 'hour' })
      ),
    select: (result) => ({
      units: calculateDashboardStats(result.data).totalUSDUnits,
      daily: getDailyUSDUnits(result.data, Math.floor(Date.now() / 1000)),
    }),
    staleTime: 60 * 1000,
  })

  const balance = Number(props.owner.usd_balance) * USD_UNITS_PER_DOLLAR
  const daily = recentUsage.data?.daily ?? 0
  const health = getHealthLevel(balance, daily)

  return (
    <Card>
      <CardHeader>
        <h3 className='text-muted-foreground'>{t('USD wallet')}</h3>
        <CardTitle className='text-2xl font-semibold tabular-nums'>
          {props.owner.usd_balance} USD
        </CardTitle>
        <CardAction>
          <Button render={<Link to='/wallet' />}>
            {t('USD ledger')}
            <ArrowRight data-icon='inline-end' />
          </Button>
        </CardAction>
      </CardHeader>
      <CardContent className='grid grid-cols-2 gap-1.5 sm:gap-3 lg:grid-cols-4'>
        <StatCard
          title={t('Runway')}
          value={formatRunway(t, balance, daily)}
          description={t(HEALTH_CONFIG[health].labelKey)}
          icon={health === 'healthy' ? ShieldCheck : TrendingDown}
          tone='accent-2'
          loading={recentUsage.isPending}
          error={recentUsage.isError}
          compactMobile
        />
        <StatCard
          title={t('Last 24h usage')}
          value={formatUSDUnits(recentUsage.data?.units ?? 0)}
          description={t('Consumed in the last 24 hours')}
          icon={Flame}
          tone='accent-1'
          loading={recentUsage.isPending}
          error={recentUsage.isError}
          compactMobile
        />
        <StatCard
          title={t('Historical Usage')}
          value={formatUSDAmount(props.owner.usd_used)}
          description={t('Total consumed')}
          icon={TrendingUp}
          tone='accent-2'
          compactMobile
        />
        <StatCard
          title={t('Request Count')}
          value={formatNumber(props.owner.request_count)}
          description={t('Total requests made')}
          icon={Activity}
          tone='accent-3'
          compactMobile
        />
      </CardContent>
    </Card>
  )
}
