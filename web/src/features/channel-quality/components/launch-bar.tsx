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
import { useQuery } from '@tanstack/react-query'
import { Play, Square } from 'lucide-react'
import { type FormEvent, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { PasswordInput } from '@/components/password-input'
import { Button } from '@/components/ui/button'
import { Card, CardContent } from '@/components/ui/card'
import { ComboboxInput } from '@/components/ui/combobox-input'
import { Field, FieldLabel } from '@/components/ui/field'
import { Input } from '@/components/ui/input'
import { Tabs, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { searchChannels } from '@/features/channels/api'
import {
  ADMIN_PERMISSION_ACTIONS,
  ADMIN_PERMISSION_RESOURCES,
  hasPermission,
} from '@/lib/admin-permissions'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import {
  buildTarget,
  claudeModels,
  isTestable,
  preferredModel,
  type LaunchForm,
} from '../lib/launch'
import type { QualityTarget } from '../types'

const SUGGESTED_MODELS = [
  'claude-opus-5-5',
  'claude-sonnet-5-5',
  'claude-haiku-5-5',
]

export function LaunchBar(props: {
  running: boolean
  initialChannelId?: number
  onStart: (target: QualityTarget) => void
  onStop: () => void
}) {
  const { t } = useTranslation()
  const user = useAuthStore((s) => s.auth.user)
  const canTestCustom = hasPermission(
    user,
    ADMIN_PERMISSION_RESOURCES.CHANNEL,
    ADMIN_PERMISSION_ACTIONS.SENSITIVE_WRITE
  )
  const [form, setForm] = useState<LaunchForm>({
    kind: 'channel',
    channelId: props.initialChannelId ? String(props.initialChannelId) : '',
    baseUrl: '',
    key: '',
    model: '',
    full: true,
  })
  const update = (change: Partial<LaunchForm>) =>
    setForm((current) => ({ ...current, ...change }))

  const channelsQuery = useQuery({
    queryKey: ['channel-quality', 'channels'],
    queryFn: async () => {
      const response = await searchChannels({
        model: 'claude',
        p: 1,
        page_size: 100,
      })
      return (requireServerSuccess(response).data?.items ?? []).filter(
        isTestable
      )
    },
  })
  const channels = channelsQuery.data ?? []
  const channel = channels.find((item) => String(item.id) === form.channelId)
  const models =
    form.kind === 'channel' && channel
      ? claudeModels(channel.models)
      : SUGGESTED_MODELS
  const model = form.model || preferredModel(models)
  const target = buildTarget({ ...form, model }, channel)

  const handleSubmit = (event: FormEvent) => {
    event.preventDefault()
    if (target) props.onStart(target)
  }

  return (
    <Card>
      <CardContent>
        <form className='flex flex-col gap-3' onSubmit={handleSubmit}>
          <div className='flex flex-wrap items-center justify-between gap-2'>
            <Tabs
              value={form.kind}
              onValueChange={(kind: LaunchForm['kind']) =>
                update({ kind, model: '' })
              }
            >
              <TabsList>
                <TabsTrigger value='channel'>{t('Saved channel')}</TabsTrigger>
                {canTestCustom && (
                  <TabsTrigger value='custom'>
                    {t('Custom endpoint')}
                  </TabsTrigger>
                )}
              </TabsList>
            </Tabs>
            <Tabs
              value={form.full ? 'full' : 'quick'}
              onValueChange={(scan) => update({ full: scan === 'full' })}
            >
              <TabsList>
                <TabsTrigger value='quick'>{t('Quick scan')}</TabsTrigger>
                <TabsTrigger value='full'>{t('Full scan')}</TabsTrigger>
              </TabsList>
            </Tabs>
          </div>

          <div className='grid items-end gap-3 sm:grid-cols-2 lg:flex'>
            {form.kind === 'channel' ? (
              <Field className='lg:flex-[2]'>
                <FieldLabel htmlFor='quality-channel'>
                  {t('Channel')}
                </FieldLabel>
                <ComboboxInput
                  id='quality-channel'
                  options={channels.map((item) => ({
                    value: String(item.id),
                    label: `#${item.id} ${item.name}`,
                  }))}
                  value={form.channelId}
                  onValueChange={(channelId) =>
                    update({ channelId, model: '' })
                  }
                  placeholder={t('Search Claude channels')}
                  emptyText={t('No Claude channel found')}
                  disabled={props.running}
                />
              </Field>
            ) : (
              <>
                <Field className='lg:flex-[2]'>
                  <FieldLabel htmlFor='quality-url'>{t('Base URL')}</FieldLabel>
                  <Input
                    id='quality-url'
                    value={form.baseUrl}
                    onChange={(event) =>
                      update({ baseUrl: event.target.value })
                    }
                    placeholder='https://api.anthropic.com'
                    disabled={props.running}
                  />
                </Field>
                <Field className='lg:flex-[2]'>
                  <FieldLabel htmlFor='quality-key'>{t('API Key')}</FieldLabel>
                  <PasswordInput
                    id='quality-key'
                    value={form.key}
                    onChange={(event) => update({ key: event.target.value })}
                    placeholder='sk-…'
                    autoComplete='off'
                    disabled={props.running}
                  />
                </Field>
              </>
            )}
            <Field className='lg:flex-1'>
              <FieldLabel htmlFor='quality-model'>{t('Model')}</FieldLabel>
              <ComboboxInput
                id='quality-model'
                options={models.map((name) => ({ value: name, label: name }))}
                value={model}
                onValueChange={(name) => update({ model: name })}
                allowCustomValue
                disabled={props.running}
              />
            </Field>
            {props.running ? (
              <Button type='button' variant='outline' onClick={props.onStop}>
                <Square aria-hidden='true' />
                {t('Stop')}
              </Button>
            ) : (
              <Button type='submit' disabled={!target}>
                <Play aria-hidden='true' />
                {t('Start test')}
              </Button>
            )}
          </div>

          <p className='text-muted-foreground text-xs'>
            {form.full
              ? t(
                  'All 18 checks, about 40 requests and a few minutes. Requests go straight to the upstream and use its quota.'
                )
              : t(
                  'The 10 most telling checks, about 15 requests. Requests go straight to the upstream and use its quota.'
                )}
          </p>
        </form>
      </CardContent>
    </Card>
  )
}
