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

import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'

import type { DriftTurn, QualityCheck } from '../types'
import { StateIcon } from './check-state'
import { Rise } from './motion-primitives'

/** How the model, platform and context developed over a conversation. */
export function DriftPanel(props: { check: QualityCheck | undefined }) {
  const { t, i18n } = useTranslation()
  const reduced = useReducedMotion()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const turns = (props.check?.metrics?.turns ?? []) as DriftTurn[]
  if (turns.length === 0) return null
  return (
    <Rise>
      <Card className='h-full'>
        <CardHeader>
          <CardTitle>{t('3-turn trajectory')}</CardTitle>
          <CardDescription>
            {t(
              'A relay that saves on long conversations changes the model, the platform or the context.'
            )}
          </CardDescription>
        </CardHeader>
        <CardContent>
          <ol className='relative flex flex-col gap-4'>
            <motion.span
              aria-hidden='true'
              className='bg-border absolute top-4 bottom-4 left-[0.9rem] w-0.5 origin-top'
              initial={reduced ? false : { scaleY: 0 }}
              animate={{ scaleY: 1 }}
              transition={{ duration: 0.8 }}
            />
            {turns.map((turn, index) => (
              <li
                // oxlint-disable-next-line react/no-array-index-key -- A turn is known by its place in the conversation.
                key={index}
              >
                <Rise delay={0.2 + index * 0.2} className='flex gap-3'>
                  <span className='bg-card relative flex size-7.5 shrink-0 items-center justify-center rounded-full border text-xs font-semibold tabular-nums'>
                    {index + 1}
                  </span>
                  <span className='min-w-0 flex-1'>
                    <span className='flex items-center gap-2'>
                      <code className='truncate text-xs'>{turn.model}</code>
                      <StateIcon state={turn.correct ? 'pass' : 'fail'} />
                    </span>
                    <span className='text-muted-foreground flex flex-wrap gap-x-3 text-xs tabular-nums'>
                      <span>{turn.platform}</span>
                      <span>
                        {t('{{tokens}} input tokens', {
                          tokens: formatNumber(turn.input_tokens, locale),
                        })}
                      </span>
                      <span>{formatNumber(turn.latency_ms, locale)} ms</span>
                    </span>
                  </span>
                </Rise>
              </li>
            ))}
          </ol>
        </CardContent>
      </Card>
    </Rise>
  )
}
