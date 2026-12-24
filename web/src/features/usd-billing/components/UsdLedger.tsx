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
import { useTranslation } from 'react-i18next'

import { StaticDataTable } from '@/components/data-table'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber, formatTimestampToDate } from '@/lib/format'

import type { UsdEntry } from '../api'

export function UsdLedger(props: { entries: UsdEntry[] }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const kinds = {
    credit: t('Top-up'),
    reserve: t('Pre-consumed'),
    settle: t('Settlement'),
    refund: t('Refund'),
    reprice: t('Price correction'),
  }
  return (
    <StaticDataTable
      data={props.entries}
      getRowKey={(row) => row.id}
      emptyContent={t('No records')}
      tableProps={{ 'aria-label': t('USD ledger') }}
      columns={[
        {
          id: 'type',
          header: t('Type'),
          cell: (row) => (
            <div>
              <div className='font-medium'>{kinds[row.kind]}</div>
              <time className='text-muted-foreground text-xs'>
                {formatTimestampToDate(row.created_at)}
              </time>
            </div>
          ),
        },
        {
          id: 'delta',
          header: t('Balance change'),
          cell: (row) => (
            <div className='tabular-nums'>
              <div className='font-medium'>{row.delta} USD</div>
              <div className='text-muted-foreground text-xs'>
                {t('Balance')}: {row.balance} USD
              </div>
            </div>
          ),
        },
        {
          id: 'amount',
          header: t('Amount'),
          cell: (row) => {
            if (row.kind !== 'settle' || !row.list_usd) {
              return `${row.amount} USD`
            }
            return (
              <div className='tabular-nums'>
                <div className='font-medium'>{row.amount} USD</div>
                <div className='text-muted-foreground text-xs'>
                  {t('List price')}: {row.list_usd} USD
                </div>
              </div>
            )
          },
        },
        {
          id: 'model',
          header: t('Model'),
          cell: (row) => (
            <div>
              {row.model || '—'}
              <div className='text-muted-foreground text-xs'>
                {row.group}{' '}
                {row.rate_bps > 0 &&
                  `${formatNumber(row.rate_bps / 100, locale)}%`}
              </div>
            </div>
          ),
        },
        {
          id: 'reference',
          header: `${t('Order ID')} / ${t('Request ID')}`,
          cell: (row) => (
            <div className='max-w-64 break-all whitespace-normal'>
              {row.reference}
              <div className='text-muted-foreground text-xs'>
                {row.price_version}
              </div>
            </div>
          ),
        },
      ]}
    />
  )
}
