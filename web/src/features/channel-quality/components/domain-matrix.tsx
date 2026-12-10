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
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { useTranslation } from 'react-i18next'

import { Card, CardContent } from '@/components/ui/card'
import { IconBadge } from '@/components/ui/icon-badge'
import { MOTION_TRANSITION } from '@/lib/motion'
import { cn } from '@/lib/utils'

import { STATE_META, TONE_STYLES } from '../constants'
import { DOMAINS } from '../lib/catalog'
import { checkState, countStates, worstState } from '../lib/quality-state'
import type { CheckId, QualityState } from '../types'
import { CheckRow } from './check-row'

/** The checks of this run by domain, or of the run the settings describe. */
export function DomainMatrix(props: {
  state: QualityState
  onSelect: (id: CheckId) => void
}) {
  const { t } = useTranslation()
  const reduced = useReducedMotion()
  const domains = DOMAINS.map((domain) => ({
    ...domain,
    checks: domain.checks.filter((check) =>
      props.state.plan.includes(check.id)
    ),
  })).filter((domain) => domain.checks.length > 0)

  return (
    <div className='grid gap-4 md:grid-cols-2 xl:grid-cols-3'>
      <AnimatePresence initial={!reduced}>
        {domains.map((domain, index) => {
          const Icon = domain.icon
          const ids = domain.checks.map((check) => check.id)
          const states = ids.map((id) => checkState(props.state, id))
          const counts = countStates(props.state, ids)
          const open = counts.pending + counts.running
          const score = props.state.report?.domains?.find(
            (item) => item.id === domain.id && item.coverage > 0
          )
          return (
            <motion.div
              key={domain.id}
              layout={reduced ? false : 'position'}
              initial={reduced ? false : { opacity: 0, y: 16, scale: 0.97 }}
              animate={{
                opacity: 1,
                y: 0,
                scale: 1,
                transition: { ...MOTION_TRANSITION.slow, delay: index * 0.05 },
              }}
              exit={reduced ? undefined : { opacity: 0, scale: 0.95 }}
              transition={MOTION_TRANSITION.slow}
            >
              <Card
                size='sm'
                className={cn(
                  'relative h-full',
                  TONE_STYLES[STATE_META[worstState(states)].tone].variable
                )}
              >
                <motion.div
                  aria-hidden='true'
                  className='absolute inset-x-0 top-0 h-0.5 origin-left bg-(--tone)'
                  initial={false}
                  animate={{ scaleX: 1 - open / ids.length }}
                  transition={
                    reduced ? MOTION_TRANSITION.none : MOTION_TRANSITION.slow
                  }
                />
                <CardContent className='flex flex-col gap-2'>
                  <div className='flex items-center gap-2.5 px-1'>
                    <IconBadge size='sm'>
                      <Icon aria-hidden='true' />
                    </IconBadge>
                    <h3 className='min-w-0 flex-1 truncate font-medium'>
                      {t(domain.labelKey)}
                    </h3>
                    {score && (
                      <span className='text-sm font-semibold tabular-nums'>
                        <span aria-hidden='true'>{score.score}</span>
                        <span className='sr-only'>
                          {t('{{score}} of 100', { score: score.score })}
                        </span>
                      </span>
                    )}
                    <span
                      className='flex gap-1'
                      role='img'
                      aria-label={t(
                        '{{pass}} passed, {{warn}} warnings, {{fail}} failed',
                        {
                          pass: counts.pass,
                          warn: counts.warn,
                          fail: counts.fail,
                        }
                      )}
                    >
                      {states.map((state, position) => (
                        <span
                          key={ids[position]}
                          className={cn(
                            'size-2.5 rounded-[3px] transition-colors duration-500',
                            TONE_STYLES[STATE_META[state].tone].solid,
                            state === 'pending' && 'opacity-30',
                            state === 'running' &&
                              'animate-pulse motion-reduce:animate-none'
                          )}
                        />
                      ))}
                    </span>
                  </div>
                  <div>
                    <AnimatePresence initial={false}>
                      {ids.map((id, position) => (
                        <motion.div
                          key={id}
                          className='overflow-hidden'
                          initial={reduced ? false : { opacity: 0, height: 0 }}
                          animate={{ opacity: 1, height: 'auto' }}
                          exit={reduced ? undefined : { opacity: 0, height: 0 }}
                          transition={MOTION_TRANSITION.default}
                        >
                          <CheckRow
                            id={id}
                            state={states[position]}
                            result={props.state.checks[id]}
                            onSelect={props.onSelect}
                          />
                        </motion.div>
                      ))}
                    </AnimatePresence>
                  </div>
                </CardContent>
              </Card>
            </motion.div>
          )
        })}
      </AnimatePresence>
    </div>
  )
}
