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
import { Bell, Plus, RefreshCw, Wallet } from 'lucide-react'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { ConfirmDialog } from '@/components/confirm-dialog'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'

import {
  deleteBalanceMonitorSite,
  getBalanceMonitorState,
  refreshBalanceMonitor,
} from './api'
import { AlertSettingsDialog } from './components/alert-settings-dialog'
import { ChannelsDialog } from './components/channels-dialog'
import {
  BalanceMonitorRangePicker,
  type BalanceMonitorRange,
} from './components/range-picker'
import { SiteAlertDialog } from './components/site-alert-dialog'
import { SiteCard } from './components/site-card'
import { SiteDetailSheet } from './components/site-detail-sheet'
import { SiteMutateDialog } from './components/site-mutate-dialog'
import { SummaryTiles } from './components/summary-tiles'
import { balanceMonitorQueryKeys, balanceMonitorRangeParams } from './lib'
import type { BalanceMonitorSite } from './types'

export function BalanceMonitor() {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [mutateOpen, setMutateOpen] = useState(false)
  const [alertOpen, setAlertOpen] = useState(false)
  const [alertSite, setAlertSite] = useState<BalanceMonitorSite | null>(null)
  const [editingSite, setEditingSite] = useState<BalanceMonitorSite | null>(
    null
  )
  const [bindingSite, setBindingSite] = useState<BalanceMonitorSite | null>(
    null
  )
  const [detailId, setDetailId] = useState<number | null>(null)
  const [deletingSite, setDeletingSite] = useState<BalanceMonitorSite | null>(
    null
  )
  // null 是默认的今天 0 点到现在；总览和详情共用这个时间段。
  const [range, setRange] = useState<BalanceMonitorRange | null>(null)
  const rangeParams = balanceMonitorRangeParams(range)

  const query = useQuery({
    queryKey: balanceMonitorQueryKeys.stateInRange(rangeParams),
    queryFn: () => getBalanceMonitorState(rangeParams),
    placeholderData: keepPreviousData,
    refetchInterval: 30_000,
    refetchOnWindowFocus: true,
  })

  const refresh = useMutation({
    mutationFn: () => refreshBalanceMonitor(),
    onSuccess: async (result) => {
      await client.invalidateQueries({ queryKey: ['balance-monitor'] })
      toast.success(
        t('Refreshed {{succeeded}} of {{total}} upstreams', {
          succeeded: result.succeeded ?? 0,
          total: result.total ?? 0,
        })
      )
    },
  })

  const remove = useMutation({
    mutationFn: (site: BalanceMonitorSite) => deleteBalanceMonitorSite(site.id),
    onSuccess: async () => {
      await client.invalidateQueries({ queryKey: ['balance-monitor'] })
      toast.success(t('Upstream deleted'))
      setDeletingSite(null)
    },
  })

  const openCreate = () => {
    setEditingSite(null)
    setMutateOpen(true)
  }

  const openEdit = (site: BalanceMonitorSite) => {
    setEditingSite(site)
    setMutateOpen(true)
  }

  const state = query.data
  const sites = state?.sites ?? []

  return (
    <>
      <SectionPageLayout stackActionsOnMobile>
        <SectionPageLayout.Title>
          {t('Balance monitor')}
        </SectionPageLayout.Title>
        <SectionPageLayout.Actions>
          <Button
            variant='outline'
            onClick={() => refresh.mutate()}
            disabled={refresh.isPending || sites.length === 0}
          >
            <RefreshCw
              className={refresh.isPending ? 'animate-spin' : undefined}
            />
            {t('Refresh all')}
          </Button>
          <Button variant='outline' onClick={() => setAlertOpen(true)}>
            <Bell />
            {t('Alert settings')}
          </Button>
          <Button onClick={openCreate}>
            <Plus />
            {t('Add upstream')}
          </Button>
        </SectionPageLayout.Actions>
        <SectionPageLayout.Content>
          {query.isPending && <LoadingState />}
          {!query.isPending && query.isError && (
            <ErrorState
              description={t('Failed to load balance monitor')}
              onRetry={() => void query.refetch()}
            />
          )}
          {!query.isPending && !query.isError && sites.length === 0 && (
            <EmptyState
              icon={Wallet}
              title={t('No upstreams yet')}
              description={t(
                'Add an upstream, bind the site channels that use it, and the gateway samples its balance every 5 minutes to estimate gross profit.'
              )}
              action={
                <Button onClick={openCreate}>
                  <Plus />
                  {t('Add upstream')}
                </Button>
              }
              bordered
            />
          )}
          {!query.isPending && !query.isError && sites.length > 0 && (
            <div className='space-y-4'>
              <BalanceMonitorRangePicker range={range} onChange={setRange} />
              {state && (
                <SummaryTiles
                  totals={state.totals}
                  cnyPerUSD={state.cny_per_billed_usd}
                  sampleInterval={state.sample_interval}
                  hours={(state.end_timestamp - state.start_timestamp) / 3600}
                />
              )}
              <div className='grid gap-3 sm:grid-cols-2 xl:grid-cols-3'>
                {sites.map((site) => (
                  <SiteCard
                    key={site.id}
                    site={site}
                    onOpenDetail={() => setDetailId(site.id)}
                    onEdit={() => openEdit(site)}
                    onBindChannels={() => setBindingSite(site)}
                    onAlert={() => setAlertSite(site)}
                    onDelete={() => setDeletingSite(site)}
                  />
                ))}
              </div>
            </div>
          )}
        </SectionPageLayout.Content>
      </SectionPageLayout>

      {/* SectionPageLayout only renders its slots, so dialogs live beside it. */}
      <AlertSettingsDialog open={alertOpen} onOpenChange={setAlertOpen} />
      {alertSite && (
        <SiteAlertDialog
          site={alertSite}
          onOpenChange={(open) => {
            if (!open) setAlertSite(null)
          }}
        />
      )}
      <SiteMutateDialog
        open={mutateOpen}
        onOpenChange={setMutateOpen}
        site={editingSite}
        siteRate={state?.exchange_rate}
      />
      {bindingSite && (
        <ChannelsDialog
          open={bindingSite != null}
          onOpenChange={(open) => {
            if (!open) setBindingSite(null)
          }}
          site={bindingSite}
        />
      )}
      <SiteDetailSheet
        siteId={detailId}
        range={range}
        onRangeChange={setRange}
        onOpenChange={(open) => {
          if (!open) setDetailId(null)
        }}
      />
      <ConfirmDialog
        open={deletingSite != null}
        onOpenChange={(open) => {
          if (!open) setDeletingSite(null)
        }}
        title={t('Delete upstream')}
        desc={t(
          'Delete {{name}} and all of its balance samples? This cannot be undone.',
          { name: deletingSite?.name ?? '' }
        )}
        confirmText={t('Delete')}
        destructive
        isLoading={remove.isPending}
        handleConfirm={() => {
          if (deletingSite) remove.mutate(deletingSite)
        }}
      />
    </>
  )
}
