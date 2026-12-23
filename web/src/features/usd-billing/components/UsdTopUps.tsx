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
import { useInfiniteQuery } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'

import { StaticDataTable } from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { formatTimestampToDate } from '@/lib/format'

import { loadAccount } from '../api'

/** The top-ups on their own: in the ledger the charges bury them. */
export function UsdTopUps(props: { id: number; target: number | 'self' }) {
  const { t } = useTranslation()
  const query = useInfiniteQuery({
    queryKey: ['usd-billing', props.id, props.target, 'credit'],
    queryFn: ({ pageParam }) => loadAccount(props.target, pageParam, 'credit'),
    initialPageParam: 0,
    getNextPageParam: (page, _pages, offset) =>
      page.has_more ? offset + page.entries.length : undefined,
    gcTime: 0,
    refetchOnWindowFocus: false,
    retry: false,
  })
  const pages = query.data?.pages ?? []
  // A top-up arriving between two offset reads can show up on both pages.
  const topUps = new Map(
    pages.flatMap((page) => page.entries).map((row) => [row.id, row])
  )
  return (
    <>
      <h3 className='font-semibold'>{t('Top-up records')}</h3>
      {query.isPending && <LoadingState />}
      {query.isError && (
        <ErrorState className='min-h-32' onRetry={() => void query.refetch()} />
      )}
      {query.data && (
        <StaticDataTable
          data={[...topUps.values()]}
          getRowKey={(row) => row.id}
          emptyContent={t('No records')}
          tableProps={{ 'aria-label': t('Top-up records') }}
          columns={[
            {
              id: 'time',
              header: t('Time'),
              cell: (row) => formatTimestampToDate(row.created_at),
            },
            {
              id: 'amount',
              header: t('Amount'),
              cell: (row) => (
                <span className='font-medium tabular-nums'>
                  {row.amount} USD
                </span>
              ),
            },
            {
              id: 'balance',
              header: t('Balance after top-up'),
              cell: (row) => (
                <span className='tabular-nums'>{row.balance} USD</span>
              ),
            },
            {
              id: 'reference',
              header: t('Order ID'),
              cell: (row) => (
                <div className='max-w-64 min-w-32 break-all whitespace-normal'>
                  {row.reference}
                </div>
              ),
            },
          ]}
        />
      )}
      {query.hasNextPage && (
        <Button
          variant='outline'
          disabled={query.isFetching}
          onClick={() => void query.fetchNextPage()}
        >
          {t('More')}
        </Button>
      )}
    </>
  )
}
