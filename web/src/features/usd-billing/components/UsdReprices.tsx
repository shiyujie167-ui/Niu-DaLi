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
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { StaticDataTable } from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { Button } from '@/components/ui/button'
import { CompactDateTimeRangePicker } from '@/features/usage-logs/components/compact-date-time-range-picker'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestampToDate } from '@/lib/format'

import {
  loadReprices,
  previewReprice,
  restoreReprice,
  startReprice,
  type UsdReprice,
  type UsdRepricePreview,
} from '../api'

type Pending =
  | { kind: 'start'; preview: UsdRepricePreview }
  | { kind: 'restore'; reprice: UsdReprice }

const isRunning = (row: UsdReprice) =>
  row.status === 'applying' || row.status === 'restoring'

/** Corrects past charges after a rate was set wrong. */
export function UsdReprices(props: { id: number; username: string }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const client = useQueryClient()
  const [range, setRange] = useState<{ start?: Date; end?: Date }>({})
  const [pending, setPending] = useState<Pending | null>(null)
  const queryKey = ['usd-reprices', props.id]
  const refreshAccount = () =>
    client.invalidateQueries({ queryKey: ['usd-billing', props.id] })

  const history = useQuery({
    queryKey,
    queryFn: async () => {
      const before = client.getQueryData<UsdReprice[]>(queryKey)
      const rows = await loadReprices(props.id)
      // The ledger shows the new amounts once the records are rewritten.
      if (before?.some(isRunning) && !rows.some(isRunning)) {
        void refreshAccount()
      }
      return rows
    },
    refetchInterval: (query) =>
      query.state.data?.some(isRunning) ? 2000 : false,
    gcTime: 0,
    refetchOnWindowFocus: false,
    retry: false,
  })
  const preview = useMutation({
    mutationFn: () =>
      previewReprice(props.id, {
        since: range.start && Math.floor(range.start.getTime() / 1000),
        // The picker includes the last second, the server does not.
        until: range.end && Math.floor(range.end.getTime() / 1000) + 1,
      }),
    retry: false,
  })
  const mutation = useMutation({
    mutationFn: (action: Pending) =>
      action.kind === 'start'
        ? startReprice(props.id, action.preview)
        : restoreReprice(props.id, action.reprice.id),
    retry: false,
    onSuccess: () => toast.success(t('Success')),
    onSettled: async () => {
      setPending(null)
      preview.reset()
      await Promise.all([
        client.invalidateQueries({ queryKey }),
        refreshAccount(),
      ])
    },
  })

  const rows = history.data ?? []
  const busy = mutation.isPending || rows.some(isRunning)
  const found = preview.data
  // Only the latest correction can be undone: a later one builds on it.
  const latest = rows.find((row) => row.status !== 'restored')
  const statuses = {
    applying: t('Rewriting records'),
    applied: t('Completed'),
    restoring: t('Restoring records'),
    restored: t('Restored'),
  }
  const amounts = pending?.kind === 'start' ? pending.preview : pending?.reprice
  const deducted =
    !!amounts && Number(amounts.difference) > 0 === (pending?.kind === 'start')
  const change = amounts?.difference.replace('-', '')
  const title =
    pending?.kind === 'restore'
      ? t('Restore original charges')
      : t('Recalculate past charges')

  return (
    <section className='space-y-3 border-t pt-4'>
      <h3 className='font-medium'>{t('Recalculate past charges')}</h3>
      <p className='text-muted-foreground text-sm'>
        {t(
          'Recalculates charges made at other rates with the current rates. The difference is deducted from the USD balance or returned to it. Without a time range it covers all charges.'
        )}
      </p>
      <div className='flex flex-wrap items-center gap-2'>
        <CompactDateTimeRangePicker
          start={range.start}
          end={range.end}
          className='w-full sm:w-auto'
          onChange={(next) => {
            setRange(next)
            preview.reset()
          }}
        />
        <Button
          type='button'
          variant='outline'
          disabled={busy || preview.isPending}
          onClick={() => preview.mutate()}
        >
          {t('Preview')}
        </Button>
      </div>
      {found && (
        <div className='space-y-3'>
          {found.entries === 0 ? (
            <p>{t('No charges need to be corrected.')}</p>
          ) : (
            <>
              <StaticDataTable
                data={found.groups}
                getRowKey={(row) => `${row.group}-${row.old_rate_bps}`}
                tableProps={{ 'aria-label': t('Recalculate past charges') }}
                columns={[
                  {
                    id: 'group',
                    header: t('Group'),
                    cell: (row) => (
                      <div>
                        <div className='break-all whitespace-normal'>
                          {row.group}
                        </div>
                        <div className='text-muted-foreground text-xs'>
                          {formatNumber(row.old_rate_bps / 100, locale)}% →{' '}
                          {formatNumber(row.new_rate_bps / 100, locale)}%
                        </div>
                      </div>
                    ),
                  },
                  {
                    id: 'entries',
                    header: t('Requests'),
                    cell: (row) => formatNumber(row.entries, locale),
                  },
                  {
                    id: 'amount',
                    header: t('Amount'),
                    cell: (row) => (
                      <span className='tabular-nums'>
                        {row.charged} → {row.corrected} USD
                      </span>
                    ),
                  },
                  {
                    id: 'difference',
                    header: t('Difference'),
                    cell: (row) => (
                      <span className='font-medium tabular-nums'>
                        {row.difference} USD
                      </span>
                    ),
                  },
                ]}
              />
              <p className='font-medium tabular-nums'>
                {t('Requests')}: {formatNumber(found.entries, locale)} ·{' '}
                {found.charged} → {found.corrected} USD · {t('Difference')}{' '}
                {found.difference} USD
              </p>
            </>
          )}
          {found.skipped > 0 && (
            <p className='text-muted-foreground'>
              {t(
                'Left unchanged because the amount does not follow from the list price: {{total}}',
                { total: formatNumber(found.skipped, locale) }
              )}
            </p>
          )}
          {found.entries > 0 && (
            <Button
              type='button'
              disabled={busy}
              onClick={() => setPending({ kind: 'start', preview: found })}
            >
              {t('Recalculate past charges')}
            </Button>
          )}
        </div>
      )}
      {(preview.isError || mutation.isError) && (
        <p role='alert' className='text-destructive text-sm'>
          {t('Refresh and check the ledger before retrying.')}
        </p>
      )}
      {history.isError && (
        <ErrorState
          className='min-h-32'
          onRetry={() => void history.refetch()}
        />
      )}
      {rows.length > 0 && (
        <ul className='space-y-2' aria-label={t('Price correction')}>
          {rows.map((row) => (
            <li
              key={row.id}
              className='flex flex-wrap items-center justify-between gap-2'
            >
              <div>
                <div className='tabular-nums'>
                  {row.charged} → {row.corrected} USD · {statuses[row.status]}
                  {isRunning(row) &&
                    ` ${formatNumber(row.rewritten, locale)} / ${formatNumber(row.entries, locale)}`}
                </div>
                <time className='text-muted-foreground text-xs'>
                  {formatTimestampToDate(row.created_at)}
                </time>
              </div>
              {row === latest && row.status === 'applied' && (
                <Button
                  type='button'
                  variant='outline'
                  size='sm'
                  disabled={busy}
                  onClick={() => setPending({ kind: 'restore', reprice: row })}
                >
                  {t('Restore original charges')}
                </Button>
              )}
            </li>
          ))}
        </ul>
      )}
      <ConfirmDialog
        open={!!pending}
        onOpenChange={(open) => {
          if (!open && !mutation.isPending) setPending(null)
        }}
        title={title}
        destructive
        desc={
          <div className='space-y-2 [overflow-wrap:anywhere]'>
            <strong>
              {props.username} (ID: {props.id})
            </strong>
            {amounts && (
              <>
                <p className='text-foreground font-medium'>
                  {deducted
                    ? t('Deducted from the USD balance: {{amount}} USD', {
                        amount: change,
                      })
                    : t('Returned to the USD balance: {{amount}} USD', {
                        amount: change,
                      })}
                </p>
                <p>
                  {t('Requests')}: {formatNumber(amounts.entries, locale)}
                </p>
              </>
            )}
            <p>
              {t(
                'The customer sees the changed amounts in the usage logs and one price correction in the USD ledger.'
              )}
            </p>
          </div>
        }
        confirmText={t('Confirm')}
        isLoading={mutation.isPending}
        handleConfirm={() => {
          if (pending && !mutation.isPending) mutation.mutate(pending)
        }}
      />
    </section>
  )
}
