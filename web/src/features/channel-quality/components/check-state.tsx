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

import { STATE_META, TONE_STYLES } from '../constants'
import type { CheckState } from '../types'

export function StateIcon(props: { state: CheckState; className?: string }) {
  const meta = STATE_META[props.state]
  const Icon = meta.icon
  return (
    <Icon
      aria-hidden='true'
      className={cn(
        'size-4 shrink-0',
        TONE_STYLES[meta.tone].text,
        props.state === 'running' && 'animate-spin motion-reduce:animate-none',
        props.className
      )}
    />
  )
}

export function StatePill(props: { state: CheckState; label?: string }) {
  const { t } = useTranslation()
  const meta = STATE_META[props.state]
  return (
    <span
      className={cn(
        'inline-flex shrink-0 items-center rounded-full px-2 py-0.5 text-xs font-medium whitespace-nowrap',
        TONE_STYLES[meta.tone].soft
      )}
    >
      {props.label ?? t(meta.labelKey)}
    </span>
  )
}
