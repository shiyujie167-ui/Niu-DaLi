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

import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card'
import { toIntlLocale } from '@/i18n/languages'
import { formatNumber } from '@/lib/format'
import { cn } from '@/lib/utils'

import { TONE_STYLES, STATE_META, VERDICTS } from '../constants'
import type { CheckState, QualityPhase, QualityState } from '../types'
import { StatePill } from './check-state'

/** What a verdict shows until the report decides it. */
const UNDECIDED: Record<QualityPhase, CheckState> = {
  idle: 'pending',
  running: 'running',
  stopped: 'skip',
  done: 'skip',
}

export function CoreVerdicts(props: { state: QualityState }) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const { report, phase } = props.state
  const stats = report?.stats
  // A time or speed of zero was not measured.
  const metrics = [
    {
      label: t('Average TTFT'),
      value: stats?.avg_ttft_ms || undefined,
      unit: 'ms',
    },
    {
      label: t('P95 latency'),
      value: stats?.p95_latency_ms || undefined,
      unit: 'ms',
    },
    {
      label: t('Output speed'),
      value: stats?.tokens_per_second || undefined,
      unit: 'tok/s',
    },
    { label: t('Rate limited'), value: stats?.throttled, unit: '' },
  ]

  return (
    <Card>
      <CardHeader>
        <CardTitle>{t('Verdicts and performance')}</CardTitle>
      </CardHeader>
      <CardContent className='flex flex-1 flex-col gap-4'>
        <ul className='flex flex-1 flex-col divide-y'>
          {VERDICTS.map((verdict) => {
            const state = report?.verdicts[verdict.id] ?? UNDECIDED[phase]
            const Icon = verdict.icon
            const value =
              state in verdict.values
                ? t(verdict.values[state as keyof typeof verdict.values])
                : undefined
            return (
              <li
                key={verdict.id}
                className='flex flex-1 items-center gap-3 py-2.5'
              >
                <Icon
                  aria-hidden='true'
                  className={cn(
                    'size-4',
                    TONE_STYLES[STATE_META[state].tone].text
                  )}
                />
                <span className='flex-1 font-medium'>
                  {t(verdict.labelKey)}
                </span>
                <StatePill state={state} label={value} />
              </li>
            )
          })}
        </ul>
        <dl className='grid grid-cols-2 gap-2.5'>
          {metrics.map((metric) => (
            <div
              key={metric.label}
              className='bg-muted/50 rounded-lg px-3 py-2.5'
            >
              <dt className='text-muted-foreground truncate text-xs'>
                {metric.label}
              </dt>
              <dd className='mt-0.5 text-lg font-semibold tabular-nums'>
                {metric.value == null
                  ? '–'
                  : formatNumber(metric.value, locale)}
                {metric.value != null && (
                  <span className='text-muted-foreground ms-1 text-xs font-normal'>
                    {metric.unit}
                  </span>
                )}
              </dd>
            </div>
          ))}
        </dl>
      </CardContent>
    </Card>
  )
}
