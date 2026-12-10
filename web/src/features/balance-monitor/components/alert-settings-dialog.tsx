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

import { Dialog } from '@/components/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'

import {
  getBalanceMonitorAlertSettings,
  testBalanceMonitorAlert,
  updateBalanceMonitorAlertSettings,
} from '../api'
import { balanceMonitorQueryKeys } from '../lib'

// The webhook and secret are never sent back in full: empty inputs keep the
// saved values.
export function AlertSettingsDialog(props: {
  open: boolean
  onOpenChange: (open: boolean) => void
}) {
  const { t } = useTranslation()
  const client = useQueryClient()
  const [webhook, setWebhook] = useState('')
  const [secret, setSecret] = useState('')
  const query = useQuery({
    queryKey: balanceMonitorQueryKeys.alertSettings,
    queryFn: getBalanceMonitorAlertSettings,
    enabled: props.open,
  })
  const settings = query.data

  const save = useMutation({
    mutationFn: (clear: boolean) =>
      updateBalanceMonitorAlertSettings(
        clear
          ? { clear: true }
          : { webhook: webhook.trim(), secret: secret.trim() }
      ),
    onSuccess: (data, clear) => {
      client.setQueryData(balanceMonitorQueryKeys.alertSettings, data)
      setWebhook('')
      setSecret('')
      toast.success(clear ? t('Feishu alert removed') : t('Feishu alert saved'))
    },
  })
  const test = useMutation({
    mutationFn: testBalanceMonitorAlert,
    onSuccess: () => toast.success(t('Test message sent to Feishu')),
  })

  return (
    <Dialog
      open={props.open}
      onOpenChange={props.onOpenChange}
      title={t('Alert settings')}
      description={t(
        'When an upstream balance drops below its alert amount, the gateway sends a message to this Feishu group bot. Set the amount and how often to remind with the bell button on each upstream card.'
      )}
      footer={
        <>
          {settings?.webhook_set && (
            <Button
              type='button'
              variant='outline'
              disabled={test.isPending || save.isPending}
              onClick={() => test.mutate()}
            >
              {t('Send test message')}
            </Button>
          )}
          <Button
            type='button'
            disabled={(!webhook.trim() && !secret.trim()) || save.isPending}
            onClick={() => save.mutate(false)}
          >
            {save.isPending ? t('Saving...') : t('Save')}
          </Button>
        </>
      }
    >
      <div className='space-y-4'>
        <div className='space-y-2'>
          <Label htmlFor='balance-monitor-feishu-webhook'>
            {t('Feishu bot webhook')}
          </Label>
          <Input
            id='balance-monitor-feishu-webhook'
            inputMode='url'
            autoComplete='off'
            placeholder={
              settings?.webhook_masked ||
              'https://open.feishu.cn/open-apis/bot/v2/hook/...'
            }
            value={webhook}
            onChange={(event) => setWebhook(event.target.value)}
          />
          <p className='text-muted-foreground text-xs'>
            {t(
              'In the Feishu group, open Settings, Bots, Add bot, Custom bot, and copy its webhook address.'
            )}
          </p>
        </div>
        <div className='space-y-2'>
          <Label htmlFor='balance-monitor-feishu-secret'>
            {t('Signing secret (optional)')}
          </Label>
          <Input
            id='balance-monitor-feishu-secret'
            type='password'
            autoComplete='new-password'
            placeholder={
              settings?.secret_set ? t('Saved, leave empty to keep') : ''
            }
            value={secret}
            onChange={(event) => setSecret(event.target.value)}
          />
          <p className='text-muted-foreground text-xs'>
            {t('Only needed if the bot has signature verification turned on.')}
          </p>
        </div>
        {settings?.webhook_set && (
          <Button
            type='button'
            variant='link'
            size='sm'
            className='text-destructive h-auto px-0'
            disabled={save.isPending}
            onClick={() => save.mutate(true)}
          >
            {t('Remove Feishu alert')}
          </Button>
        )}
      </div>
    </Dialog>
  )
}
