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
import { Search } from 'lucide-react'
import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import { Checkbox } from '@/components/ui/checkbox'
import { Input } from '@/components/ui/input'
import { cn } from '@/lib/utils'

import { listBalanceMonitorChannels, updateBalanceMonitorSite } from '../api'
import { balanceMonitorQueryKeys } from '../lib'
import type { BalanceMonitorSite } from '../types'

export function ChannelsDialog(props: {
  open: boolean
  onOpenChange: (open: boolean) => void
  site: BalanceMonitorSite
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [selected, setSelected] = useState<number[]>(props.site.channel_ids)
  const [keyword, setKeyword] = useState('')
  const query = useQuery({
    queryKey: balanceMonitorQueryKeys.channels,
    queryFn: listBalanceMonitorChannels,
    enabled: props.open,
    staleTime: 60_000,
  })

  const channels = useMemo(() => {
    const term = keyword.trim().toLowerCase()
    const list = query.data ?? []
    if (!term) return list
    return list.filter(
      (channel) =>
        channel.name.toLowerCase().includes(term) ||
        String(channel.id).includes(term) ||
        channel.group.toLowerCase().includes(term)
    )
  }, [keyword, query.data])

  const save = useMutation({
    mutationFn: async () => {
      const site = props.site
      return updateBalanceMonitorSite(site.id, {
        name: site.name,
        base_url: site.base_url,
        kind: site.kind,
        unit: site.unit,
        user_id: site.user_id,
        remark: site.remark,
        alert_threshold: site.alert_threshold,
        enabled: site.enabled,
        channel_ids: selected,
      })
    },
    onSuccess: async () => {
      await client.invalidateQueries({
        queryKey: balanceMonitorQueryKeys.state,
      })
      toast.success(t('Bound channels updated'))
      props.onOpenChange(false)
    },
  })

  const toggle = (id: number, checked: boolean) => {
    setSelected((current) => {
      if (!checked) return current.filter((item) => item !== id)
      if (current.includes(id)) return current
      return [...current, id]
    })
  }

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={t('Bind site channels')}
      description={t(
        'Revenue is the net quota consumed by these channels in the window.'
      )}
      contentHeight='26rem'
      footer={
        <>
          <span className='text-muted-foreground me-auto text-xs'>
            {t('{{count}} selected', { count: selected.length })}
          </span>
          <Button
            type='button'
            variant='outline'
            disabled={save.isPending}
            onClick={() => props.onOpenChange(false)}
          >
            {t('Cancel')}
          </Button>
          <Button
            type='button'
            disabled={save.isPending}
            onClick={() => save.mutate()}
          >
            {save.isPending ? t('Saving...') : t('Save')}
          </Button>
        </>
      }
    >
      <div className='space-y-3'>
        <div className='flex items-center gap-2'>
          <div className='relative flex-1'>
            <Search className='text-muted-foreground pointer-events-none absolute start-2.5 top-1/2 size-4 -translate-y-1/2' />
            <Input
              className='ps-8'
              value={keyword}
              placeholder={t('Search channels')}
              onChange={(event) => setKeyword(event.target.value)}
            />
          </div>
          <Button
            type='button'
            variant='ghost'
            size='sm'
            disabled={channels.length === 0}
            onClick={() =>
              setSelected((current) => [
                ...new Set([...current, ...channels.map((item) => item.id)]),
              ])
            }
          >
            {t('Select all')}
          </Button>
          <Button
            type='button'
            variant='ghost'
            size='sm'
            disabled={selected.length === 0}
            onClick={() => setSelected([])}
          >
            {t('Clear')}
          </Button>
        </div>

        {query.isPending && <LoadingState />}
        {!query.isPending && query.isError && (
          <ErrorState
            description={t('Failed to load channels')}
            onRetry={() => void query.refetch()}
          />
        )}
        {!query.isPending && !query.isError && channels.length === 0 && (
          <p className='text-muted-foreground py-8 text-center text-sm'>
            {t('No channels found')}
          </p>
        )}
        {!query.isPending && !query.isError && channels.length > 0 && (
          <div className='space-y-0.5'>
            {channels.map((channel) => (
              <label
                key={channel.id}
                className={cn(
                  'hover:bg-muted/60 flex cursor-pointer items-center gap-3 rounded-md px-2 py-1.5'
                )}
              >
                <Checkbox
                  checked={selected.includes(channel.id)}
                  onCheckedChange={(checked) =>
                    toggle(channel.id, checked === true)
                  }
                />
                <div className='min-w-0 flex-1'>
                  <div className='flex min-w-0 items-center gap-1.5'>
                    <span className='truncate text-sm'>{channel.name}</span>
                    <span className='text-muted-foreground shrink-0 text-xs'>
                      #{channel.id}
                    </span>
                  </div>
                  <div className='text-muted-foreground truncate text-xs'>
                    {channel.group || '-'} ·{' '}
                    {channel.status === 1 ? t('Enabled') : t('Disabled')}
                  </div>
                </div>
              </label>
            ))}
          </div>
        )}
      </div>
    </Dialog>
  )
}
