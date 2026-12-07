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
  BadgeCheck,
  Link2,
  type LucideIcon,
  PenLine,
  ShieldX,
} from 'lucide-react'
import { motion, useReducedMotion } from 'motion/react'
import { Fragment } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'

import { STATE_META, TONE_STYLES } from '../constants'
import { checkState } from '../lib/quality-state'
import type { CheckId, CheckState, QualityState } from '../types'

const STAGES: {
  id: CheckId
  icon: LucideIcon
  titleKey: string
  hintKey: string
}[] = [
  {
    id: 'sig_fresh',
    icon: PenLine,
    titleKey: 'Sign and replay',
    hintKey: 'Fresh or reused?',
  },
  {
    id: 'sig_verify',
    icon: ShieldX,
    titleKey: 'Attack with bad signatures',
    hintKey: 'Are they refused?',
  },
  {
    id: 'sig_binding',
    icon: Link2,
    titleKey: 'Change the conversation',
    hintKey: 'Is thinking bound to it?',
  },
  {
    id: 'sig_official',
    icon: BadgeCheck,
    titleKey: 'Replay at Anthropic',
    hintKey: 'Is the signature genuine?',
  },
]

function Connector(props: { state: CheckState }) {
  const reduced = useReducedMotion()
  const tone = TONE_STYLES[STATE_META[props.state].tone]
  const isConclusive = ['pass', 'warn', 'fail'].includes(props.state)
  return (
    <span
      aria-hidden='true'
      className={cn(
        'bg-border relative mt-5.5 h-0.5 min-w-4 flex-1 overflow-hidden rounded-full max-sm:hidden',
        tone.variable
      )}
    >
      {props.state === 'running' && !reduced && (
        <motion.span
          className='absolute inset-y-0 left-0 w-1/3 rounded-full bg-(--tone)'
          initial={{ x: '-100%' }}
          animate={{ x: '300%' }}
          transition={{ duration: 1.1, repeat: Infinity, ease: 'easeInOut' }}
        />
      )}
      {isConclusive && (
        <motion.span
          className='absolute inset-0 origin-left bg-(--tone)'
          initial={reduced ? false : { scaleX: 0 }}
          animate={{ scaleX: 1 }}
          transition={{ duration: 0.5 }}
        />
      )}
    </span>
  )
}

/** How a signature is tested, step by step. Each step opens its evidence. */
export function SignaturePipeline(props: {
  state: QualityState
  onSelect: (id: CheckId) => void
}) {
  const { t } = useTranslation()
  const reduced = useReducedMotion()
  const stages = STAGES.filter((stage) => props.state.plan.includes(stage.id))
  return (
    <div className='flex flex-col items-stretch gap-1 sm:flex-row sm:items-start'>
      {stages.map((stage, index) => {
        const state = checkState(props.state, stage.id)
        const tone = TONE_STYLES[STATE_META[state].tone]
        const Icon = stage.icon
        return (
          <Fragment key={stage.id}>
            {index > 0 && <Connector state={state} />}
            <Button
              variant='ghost'
              disabled={!props.state.checks[stage.id]}
              onClick={() => props.onSelect(stage.id)}
              className='h-auto gap-3 px-2 py-1.5 text-start whitespace-normal disabled:opacity-100 max-sm:justify-start sm:max-w-36 sm:flex-col sm:gap-1.5 sm:text-center'
            >
              <span
                className={cn(
                  'relative flex size-11 shrink-0 items-center justify-center rounded-full',
                  tone.soft,
                  tone.variable
                )}
              >
                {state === 'running' && !reduced && (
                  <motion.span
                    aria-hidden='true'
                    className='absolute inset-0 rounded-full border-2 border-(--tone)'
                    animate={{ scale: [1, 1.45], opacity: [0.7, 0] }}
                    transition={{ duration: 1.3, repeat: Infinity }}
                  />
                )}
                <Icon aria-hidden='true' className='size-5' />
              </span>
              <span className='min-w-0'>
                <span className='block text-sm leading-tight font-medium'>
                  {t(stage.titleKey)}
                </span>
                <span className='text-muted-foreground mt-0.5 block text-xs font-normal'>
                  {state === 'pending'
                    ? t(stage.hintKey)
                    : t(STATE_META[state].labelKey)}
                </span>
              </span>
            </Button>
          </Fragment>
        )
      })}
    </div>
  )
}
