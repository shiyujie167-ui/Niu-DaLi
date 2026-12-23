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
import { Bell, ChartLine, Link2, Pencil, Trash2 } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { toIntlLocale } from '@/i18n/languages'
import { formatLocalCurrencyAmount, formatUSDAmount } from '@/lib/currency'
import { formatTimestampRelative } from '@/lib/format'
import { cn } from '@/lib/utils'

import {
  balanceMonitorKindLabel,
  balanceMonitorWindowReason,
  formatCoveredHours,
} from '../lib'
import type { BalanceMonitorSite } from '../types'

const STALE_AFTER_SECONDS = 15 * 60

export function SiteCard(props: {
  site: BalanceMonitorSite
  onOpenDetail: () => void
  onEdit: () => void
  onBindChannels: () => void
  onAlert: () => void
  onDelete: () => void
}) {
  const { i18n, t } = useTranslation()
  const site = props.site
  const latest = site.latest
  const siteWindow = site.window
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const stale =
    latest?.ok === true && Date.now() / 1000 - latest.ts > STALE_AFTER_SECONDS
  const online = latest?.ok === true && !stale
  // 登录令牌过期后，后端改用绑定渠道的 API Key 查余额；提示管理员余额从哪来。
  const tokenExpiredButSampling =
    site.kind === 'sub2api' &&
    latest?.ok === true &&
    site.credential_expires_at > 0 &&
    site.credential_expires_at < Date.now() / 1000
  const profitPositive = (siteWindow?.profit_cny ?? 0) >= 0
  let statusDotClass = 'bg-muted-foreground/30'
  if (online) statusDotClass = 'bg-success'
  else if (latest?.ok) statusDotClass = 'bg-warning'
  else if (latest) statusDotClass = 'bg-destructive'

  return (
    <div className='bg-card flex flex-col overflow-hidden rounded-xl border shadow-xs'>
      <div className='flex items-start justify-between gap-2 p-4 pb-3'>
        <div className='min-w-0'>
          <div className='flex min-w-0 items-center gap-1.5'>
            <span
              className={cn('size-2 shrink-0 rounded-full', statusDotClass)}
            />
            <span className='truncate text-sm font-semibold'>{site.name}</span>
            <Badge variant='outline' className='shrink-0'>
              {balanceMonitorKindLabel(site.kind)}
            </Badge>
            {site.alerting && (
              <Badge variant='destructive' className='shrink-0'>
                {t('Low balance')}
              </Badge>
            )}
            {!site.enabled && (
              <Badge variant='secondary' className='shrink-0'>
                {t('Disabled')}
              </Badge>
            )}
          </div>
          <a
            href={site.base_url}
            target='_blank'
            rel='noreferrer'
            className='text-muted-foreground hover:text-foreground mt-1 block truncate text-xs'
          >
            {site.base_url}
          </a>
        </div>
        <span className='text-muted-foreground shrink-0 text-xs'>
          {latest ? formatTimestampRelative(latest.ts, 'seconds', locale) : '-'}
        </span>
      </div>

      <div className='px-4 pb-3'>
        <div className='text-2xl font-semibold tracking-tight tabular-nums'>
          {latest?.ok ? formatLocalCurrencyAmount(latest.balance) : '—'}
        </div>
        <div className='text-muted-foreground mt-0.5 text-xs'>
          {t('Upstream balance')}
        </div>
        {latest && !latest.ok ? (
          <p
            className='text-destructive mt-2 line-clamp-2 text-xs'
            title={latest.error}
          >
            {latest.error || t('Sampling failed')}
          </p>
        ) : null}
        {tokenExpiredButSampling ? (
          <p className='text-muted-foreground mt-2 text-xs'>
            {t(
              'The saved sign-in token expired. The balance is read with the API keys of the bound channels.'
            )}
          </p>
        ) : null}
      </div>

      {siteWindow?.available ? (
        <>
          <div className='grid grid-cols-3 divide-x border-t'>
            <SiteStat
              label={t('Revenue')}
              value={formatLocalCurrencyAmount(siteWindow.revenue_cny)}
              note={
                siteWindow.revenue_usd > 0
                  ? t('Incl. {{amount}}', {
                      amount: formatUSDAmount(siteWindow.revenue_usd),
                    })
                  : undefined
              }
            />
            <SiteStat
              label={t('Cost')}
              value={formatLocalCurrencyAmount(siteWindow.cost_cny)}
            />
            <SiteStat
              label={t('Profit')}
              value={formatLocalCurrencyAmount(siteWindow.profit_cny)}
              tone={profitPositive ? 'success' : 'danger'}
            />
          </div>
          <div className='text-muted-foreground flex items-center justify-between border-t px-4 py-2 text-[11px]'>
            <span>
              {formatCoveredHours(
                siteWindow.covered_hours,
                siteWindow.hours,
                t
              )}
            </span>
            <span>
              {t('{{count}} requests', { count: siteWindow.requests })}
            </span>
          </div>
        </>
      ) : (
        <div className='text-muted-foreground border-t px-4 py-3 text-xs'>
          {balanceMonitorWindowReason(siteWindow?.reason, t)}
        </div>
      )}

      <div className='mt-auto flex items-center justify-between gap-1 border-t p-2'>
        <Button variant='ghost' size='sm' onClick={props.onOpenDetail}>
          <ChartLine />
          {t('Details')}
        </Button>
        <div className='flex items-center'>
          <Button variant='ghost' size='sm' onClick={props.onBindChannels}>
            <Link2 />
            {t('Channels')} ({site.channel_ids.length})
          </Button>
          <Button
            variant='ghost'
            size='icon-sm'
            aria-label={t('Balance alert')}
            title={
              site.alert_threshold > 0
                ? t('Alert below {{amount}}', {
                    amount: formatLocalCurrencyAmount(site.alert_threshold),
                  })
                : t('Balance alert')
            }
            className={cn(site.alert_threshold > 0 && 'text-primary')}
            onClick={props.onAlert}
          >
            <Bell />
          </Button>
          <Button
            variant='ghost'
            size='icon-sm'
            aria-label={t('Edit')}
            onClick={props.onEdit}
          >
            <Pencil />
          </Button>
          <Button
            variant='ghost'
            size='icon-sm'
            className='text-destructive hover:text-destructive'
            aria-label={t('Delete')}
            onClick={props.onDelete}
          >
            <Trash2 />
          </Button>
        </div>
      </div>
    </div>
  )
}

function SiteStat(props: {
  label: string
  value: string
  note?: string
  tone?: 'success' | 'danger'
}) {
  return (
    <div className='px-2 py-2.5 text-center'>
      <div
        className={cn(
          'text-sm font-medium tabular-nums',
          props.tone === 'success' && 'text-success',
          props.tone === 'danger' && 'text-destructive'
        )}
      >
        {props.value}
      </div>
      <div className='text-muted-foreground mt-0.5 text-[11px]'>
        {props.label}
      </div>
      {props.note && (
        <div className='text-muted-foreground text-[11px] tabular-nums'>
          {props.note}
        </div>
      )}
    </div>
  )
}
