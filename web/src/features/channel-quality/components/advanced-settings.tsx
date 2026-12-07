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
import { ChevronDown, SlidersHorizontal } from 'lucide-react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from '@/components/ui/collapsible'
import { Field, FieldLabel } from '@/components/ui/field'
import { NativeSelect, NativeSelectOption } from '@/components/ui/native-select'

import type { LaunchFormState } from '../hooks/use-launch-form'
import { matchPreset, MAX_CONCURRENCY, PRESETS, SWITCHES } from '../lib/presets'
import type { QualityOptions } from '../types'
import { PlainField, SecretField } from './plain-input'
import { SwitchRow } from './switch-row'

const EFFORTS: { value: QualityOptions['effort']; labelKey: string }[] = [
  { value: 'low', labelKey: 'Low effort' },
  { value: 'medium', labelKey: 'Medium effort (default)' },
  { value: 'high', labelKey: 'High effort' },
  { value: 'xhigh', labelKey: 'Extra high effort' },
  { value: 'max', labelKey: 'Maximum effort' },
]

const PROFILES: { value: QualityOptions['profile']; labelKey: string }[] = [
  { value: 'relay', labelKey: 'Relay: tolerates what honest relays change' },
  { value: 'official', labelKey: 'Official: every deviation fails' },
]

function SelectField<T extends string | number>(props: {
  id: string
  label: string
  hint?: string
  value: T
  options: { value: T; label: string }[]
  disabled: boolean
  onSelect: (value: T) => void
}) {
  return (
    <Field>
      <FieldLabel htmlFor={props.id}>{props.label}</FieldLabel>
      <NativeSelect
        id={props.id}
        className='w-full'
        value={props.value}
        disabled={props.disabled}
        onChange={(event) =>
          props.onSelect(props.options[event.target.selectedIndex].value)
        }
      >
        {props.options.map((option) => (
          <NativeSelectOption key={option.value} value={option.value}>
            {option.label}
          </NativeSelectOption>
        ))}
      </NativeSelect>
      {props.hint && (
        <p className='text-muted-foreground text-xs'>{props.hint}</p>
      )}
    </Field>
  )
}

export function AdvancedSettings(props: {
  launch: LaunchFormState
  disabled: boolean
  anonymous: boolean
  onAnonymousChange: (anonymous: boolean) => void
}) {
  const { t } = useTranslation()
  const { form, update, updateOptions, canTestCustom } = props.launch
  const { options } = form
  const isReasoningOnly = matchPreset(options) === 'iq'
  const concurrencies = Array.from({ length: MAX_CONCURRENCY }, (_, index) => ({
    value: index + 1,
    label: String(index + 1),
  }))

  return (
    <Collapsible className='group/advanced'>
      <CollapsibleTrigger
        render={<Button variant='ghost' size='sm' className='-ms-2' />}
      >
        <SlidersHorizontal aria-hidden='true' />
        {t('Advanced settings and single tests')}
        <ChevronDown
          aria-hidden='true'
          className='transition-transform group-data-open/advanced:rotate-180'
        />
      </CollapsibleTrigger>
      <CollapsibleContent className='CollapsibleContent'>
        <div className='grid items-start gap-3 px-px pt-3 sm:grid-cols-2 xl:grid-cols-3'>
          <SelectField
            id='quality-concurrency'
            label={t('Parallel requests')}
            value={options.concurrency}
            options={concurrencies}
            disabled={props.disabled}
            onSelect={(concurrency) => updateOptions({ concurrency })}
          />
          <SelectField
            id='quality-effort'
            label={t('Reasoning effort')}
            hint={t('Models without this setting use their own default.')}
            value={options.effort}
            options={EFFORTS.map((effort) => ({
              value: effort.value,
              label: t(effort.labelKey),
            }))}
            disabled={props.disabled}
            onSelect={(effort) => updateOptions({ effort })}
          />
          <SelectField
            id='quality-profile'
            label={t('Acceptance profile')}
            value={options.profile}
            options={PROFILES.map((profile) => ({
              value: profile.value,
              label: t(profile.labelKey),
            }))}
            disabled={props.disabled}
            onSelect={(profile) => updateOptions({ profile })}
          />
          {form.kind === 'custom' && (
            <PlainField
              id='quality-proxy'
              label={t('HTTP or SOCKS5 proxy (optional)')}
              value={form.proxy}
              onValueChange={(proxy) => update({ proxy })}
              placeholder='socks5://127.0.0.1:1080'
              disabled={props.disabled}
            />
          )}
          {canTestCustom && (
            <>
              <SecretField
                id='quality-official-key'
                label={t('Official key to replay signatures (optional)')}
                value={form.officialKey}
                onValueChange={(officialKey) => update({ officialKey })}
                placeholder='sk-ant-…'
                disabled={props.disabled}
              />
              <PlainField
                id='quality-official-url'
                label={t('Official base URL (optional)')}
                value={form.officialBaseUrl}
                onValueChange={(officialBaseUrl) => update({ officialBaseUrl })}
                placeholder='https://api.anthropic.com'
                disabled={props.disabled}
              />
            </>
          )}
        </div>
        <div className='mt-3 grid gap-2.5 px-px pb-px sm:grid-cols-2 xl:grid-cols-3'>
          {SWITCHES.map((item) => (
            <SwitchRow
              key={item.name}
              label={t(item.labelKey)}
              hint={t(item.hintKey)}
              checked={options[item.name]}
              disabled={props.disabled}
              onCheckedChange={(on) => updateOptions({ [item.name]: on })}
            />
          ))}
          <SwitchRow
            label={t('Reasoning test only')}
            hint={t('Switches everything else off to save tokens')}
            checked={isReasoningOnly}
            disabled={props.disabled}
            onCheckedChange={(on) => {
              const id = on ? 'iq' : 'standard'
              const preset = PRESETS.find((candidate) => candidate.id === id)
              if (preset) updateOptions(preset.switches)
            }}
          />
          <SwitchRow
            label={t('Hide base URL and channel name in reports')}
            hint={t('Opened, printed and downloaded reports')}
            checked={props.anonymous}
            onCheckedChange={props.onAnonymousChange}
          />
        </div>
      </CollapsibleContent>
    </Collapsible>
  )
}
