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
  keepPreviousData,
  useMutation,
  useQuery,
  useQueryClient,
} from '@tanstack/react-query'
import { VChart } from '@visactor/react-vchart'
import { RefreshCw } from 'lucide-react'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import {
  sideDrawerContentClassName,
  sideDrawerFooterClassName,
  sideDrawerHeaderClassName,
} from '@/components/drawer-layout'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from '@/components/ui/sheet'
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table'
import { toIntlLocale } from '@/i18n/languages'
import { formatLocalCurrencyAmount, formatUSDAmount } from '@/lib/currency'
import { useChartTheme } from '@/lib/use-chart-theme'
import { cn } from '@/lib/utils'
import { VCHART_OPTION } from '@/lib/vchart'

import { getBalanceMonitorSiteDetail, refreshBalanceMonitor } from '../api'
import {
  balanceMonitorKindLabel,
  balanceMonitorQueryKeys,
  balanceMonitorRangeParams,
  balanceMonitorWindowReason,
  formatCoveredHours,
  formatPercent,
} from '../lib'
import type { BalanceMonitorWindow } from '../types'
import {
  BalanceMonitorRangePicker,
  type BalanceMonitorRange,
} from './range-picker'

export function SiteDetailSheet(props: {
  siteId: number | null
  /** 和总览共用的时间段，null 是默认的今天 0 点到现在 */
  range: BalanceMonitorRange | null
  onRangeChange: (range: BalanceMonitorRange | null) => void
  onOpenChange: (open: boolean) => void
}) {
  const { i18n, t } = useTranslation()
  const client = useQueryClient()
  const id = props.siteId
  const rangeParams = balanceMonitorRangeParams(props.range)

  const query = useQuery({
    queryKey: balanceMonitorQueryKeys.detail(id ?? 0, rangeParams),
    queryFn: () => getBalanceMonitorSiteDetail(id as number, rangeParams),
    placeholderData: keepPreviousData,
    enabled: id != null,
  })

  const refresh = useMutation({
    mutationFn: () => refreshBalanceMonitor(id ?? undefined),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['balance-monitor'] })
      toast.success(t('Sampled just now'))
    },
  })

  // keepPreviousData 会在换上游时短暂留着上一个上游的数据，只用 id 对得上的那份。
  const site = query.data?.site.id === id ? query.data?.site : undefined
  const window = site?.window

  return (
    <Sheet open={id != null} onOpenChange={props.onOpenChange}>
      <SheetContent className={sideDrawerContentClassName('sm:max-w-2xl')}>
        <SheetHeader className={sideDrawerHeaderClassName()}>
          <SheetTitle className='flex items-center gap-2 pr-6'>
            <span className='truncate'>
              {site?.name ?? t('Upstream details')}
            </span>
            {site && (
              <span className='text-muted-foreground shrink-0 text-xs font-normal'>
                {balanceMonitorKindLabel(site.kind)}
              </span>
            )}
          </SheetTitle>
          <SheetDescription className='truncate'>
            {site?.base_url ?? ''}
          </SheetDescription>
        </SheetHeader>

        <div className='min-h-0 flex-1 space-y-5 overflow-y-auto px-4 py-4 sm:px-6'>
          <BalanceMonitorRangePicker
            range={props.range}
            onChange={props.onRangeChange}
          />
          {(query.isPending || (query.data && !site)) && <LoadingState />}
          {!query.isPending && query.isError && (
            <ErrorState
              description={t('Failed to load upstream details')}
              onRetry={() => void query.refetch()}
            />
          )}
          {!query.isPending && !query.isError && site && (
            <>
              <WindowSummary window={window} />

              <section className='space-y-2'>
                <h3 className='text-sm font-semibold'>{t('Balance trend')}</h3>
                <BalanceTrendChart
                  history={query.data?.history ?? []}
                  locale={toIntlLocale(i18n.resolvedLanguage || i18n.language)}
                />
              </section>

              <section className='space-y-2'>
                <h3 className='text-sm font-semibold'>{t('Channel usage')}</h3>
                {window?.available && (window.channels?.length ?? 0) > 0 ? (
                  <div className='rounded-lg border'>
                    <Table>
                      <TableHeader>
                        <TableRow>
                          <TableHead>{t('Channel')}</TableHead>
                          <TableHead className='text-end'>
                            {t('Requests')}
                          </TableHead>
                          <TableHead className='text-end'>
                            {t('Revenue')}
                          </TableHead>
                        </TableRow>
                      </TableHeader>
                      <TableBody>
                        {window.channels?.map((channel) => (
                          <TableRow key={channel.channel_id}>
                            <TableCell className='max-w-0'>
                              <div className='truncate'>
                                {channel.name || '-'}
                                <span className='text-muted-foreground ms-1 text-xs'>
                                  #{channel.channel_id}
                                </span>
                              </div>
                            </TableCell>
                            <TableCell className='text-end tabular-nums'>
                              {channel.requests}
                            </TableCell>
                            <TableCell className='text-end tabular-nums'>
                              {formatLocalCurrencyAmount(channel.revenue_cny)}
                              {channel.revenue_usd > 0 && (
                                <div className='text-muted-foreground text-xs'>
                                  {t('Incl. {{amount}}', {
                                    amount: formatUSDAmount(
                                      channel.revenue_usd
                                    ),
                                  })}
                                </div>
                              )}
                            </TableCell>
                          </TableRow>
                        ))}
                      </TableBody>
                    </Table>
                  </div>
                ) : (
                  <p className='text-muted-foreground text-xs'>
                    {window?.available
                      ? t('No channel usage in this window')
                      : balanceMonitorWindowReason(window?.reason, t)}
                  </p>
                )}
              </section>
            </>
          )}
        </div>

        <div
          className={cn(
            sideDrawerFooterClassName(),
            'flex items-center justify-between'
          )}
        >
          <span className='text-muted-foreground text-xs'>
            {query.dataUpdatedAt
              ? t('Updated {{time}}', {
                  time: new Date(query.dataUpdatedAt).toLocaleTimeString(
                    toIntlLocale(i18n.resolvedLanguage || i18n.language)
                  ),
                })
              : null}
          </span>
          <Button
            variant='outline'
            size='sm'
            disabled={refresh.isPending || id == null}
            onClick={() => refresh.mutate()}
          >
            <RefreshCw
              className={refresh.isPending ? 'animate-spin' : undefined}
            />
            {t('Sample now')}
          </Button>
        </div>
      </SheetContent>
    </Sheet>
  )
}

