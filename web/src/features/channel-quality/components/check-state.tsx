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

import { cn } from '@/lib/utils'

import { STATE_META, type Tone, TONE_STYLES } from '../constants'
import type { CheckItem, CheckState } from '../types'
import { Pop } from './motion-primitives'

export function StateIcon(props: { state: CheckState; className?: string }) {
  const meta = STATE_META[props.state]
  const Icon = meta.icon
  return (
    <Pop key={props.state} className={cn('inline-flex', props.className)}>
      <Icon
        aria-hidden='true'
        className={cn(
          'size-4 shrink-0',
          TONE_STYLES[meta.tone].text,
          props.state === 'pending' && 'opacity-40',
          props.state === 'running' && 'animate-spin motion-reduce:animate-none'
        )}
      />
    </Pop>
  )
}

export function TonePill(props: { tone: Tone; label: string }) {
  return (
    <span
      className={cn(
        'inline-flex shrink-0 items-center rounded-full px-2 py-0.5 text-xs font-medium whitespace-nowrap',
        TONE_STYLES[props.tone].soft
      )}
    >
      {props.label}
    </span>
  )
}

export function StatePill(props: { state: CheckState; label?: string }) {
  const { t } = useTranslation()
  const meta = STATE_META[props.state]
  return <TonePill tone={meta.tone} label={props.label ?? t(meta.labelKey)} />
}

/** One segment for each condition of a check. */
export function ConditionBar(props: { items: CheckItem[] }) {
  const { t } = useTranslation()
  const met = props.items.filter((item) => item.status === 'pass').length
  return (
    <span
      role='img'
      aria-label={t('{{met}} of {{total}} conditions met', {
        met,
        total: props.items.length,
      })}
      className='mt-1.5 flex h-1 gap-0.5'
    >
      {props.items.map((item, index) => (
        <Pop
          // oxlint-disable-next-line react/no-array-index-key -- Conditions can share a name, and their order never changes.
          key={`${item.name}-${index}`}
          delay={index * 0.03}
          className={cn(
            'h-1 max-w-6 flex-1 rounded-full',
            TONE_STYLES[STATE_META[item.status].tone].solid
          )}
        >
          {null}
        </Pop>
      ))}
    </span>
  )
}
