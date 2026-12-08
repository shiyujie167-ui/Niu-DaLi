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

import { toIntlLocale } from '@/i18n/languages'
import { formatCompactNumber } from '@/lib/format'
import { MOTION_TRANSITION } from '@/lib/motion'
import { cn } from '@/lib/utils'

import { LEVEL_META, TONE_STYLES, VERDICTS } from '../constants'
import { CHECK_LABEL_KEYS } from '../lib/catalog'
import { countStates } from '../lib/quality-state'
import type { QualityState } from '../types'
import { HeroBackdrop } from './hero-backdrop'
import { AnimatedNumber, Pop } from './motion-primitives'
import { RunningTicker } from './running-ticker'
import { ScoreGauge } from './score-gauge'
import { StatTile } from './stat-tile'

export function VerdictHero(props: {
  state: QualityState
  /** What to do first, shown until a test starts. */
  invitation: string
}) {
  const { t, i18n } = useTranslation()
  const reduced = useReducedMotion()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const { report, subject, phase, plan } = props.state
  const counts = countStates(props.state)
  const finished = Object.keys(props.state.checks).length
  const conclusive = counts.pass + counts.warn + counts.fail
  const isRunning = phase === 'running'

  const level = report ? LEVEL_META[report.level] : null
  let tone = level ? TONE_STYLES[level.tone] : TONE_STYLES.neutral
  let pill = t('Ready')
  let title = props.invitation
  if (level) {
    pill = t(level.labelKey)
    title = t(level.titleKey)
  } else if (isRunning) {
    tone = TONE_STYLES.info
    pill = t('Testing')
    title = t('Testing: {{done}} of {{total}} checks finished', {
      done: finished,
      total: plan.length,
    })
  } else if (phase === 'stopped') {
    pill = t('Stopped')
    title = t('The test was stopped')
  }

  const isUnreachable = report?.level === 'unreachable'
  const reason = props.state.checks.connect?.summary
  let summary = t(
    'Finds out whether a channel really serves Claude, adds hidden prompts, forges signatures or weakens the model.'
  )
  if (isUnreachable && reason) {
    summary = t(reason.key, reason.params)
  } else if (report) {
    summary = VERDICTS.map(
      (verdict) =>
        `${t(verdict.labelKey)}: ${t(verdict.values[report.verdicts[verdict.id]])}`
    ).join(' · ')
  }

  let gauge: { value: number; label: number | null; caption: string } = {
    value: plan.length > 0 ? (finished / plan.length) * 100 : 0,
    label: plan.length > 0 ? finished : null,
    caption: plan.length > 0 ? `/ ${plan.length}` : '/ 100',
  }
  if (isUnreachable) {
    gauge = { value: 0, label: null, caption: '/ 100' }
  } else if (report) {
    gauge = { value: report.score, label: report.score, caption: '/ 100' }
  }

  return (
    <section
      className={cn(
        'bg-card ring-foreground/10 relative overflow-hidden rounded-xl ring-1',
        tone.variable
      )}
    >
      <HeroBackdrop active={isRunning} />
      <div className='relative flex flex-col gap-6 p-4 sm:p-6 lg:flex-row lg:items-center lg:gap-10'>
        <div className='min-w-0 flex-1'>
          <div aria-live='polite'>
            <div className='flex flex-wrap items-center gap-x-3 gap-y-1.5 text-sm'>
              <Pop
                key={pill}
                className={cn(
                  'rounded-full px-2.5 py-0.5 text-xs font-semibold',
                  tone.soft
                )}
              >
                {pill}
              </Pop>
              {subject && (
                <span className='text-muted-foreground min-w-0 truncate'>
                  {subject.name}
                  {subject.model && (
                    <span className='font-mono text-xs'>
                      {' · '}
                      {subject.model}
                    </span>
                  )}
                </span>
              )}
            </div>
            <motion.h3
              key={pill}
              initial={reduced ? false : { opacity: 0, x: -16 }}
              animate={{ opacity: 1, x: 0 }}
              transition={MOTION_TRANSITION.slow}
              className='mt-3 text-2xl font-semibold tracking-tight text-balance tabular-nums sm:text-3xl'
            >
              {title}
            </motion.h3>
            {!isRunning && (
              <p className='text-muted-foreground mt-2 text-sm text-pretty'>
                {summary}
              </p>
            )}
          </div>
          {isRunning && <RunningTicker running={props.state.running} />}
          <div className='mt-5 grid grid-cols-2 gap-2.5 md:grid-cols-4'>
            <StatTile label={t('Checks passed')}>
              {conclusive > 0 ? (
                <>
                  <AnimatedNumber value={counts.pass} /> / {conclusive}
                </>
              ) : undefined}
            </StatTile>
            <StatTile label={t('Evidence coverage')} unit='%'>
              {report && !isUnreachable ? (
                <AnimatedNumber value={report.coverage} />
              ) : undefined}
            </StatTile>
            <StatTile label={t('Tokens used')}>
              {report ? (
                <AnimatedNumber
                  value={report.stats.input_tokens + report.stats.output_tokens}
                  format={(value) => formatCompactNumber(value, locale)}
                />
              ) : undefined}
            </StatTile>
            <StatTile
              label={t('Duration')}
              unit={
                report
                  ? `s · ${t('{{requests}} requests', { requests: report.stats.requests })}`
                  : undefined
              }
            >
              {report ? (
                <AnimatedNumber
                  value={Math.round(
                    (report.finished_at - report.started_at) / 1000
                  )}
                />
              ) : undefined}
            </StatTile>
          </div>
        </div>

        <div className='flex flex-col items-center gap-4 sm:flex-row lg:flex-col'>
          <ScoreGauge
            key={report ? 'score' : 'progress'}
            scanning={isRunning}
            {...gauge}
          />
          {report && report.deductions.length > 0 && (
            <ul
              aria-label={t('Deductions')}
              className='flex max-w-72 flex-wrap justify-center gap-1.5 text-xs'
            >
              {report.deductions.slice(0, 4).map((deduction, index) => (
                <li key={deduction.id}>
                  <Pop
                    delay={0.4 + index * 0.1}
                    className='bg-background/60 block rounded-md border px-1.5 py-0.5'
                  >
                    {t(CHECK_LABEL_KEYS[deduction.id])}{' '}
                    <span
                      className={cn(
                        'font-medium tabular-nums',
                        TONE_STYLES.danger.text
                      )}
                    >
                      −{deduction.points}
                    </span>
                  </Pop>
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>
    </section>
  )
}
