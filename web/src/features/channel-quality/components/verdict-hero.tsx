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

import { toIntlLocale } from '@/i18n/languages'
import { formatCompactNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import {
  ALL_CHECKS,
  CHECK_LABEL_KEYS,
  LEVEL_META,
  TONE_STYLES,
  VERDICTS,
} from '../constants'
import { countStates } from '../lib/quality-state'
import type { QualityState } from '../types'
import { ScoreGauge } from './score-gauge'

function StatTile(props: { label: string; value: string; hint?: string }) {
  return (
    <div className='bg-background/60 rounded-lg border px-3 py-2.5'>
      <div className='text-muted-foreground truncate text-xs'>
        {props.label}
      </div>
      <div className='mt-0.5 truncate text-lg font-semibold tabular-nums'>
        {props.value}
        {props.hint && (
          <span className='text-muted-foreground ms-1.5 text-xs font-normal'>
            {props.hint}
          </span>
        )}
      </div>
    </div>
  )
}

export function VerdictHero(props: {
  state: QualityState
  anonymous: boolean
}) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const { report, subject, phase } = props.state
  const counts = countStates(props.state)
  const finished = Object.keys(props.state.checks).length
  const conclusive = counts.pass + counts.warn + counts.fail

  const level = report ? LEVEL_META[report.level] : null
  let tone = level ? TONE_STYLES[level.tone] : TONE_STYLES.neutral
  let pill = t('Ready')
  let title = t('Choose a channel and start the test')
  if (level) {
    pill = t(level.labelKey)
    title = t(level.titleKey)
  } else if (phase === 'running') {
    tone = TONE_STYLES.info
    pill = t('Testing')
    title = t('Testing: {{done}} of {{total}} checks finished', {
      done: finished,
      total: ALL_CHECKS.length,
    })
  } else if (phase === 'stopped') {
    pill = t('Stopped')
    title = t('The test was stopped')
  }

  const unreachable = report?.level === 'unreachable'
  const scored = report != null && !unreachable
  const reason = props.state.checks.connect?.summary
  let summary = t(
    'Finds out whether a channel really serves Claude, adds hidden prompts, forges signatures or weakens the model.'
  )
  if (unreachable && reason) {
    summary = t(reason.key, reason.params)
  } else if (report) {
    summary = VERDICTS.map((verdict) => {
      const status = report.verdicts[verdict.id]
      const value = verdict.values[status === 'skip' ? 'unknown' : status]
      return `${t(verdict.labelKey)}: ${t(value)}`
    }).join(' · ')
  }

  let gauge = {
    value: (finished / ALL_CHECKS.length) * 100,
    label: String(finished),
    caption: `/ ${ALL_CHECKS.length}`,
  }
  if (unreachable) {
    gauge = { value: 0, label: '–', caption: '/ 100' }
  } else if (report) {
    gauge = {
      value: report.score,
      label: String(report.score),
      caption: '/ 100',
    }
  }

  return (
    <section
      aria-live='polite'
      className={cn(
        'bg-card ring-foreground/10 relative overflow-hidden rounded-xl ring-1',
        tone.variable
      )}
    >
      <div
        aria-hidden='true'
        className='absolute inset-0 bg-[radial-gradient(90%_120%_at_100%_0%,color-mix(in_oklab,var(--tone)_16%,transparent),transparent_65%)]'
      />
      <div
        aria-hidden='true'
        className='absolute inset-x-0 top-0 h-0.5 bg-(--tone)'
      />
      <div className='relative flex flex-col gap-6 p-4 sm:p-6 lg:flex-row lg:items-center'>
        <div className='min-w-0 flex-1'>
          <div className='flex flex-wrap items-center gap-x-3 gap-y-1.5 text-sm'>
            <span
              className={cn(
                'rounded-full px-2.5 py-0.5 text-xs font-semibold',
                tone.soft
              )}
            >
              {pill}
            </span>
            {subject && (
              <span className='text-muted-foreground min-w-0 truncate'>
                {props.anonymous ? t('Anonymous channel') : subject.name}
                {' · '}
                <span className='font-mono text-xs'>{subject.model}</span>
              </span>
            )}
          </div>
          <h3 className='mt-3 text-2xl font-semibold tracking-tight text-balance sm:text-3xl'>
            {title}
          </h3>
          <p className='text-muted-foreground mt-2 text-sm text-pretty'>
            {summary}
          </p>
          <div className='mt-5 grid grid-cols-2 gap-2.5 md:grid-cols-4'>
            <StatTile
              label={t('Checks passed')}
              value={conclusive > 0 ? `${counts.pass} / ${conclusive}` : '–'}
            />
            <StatTile
              label={t('Evidence coverage')}
              value={scored ? `${report.coverage}%` : '–'}
            />
            <StatTile
              label={t('Tokens used')}
              value={
                report
                  ? formatCompactNumber(
                      report.stats.input_tokens + report.stats.output_tokens,
                      locale
                    )
                  : '–'
              }
            />
            <StatTile
              label={t('Duration')}
              value={
                report
                  ? `${Math.round((report.finished_at - report.started_at) / 1000)} s`
                  : '–'
              }
              hint={
                report
                  ? t('{{requests}} requests', {
                      requests: report.stats.requests,
                    })
                  : undefined
              }
            />
          </div>
        </div>

        <div className='flex flex-col items-center gap-4 sm:flex-row lg:flex-col'>
          <ScoreGauge {...gauge} />
          {report && report.deductions.length > 0 && (
            <ul
              aria-label={t('Deductions')}
              className='flex max-w-64 flex-wrap justify-center gap-1.5 text-xs'
            >
              {report.deductions.slice(0, 4).map((deduction) => (
                <li
                  key={deduction.id}
                  className='bg-background/60 rounded-md border px-1.5 py-0.5'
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
                </li>
              ))}
            </ul>
          )}
        </div>
      </div>
    </section>
  )
}