function WindowSummary(props: { window?: BalanceMonitorWindow }) {
  const { t } = useTranslation()
  const window = props.window

  if (!window?.available) {
    return (
      <div className='bg-muted/40 text-muted-foreground rounded-lg border px-3 py-2 text-xs'>
        {balanceMonitorWindowReason(window?.reason, t)}
      </div>
    )
  }

  return (
    <div className='space-y-3'>
      <div className='grid grid-cols-2 gap-2 sm:grid-cols-4'>
        <Metric
          label={t('Revenue')}
          value={formatLocalCurrencyAmount(window.revenue_cny)}
          note={
            window.revenue_usd > 0
              ? t('Incl. {{amount}}', {
                  amount: formatUSDAmount(window.revenue_usd),
                })
              : undefined
          }
        />
        <Metric
          label={t('Cost')}
          value={formatLocalCurrencyAmount(window.cost_cny)}
        />
        <Metric
          label={t('Profit')}
          value={formatLocalCurrencyAmount(window.profit_cny)}
          tone={window.profit_cny >= 0 ? 'success' : 'danger'}
        />
        <Metric label={t('Margin')} value={formatPercent(window.margin)} />
      </div>
      <div className='text-muted-foreground flex flex-wrap gap-x-4 gap-y-1 text-xs'>
        <span>{formatCoveredHours(window.covered_hours, window.hours, t)}</span>
        <span>{t('{{count}} requests', { count: window.requests })}</span>
        <span>{t('{{count}} samples', { count: window.samples })}</span>
        {window.topup_cny > 0 && (
          <span>
            {t('Top-up {{value}}', {
              value: formatLocalCurrencyAmount(window.topup_cny),
            })}
          </span>
        )}
      </div>
    </div>
  )
}

