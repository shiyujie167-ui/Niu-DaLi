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
import type { TFunction } from 'i18next'

import type { CheckItem, Pelican, QualityReport, QualityState } from '../types'

export interface ReportOptions {
  state: QualityState
  report: QualityReport
  anonymous: boolean
  t: TFunction
  language: string
}

// Addresses and host names, which upstream replies can quote.
const ADDRESS =
  /\b[a-z][a-z+]*:\/\/\S+|\b(?:\d{1,3}\.){3}\d{1,3}\b|\b(?:[\w-]+\.)+[a-z]{2,}\b/gi

/** The metrics an anonymous report keeps: they hold no upstream errors or headers. */
const SHARED_METRICS = new Set([
  'samples',
  'forgeries',
  'clocks',
  'items',
  'turns',
])

export function subjectName(options: ReportOptions): string {
  if (options.anonymous) return options.t('Anonymous channel')
  return options.state.subject?.name ?? ''
}

/**
 * What a report may show. Upstream replies, errors and headers can name the
 * channel's host, so an anonymous report leaves them out.
 */
export function reportContent(options: ReportOptions) {
  const { checks } = options.state
  const { models } = options.report
  if (!options.anonymous) return { checks, models }

  const channel = options.state.subject?.name
  const scrub = (text: string) => {
    const named = channel ? text.replaceAll(channel, '…') : text
    return named.replaceAll(ADDRESS, '…')
  }
  const scrubItem = (item: CheckItem): CheckItem =>
    item.actual ? { ...item, actual: scrub(item.actual) } : item
  const shared: QualityState['checks'] = {}
  for (const { evidence: _evidence, ...check } of Object.values(checks)) {
    const params = Object.entries(check.summary?.params ?? {}).map(
      ([name, value]) => {
        if (name === 'error') return [name, '…']
        return [name, typeof value === 'string' ? scrub(value) : value]
      }
    )
    const metrics = Object.entries(check.metrics ?? {}).filter(([name]) =>
      SHARED_METRICS.has(name)
    )
    const pelicans = pelicansOf(check.metrics).map(
      ({ error: _error, ...pelican }) => pelican
    )
    shared[check.id] = {
      ...check,
      summary: check.summary && {
        key: check.summary.key,
        params: Object.fromEntries(params),
      },
      items: check.items?.map(scrubItem),
      metrics: {
        ...Object.fromEntries(metrics),
        ...(pelicans.length > 0 && { pelicans }),
      },
    }
  }
  return {
    checks: shared,
    models: models?.map(({ error: _error, ...model }) => model),
  }
}

function pelicansOf(metrics: Record<string, unknown> | undefined): Pelican[] {
  return (metrics?.pelicans ?? []) as Pelican[]
}

export function reportJson(options: ReportOptions): string {
  const { checks, models } = reportContent(options)
  return JSON.stringify(
    {
      channel: subjectName(options),
      ...options.report,
      models,
      checks: Object.values(checks),
    },
    null,
    2
  )
}

export function reportFileName(
  options: ReportOptions,
  extension: string
): string {
  const day = new Date(options.report.finished_at).toISOString().slice(0, 10)
  const model = options.report.model.replaceAll(/[^a-z0-9.-]+/gi, '-')
  return `claude-quality-${model}-${day}.${extension}`
}
