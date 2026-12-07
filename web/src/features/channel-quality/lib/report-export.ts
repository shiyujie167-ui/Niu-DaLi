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

import { formatDateTimeStr } from '@/lib/format'

import {
  CHECK_LABEL_KEYS,
  DOMAINS,
  LEVEL_META,
  STATE_META,
  type Tone,
  VERDICTS,
} from '../constants'
import type { IQItem, QualityReport, QualityState } from '../types'
import { checkState } from './quality-state'
import { REPORT_CSS } from './report-css'

const TONE_COLORS: Record<Tone, string> = {
  success: '#16a37b',
  warning: '#d58a0c',
  danger: '#dc3b3b',
  info: '#2b87d1',
  neutral: '#7d8794',
}

export interface ReportOptions {
  state: QualityState
  report: QualityReport
  anonymous: boolean
  t: TFunction
  language: string
}

function escapeHtml(value: unknown): string {
  return String(value).replaceAll(
    /[&<>"']/g,
    (character) => `&#${character.charCodeAt(0)};`
  )
}

function subjectName(options: ReportOptions): string {
  if (options.anonymous) return options.t('Anonymous channel')
  return options.state.subject?.name ?? ''
}

/**
 * What a report may show. Upstream replies and errors can name the channel's
 * host, so an anonymous report leaves them out.
 */
function reportContent(options: ReportOptions) {
  const { checks } = options.state
  const { models } = options.report
  if (!options.anonymous) return { checks, models }
  const shared: QualityState['checks'] = {}
  for (const { evidence: _evidence, ...check } of Object.values(checks)) {
    const summary = check.summary && {
      key: check.summary.key,
      params: {
        ...check.summary.params,
        ...(check.summary.params?.error != null && { error: '…' }),
      },
    }
    shared[check.id] = { ...check, summary }
  }
  return {
    checks: shared,
    models: models?.map(({ error: _error, ...model }) => model),
  }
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

/** A self-contained page: no scripts, no outside requests, and every value escaped. */
export function reportHtml(options: ReportOptions): string {
  const { state, report, t } = options
  const { checks, models: modelResults = [] } = reportContent(options)
  const level = LEVEL_META[report.level]
  const stats = report.stats
  const title = t('Claude channel quality report')
  const tiles = [
    [t('Evidence coverage'), `${report.coverage}%`],
    [t('Average TTFT'), `${stats.avg_ttft_ms} ms`],
    [t('P95 latency'), `${stats.p95_latency_ms} ms`],
    [t('Output speed'), `${stats.tokens_per_second} tok/s`],
    [t('Rate limited'), `${stats.throttled}`],
    [t('Tokens used'), `${stats.input_tokens + stats.output_tokens}`],
  ]
    .map(
      ([label, value]) =>
        `<div class="tile"><span>${escapeHtml(label)}</span><b>${escapeHtml(value)}</b></div>`
    )
    .join('')

  const verdicts = VERDICTS.map((verdict) => {
    const status = report.verdicts[verdict.id]
    const value = verdict.values[status === 'skip' ? 'unknown' : status]
    return `<div class="tile" style="--tone:${TONE_COLORS[STATE_META[status].tone]}"><span>${escapeHtml(t(verdict.labelKey))}</span><b class="tone">${escapeHtml(t(value))}</b></div>`
  }).join('')

  const domains = DOMAINS.map((domain) => {
    const rows = domain.checks
      .map(({ id, labelKey }) => {
        const check = checks[id]
        const meta = STATE_META[checkState(state, id)]
        const summary = check?.summary
          ? t(check.summary.key, check.summary.params)
          : ''
        const evidence = check?.evidence
          ? `<details><summary>JSON</summary><pre>${escapeHtml(JSON.stringify(check.evidence, null, 2))}</pre></details>`
          : ''
        return `<li style="--tone:${TONE_COLORS[meta.tone]}"><div class="row"><i></i><strong>${escapeHtml(t(labelKey))}</strong><em>${escapeHtml(t(meta.labelKey))}</em></div><p>${escapeHtml(summary)}</p>${evidence}</li>`
      })
      .join('')
    return `<section class="card"><h2>${escapeHtml(t(domain.labelKey))}</h2><ul>${rows}</ul></section>`
  }).join('')

  const items = (checks.iq?.metrics?.items ?? []) as IQItem[]
  const iq = items
    .map(
      (item) =>
        `<tr><td>${item.correct ? '✓' : '✗'}</td><td>${escapeHtml(t(item.name))}</td><td>${escapeHtml(item.expected)}</td><td>${escapeHtml(item.stated || '–')}</td></tr>`
    )
    .join('')
  const models = modelResults
    .map(
      (model) =>
        `<tr><td>${model.available ? '✓' : '✗'}</td><td>${escapeHtml(model.model)}</td><td>${model.latency_ms} ms</td></tr>`
    )
    .join('')
  const deductions = report.deductions
    .map(
      (deduction) =>
        `<span class="chip">${escapeHtml(t(CHECK_LABEL_KEYS[deduction.id]))} −${deduction.points}</span>`
    )
    .join('')

  return `<!doctype html>
<html lang="${escapeHtml(options.language)}">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'">
<title>${escapeHtml(title)}</title>
<style>${REPORT_CSS}</style>
</head>
<body>
<header class="hero" style="--tone:${TONE_COLORS[level.tone]}">
  <div>
    <span class="pill">${escapeHtml(t(level.labelKey))}</span>
    <h1>${escapeHtml(t(level.titleKey))}</h1>
    <p>${escapeHtml(title)} · ${escapeHtml(subjectName(options))} · ${escapeHtml(report.model)}<br>${escapeHtml(formatDateTimeStr(new Date(report.finished_at)))}</p>
    <div>${deductions}</div>
  </div>
  <div class="score">${report.level === 'unreachable' ? '–' : report.score}<small>/ 100</small></div>
</header>
<div class="grid four">${verdicts}</div>
<div class="grid six">${tiles}</div>
<div class="grid two">${domains}</div>
${iq ? `<section class="card"><h2>${escapeHtml(t('Reasoning test'))}</h2><table>${iq}</table></section>` : ''}
${models ? `<section class="card"><h2>${escapeHtml(t('Model availability'))}</h2><table>${models}</table></section>` : ''}
</body>
</html>`
}