function Metric(props: {
  label: string
  value: string
  note?: string
  tone?: 'success' | 'danger'
}) {
  return (
    <div className='rounded-lg border px-3 py-2'>
      <div
        className={cn(
          'text-sm font-semibold tabular-nums',
          props.tone === 'success' && 'text-success',
          props.tone === 'danger' && 'text-destructive'
        )}
      >
        {props.value}
      </div>
      <div className='text-muted-foreground mt-0.5 text-xs'>{props.label}</div>
      {props.note && (
        <div className='text-muted-foreground text-xs tabular-nums'>
          {props.note}
        </div>
      )}
    </div>
  )
}

function BalanceTrendChart(props: {
  history: { ts: number; ok: boolean; balance: number }[]
  locale?: string
}) {
  const { t } = useTranslation()
  const { resolvedTheme, themeReady } = useChartTheme()

  const spec = useMemo(() => {
    const points = props.history.filter((item) => item.ok)
    if (points.length === 0) return null
    const step = Math.max(1, Math.ceil(points.length / 360))
    const sampled = points.filter(
      (_, index) => index % step === 0 || index === points.length - 1
    )
    const formatter = new Intl.DateTimeFormat(props.locale, {
      month: 'numeric',
      day: 'numeric',
      hour: '2-digit',
      minute: '2-digit',
    })
    const data = sampled.map((item) => ({
      time: formatter.format(new Date(item.ts * 1000)),
      balance: item.balance,
    }))
    const textColor =
      resolvedTheme === 'dark'
        ? 'rgba(255, 255, 255, 0.68)'
        : 'rgba(15, 23, 42, 0.58)'
    const gridColor =
      resolvedTheme === 'dark'
        ? 'rgba(255, 255, 255, 0.12)'
        : 'rgba(15, 23, 42, 0.12)'
    return {
      type: 'line' as const,
      data: [{ id: 'balance', values: data }],
      xField: 'time',
      yField: 'balance',
      smooth: true,
      line: { style: { stroke: '#3b82f6', lineWidth: 2 } },
      point: {
        visible: sampled.length <= 120,
        style: { size: 3, stroke: '#ffffff', lineWidth: 1 },
      },
      legends: { visible: false },
      tooltip: {
        mark: {
          title: { value: (datum: { time: string }) => datum.time },
          content: [
            {
              key: t('Balance'),
              value: (datum: { balance: number }) =>
                formatLocalCurrencyAmount(datum.balance),
            },
          ],
        },
      },
      axes: [
        {
          orient: 'bottom',
          label: {
            autoHide: true,
            autoRotate: false,
            style: { fill: textColor, fontSize: 10 },
          },
          tick: { visible: false },
        },
        {
          orient: 'left',
          label: { style: { fill: textColor, fontSize: 10 } },
          grid: {
            visible: true,
            style: { lineDash: [3, 3], stroke: gridColor },
          },
        },
      ],
    }
  }, [props.history, props.locale, resolvedTheme, t])

  if (!spec) {
    return (
      <div className='text-muted-foreground flex h-48 items-center justify-center rounded-lg border text-xs'>
        {t('No samples in this window')}
      </div>
    )
  }

  return (
    <div className='h-56'>
      {themeReady && (
        <VChart
          key={`balance-trend-${resolvedTheme}`}
          spec={{
            ...spec,
            theme: resolvedTheme === 'dark' ? 'dark' : 'light',
            background: 'transparent',
          }}
          option={VCHART_OPTION}
        />
      )}
    </div>
  )
}
