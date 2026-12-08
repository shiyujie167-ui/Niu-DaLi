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
import { motion, useReducedMotion } from 'motion/react'
import { useTranslation } from 'react-i18next'

import { ComboboxInput } from '@/components/ui/combobox-input'
import { Field, FieldLabel } from '@/components/ui/field'
import { cn } from '@/lib/utils'

import type { LaunchFormState } from '../hooks/use-launch-form'
import { parseModels } from '../lib/launch'
import { PlainField, SecretField } from './plain-input'

/** Where to test: a saved channel, or an address and a key. */
export function LaunchFields(props: {
  launch: LaunchFormState
  disabled: boolean
}) {
  const { t } = useTranslation()
  const { form, update, channels, defaultModel } = props.launch
  const modelField = (
    <PlainField
      id='quality-models'
      label={t('Models to test')}
      value={form.models}
      onValueChange={(models) => update({ models })}
      placeholder={
        defaultModel ||
        t('Separate with commas. Empty for all models the endpoint lists')
      }
      disabled={props.disabled}
    />
  )
  if (form.kind === 'channel') {
    return (
      <div className='grid gap-3 sm:grid-cols-2'>
        <Field>
          <FieldLabel htmlFor='quality-channel'>{t('Channel')}</FieldLabel>
          <ComboboxInput
            id='quality-channel'
            options={channels.map((item) => ({
              value: String(item.id),
              label: `#${item.id} ${item.name}`,
            }))}
            value={form.channelId}
            onValueChange={(channelId) => update({ channelId, models: '' })}
            placeholder={t('Search Claude channels')}
            emptyText={t('No Claude channel found')}
            disabled={props.disabled}
          />
        </Field>
        {modelField}
      </div>
    )
  }
  const isVisitor = form.kind === 'visitor'
  return (
    <div
      className={cn(
        'grid gap-3 sm:grid-cols-2',
        isVisitor ? 'xl:grid-cols-3' : 'xl:grid-cols-4'
      )}
    >
      <PlainField
        id='quality-url'
        label={t('Base URL')}
        value={form.baseUrl}
        onValueChange={(baseUrl) => update({ baseUrl })}
        placeholder='https://api.anthropic.com'
        disabled={props.disabled}
      />
      <SecretField
        id='quality-key'
        label={t('API Key')}
        value={form.key}
        onValueChange={(key) => update({ key })}
        placeholder='sk-…'
        disabled={props.disabled}
      />
      {!isVisitor && (
        <PlainField
          id='quality-name'
          label={t('Channel name (optional)')}
          value={form.name}
          onValueChange={(name) => update({ name })}
          disabled={props.disabled}
        />
      )}
      {modelField}
    </div>
  )
}

/** Model names to add to the field or remove from it with a click. */
export function ModelChips(props: {
  launch: LaunchFormState
  disabled: boolean
}) {
  const { t } = useTranslation()
  const reduced = useReducedMotion()
  const { form, update, models } = props.launch
  const chosen = parseModels(form.models)
  if (models.length < 2) return null
  return (
    <div
      role='group'
      aria-label={t('Models to test')}
      className='flex max-h-17 flex-wrap gap-1.5 overflow-y-auto'
    >
      {models.map((name) => {
        const isChosen = chosen.includes(name)
        const next = isChosen
          ? chosen.filter((item) => item !== name)
          : [...chosen, name]
        return (
          <motion.button
            key={name}
            type='button'
            aria-pressed={isChosen}
            disabled={props.disabled}
            whileTap={reduced ? undefined : { scale: 0.92 }}
            onClick={() => update({ models: next.join(', ') })}
            className={cn(
              'focus-visible:ring-ring/50 rounded-full border px-2.5 py-0.5 font-mono text-xs transition-colors outline-none focus-visible:ring-3 disabled:opacity-50',
              isChosen
                ? 'border-primary/40 bg-primary/10 text-foreground'
                : 'text-muted-foreground hover:bg-muted'
            )}
          >
            {name}
          </motion.button>
        )
      })}
    </div>
  )
}
