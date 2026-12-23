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
import {
  ArrowDownRight,
  ArrowUpRight,
  CircleDollarSign,
  Wallet,
} from 'lucide-react'
import type { ReactNode } from 'react'
import { useTranslation } from 'react-i18next'

import { formatLocalCurrencyAmount, formatUSDAmount } from '@/lib/currency'
import { cn } from '@/lib/utils'

import { formatCoveredHours, formatPercent } from '../lib'
import type { BalanceMonitorTotals } from '../types'

export function SummaryTiles(props: {
  totals: BalanceMonitorTotals
  /** 美元收入折人民币的固定价 */
  cnyPerUSD: number
  sampleInterval: number
  /** 所选时间段的长度（小时） */
  hours: number
}) {
  const { t } = useTranslation()
  const totals = props.totals
  const margin =
    totals.revenue_cny > 0 ? totals.profit_cny / totals.revenue_cny : null

  return (
    <div className='space-y-2'>
      <div className='grid grid-cols-2 gap-3 lg:grid-cols-4'>
        <SummaryTile
          label={t('Upstream balance')}
          value={formatLocalCurrencyAmount(totals.balance_cny)}
          hint={t('{{online}} of {{total}} online', {
            online: totals.online,
            total: totals.sites,
          })}
          icon={<Wallet className='size-4' />}
        />
        <SummaryTile
          label={t('Revenue')}
          value={formatLocalCurrencyAmount(totals.revenue_cny)}
          hint={
            totals.revenue_usd > 0
              ? t('Incl. {{amount}} at ¥{{rate}} per $1', {
                  amount: formatUSDAmount(totals.revenue_usd),
                  rate: props.cnyPerUSD,
                })
              : t('Net quota of bound channels')
          }
          icon={<ArrowUpRight className='size-4' />}
        />
        <SummaryTile
          label={t('Cost')}
          value={formatLocalCurrencyAmount(totals.cost_cny)}
          hint={t('Estimated from upstream balance drops')}
          icon={<ArrowDownRight className='size-4' />}
        />
        <SummaryTile
          label={t('Profit')}
          value={formatLocalCurrencyAmount(totals.profit_cny)}
          hint={
            margin == null
              ? t('Waiting for samples')
              : t('Margin {{value}}', { value: formatPercent(margin) })
          }
          icon={<CircleDollarSign className='size-4' />}
          tone={totals.profit_cny >= 0 ? 'success' : 'danger'}
        />
      </div>
      <p className='text-muted-foreground flex flex-wrap items-center gap-x-3 text-xs'>
        <span>
          {t('Sampled every {{seconds}}s', {
            seconds: props.sampleInterval,
          })}
        </span>
        <span>{formatCoveredHours(totals.covered_hours, props.hours, t)}</span>
      </p>
    </div>
  )
}

function SummaryTile(props: {
  label: string
  value: string
  hint: string
  icon: ReactNode
  tone?: 'success' | 'danger'
}) {
  return (
    <div className='bg-card rounded-xl border p-3 shadow-xs sm:p-4'>
      <div className='text-muted-foreground flex items-center gap-1.5 text-xs'>
        {props.icon}
        <span className='truncate'>{props.label}</span>
      </div>
      <div
        className={cn(
          'mt-1.5 text-xl font-semibold tracking-tight tabular-nums sm:text-2xl',
          props.tone === 'success' && 'text-success',
          props.tone === 'danger' && 'text-destructive'
        )}
      >
        {props.value}
      </div>
      <div className='text-muted-foreground mt-0.5 truncate text-[11px]'>
        {props.hint}
      </div>
    </div>
  )
}
