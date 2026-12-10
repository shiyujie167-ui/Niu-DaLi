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
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { useTranslation } from 'react-i18next'
import { toast } from 'sonner'

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'

import { updateBalanceMonitorSiteAlert } from '../api'
import { balanceMonitorQueryKeys } from '../lib'
import type { BalanceMonitorSite } from '../types'

const DEFAULT_REPEAT_MINUTES = 360

export function SiteAlertDialog(props: {
  site: BalanceMonitorSite
  onOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const site = props.site
  const [threshold, setThreshold] = useState(
    site.alert_threshold > 0 ? String(site.alert_threshold) : ''
  )
  const [repeatMinutes, setRepeatMinutes] = useState(
    String(
      site.alert_threshold > 0
        ? (site.alert_repeat_minutes ?? 0)
        : DEFAULT_REPEAT_MINUTES
    )
  )
  const repeatOptions = [
    { value: '0', label: t('Only once') },
    { value: '30', label: t('Every 30 minutes') },
    { value: '60', label: t('Every hour') },
    { value: '120', label: t('Every 2 hours') },
    { value: '360', label: t('Every 6 hours') },
    { value: '720', label: t('Every 12 hours') },
    { value: '1440', label: t('Every 24 hours') },
  ]
  const amount = Number(threshold)
  const invalid =
    threshold.trim() !== '' && (!Number.isFinite(amount) || amount < 0)

  const save = useMutation({
    mutationFn: (off: boolean) =>
      updateBalanceMonitorSiteAlert(site.id, {
        alert_threshold: off ? 0 : amount || 0,
        alert_repeat_minutes: Number(repeatMinutes),
      }),
    onSuccess: async (_, off) => {
      await client.invalidateQueries({
        queryKey: balanceMonitorQueryKeys.state,
      })
      toast.success(
        off || !amount
          ? t('Balance alert turned off')
          : t('Balance alert saved')
      )
      props.onOpenChange(false)
    },
  })

  return (
    <Dialog
      open
      onOpenChange={props.onOpenChange}
      title={t('Balance alert')}
      description={t(
        'Send a Feishu message when the balance of {{name}} drops below the amount below.',
        { name: site.name }
      )}
      footer={
        <>
          {site.alert_threshold > 0 && (
            <Button
              type='button'
              variant='outline'
              disabled={save.isPending}
              onClick={() => save.mutate(true)}
            >
              {t('Turn off alert')}
            </Button>
          )}
          <Button
            type='button'
            disabled={invalid || save.isPending}
            onClick={() => save.mutate(false)}
          >
            {save.isPending ? t('Saving...') : t('Save')}
          </Button>
        </>
      }
    >
      <div className='space-y-4'>
        <div className='space-y-2'>
          <Label htmlFor='balance-monitor-alert-threshold'>
            {t('Alert when balance is below (CNY)')}
          </Label>
          <Input
            id='balance-monitor-alert-threshold'
            type='number'
            min={0}
            step='0.01'
            inputMode='decimal'
            placeholder='100'
            value={threshold}
            aria-invalid={invalid}
            onChange={(event) => setThreshold(event.target.value)}
          />
          <p className='text-muted-foreground text-xs'>
            {t('Leave empty or enter 0 to turn the alert off.')}
          </p>
        </div>
        <div className='space-y-2'>
          <Label>{t('Remind again while still low')}</Label>
          <Select
            items={repeatOptions}
            value={repeatMinutes}
            onValueChange={(value) => {
              if (typeof value === 'string') setRepeatMinutes(value)
            }}
          >
            <SelectTrigger aria-label={t('Remind again while still low')}>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {repeatOptions.map((item) => (
                <SelectItem key={item.value} value={item.value}>
                  {item.label}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <p className='text-muted-foreground text-xs'>
            {t(
              'A recovery message is sent when the balance is back above the amount.'
            )}
          </p>
        </div>
      </div>
    </Dialog>
  )
}
