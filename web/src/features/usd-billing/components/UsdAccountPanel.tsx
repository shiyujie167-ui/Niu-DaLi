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
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query'
import { useTranslation } from 'react-i18next'

import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import {
  Card,
  CardHeader,
  CardTitle,
  CardAction,
  CardContent,
} from '@/components/ui/card'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import { loadAccount } from '../api'
import { AdminForms } from './AdminForms'
import { UsdLedger } from './UsdLedger'
import { UsdReprices } from './UsdReprices'
import { UsdTopUps } from './UsdTopUps'

type AccountPanelProps = { id: number; adminUsername?: string }

export function UsdAccountPanel(props: AccountPanelProps) {
  const { t, i18n } = useTranslation()
  const client = useQueryClient()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const target = props.adminUsername === undefined ? 'self' : props.id
  const query = useInfiniteQuery({
    queryKey: ['usd-billing', props.id, target],
    queryFn: ({ pageParam }) => loadAccount(target, pageParam),
    initialPageParam: 0,
    getNextPageParam: (page, _pages, offset) =>
      page.has_more && page.entries.length
        ? offset + page.entries.length
        : undefined,
    gcTime: 0,
    refetchOnWindowFocus: false,
    retry: false,
  })
  if (query.isPending) return <LoadingState />
  const account = query.data?.pages[0]
  if (!account || (target === 'self' && !account.enabled)) {
    return <ErrorState onRetry={() => void query.refetch()} />
  }

  // Entries are newest first. A credit arriving between two offset reads
  // can put the same transaction on both pages; show it only once.
  const entries = new Map(
    query.data?.pages
      .flatMap((page) => page.entries)
      .map((row) => [row.id, row])
  )
  const configured = account.enabled || account.prepared === true
  const groups = account.groups.filter((group) =>
    Object.hasOwn(account.rates, group)
  )
  return (
    <div className='space-y-4 text-sm'>
      <Card>
        <CardHeader>
          <div className='text-muted-foreground'>{t('USD wallet')}</div>
          <CardTitle className='text-xl font-semibold tabular-nums'>
            {configured ? `${account.balance} USD` : t('Not configured')}
          </CardTitle>
          <CardAction>
            <Button
              variant='outline'
              size='sm'
              disabled={query.isFetching}
              onClick={() =>
                void client.invalidateQueries({
                  queryKey: ['usd-billing', props.id],
                })
              }
            >
              {t('Refresh')}
            </Button>
          </CardAction>
        </CardHeader>
        <CardContent className='space-y-2'>
          {account.prepared && (
            <p className='font-medium'>
              {t(
                'Not switched yet. The customer still uses the original wallet.'
              )}
            </p>
          )}
          {account.held && account.held !== '0' && (
            <p>
              {t('Pre-consumed')}: {account.held} USD
            </p>
          )}
          {target === 'self' && !!account.models?.length && (
            <p>{t('Manual top-up')}: 1 U = 1 USD</p>
          )}
          {configured && (
            <>
              <p>{t('Share of official USD price')}</p>
              <div className='flex flex-wrap gap-2'>
                {groups.map((group) => (
                  <span
                    key={group}
                    className='bg-muted rounded-md px-2 py-1 break-all'
                  >
                    {group} · {formatNumber(account.rates[group] / 100, locale)}
                    %
                  </span>
                ))}
                {!groups.length && (
                  <strong className='text-destructive'>
                    {t('No rates: all requests are blocked.')}
                  </strong>
                )}
              </div>
            </>
          )}
          <p className='text-muted-foreground'>
            {t('Only the listed groups and models can be used.')}
          </p>
          <div className='max-h-36 overflow-auto break-words'>
            <span className='font-medium'>
              {t('Model')}
              {account.price_version && ` · ${account.price_version}`}:{' '}
            </span>
            {account.models?.join(' · ') || t('USD billing unavailable')}
          </div>
        </CardContent>
      </Card>
      {query.isError && (
        <p role='alert' className='text-destructive'>
          {t('Refresh and check the ledger before retrying.')}
        </p>
      )}
      {props.adminUsername !== undefined && (
        <AdminForms
          key={JSON.stringify([
            props.id,
            account.enabled,
            account.version,
            account.groups,
          ])}
          account={account}
          username={props.adminUsername}
          id={props.id}
        />
      )}
      {props.adminUsername !== undefined && account.enabled && (
        <UsdReprices
          key={`${props.id}-${account.version}`}
          id={props.id}
          username={props.adminUsername}
        />
      )}
      {configured && (
        <>
          <UsdTopUps id={props.id} target={target} />
          <h3 className='font-semibold'>{t('USD ledger')}</h3>
          <UsdLedger entries={[...entries.values()]} />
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
      )}
    </div>
  )
}
