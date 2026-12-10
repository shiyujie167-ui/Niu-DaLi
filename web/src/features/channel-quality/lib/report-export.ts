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
import { formatDateTimeStr } from '@/lib/format'

import { LEVEL_META, STATE_META, VERDICTS } from '../constants'
import { CHECK_LABEL_KEYS, DOMAINS } from './catalog'
import { checkState } from './quality-state'
import {
  reportContent,
  reportFileName,
  reportJson,
  type ReportOptions,
  subjectName,
} from './report-content'
import { REPORT_CSS } from './report-css'
import {
  escapeHtml,
  modelSection,
  pelicanSection,
  reasoningSection,
  signatureSection,
  TONE_COLORS,
} from './report-sections'

export { reportFileName, reportJson, type ReportOptions }

/** A self-contained page: no scripts, no outside requests, and every value escaped. */
export function reportHtml(options: ReportOptions): string {
  const { state, report, t } = options
  const content = reportContent(options)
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
    return `<div class="tile" style="--tone:${TONE_COLORS[STATE_META[status].tone]}"><span>${escapeHtml(t(verdict.labelKey))}</span><b class="tone">${escapeHtml(t(verdict.values[status]))}</b></div>`
  }).join('')

  const domains = DOMAINS.map((domain) => {
    const rows = domain.checks
      .filter((check) => state.plan.includes(check.id))
      .map(({ id, labelKey }) => {
        const check = content.checks[id]
        const meta = STATE_META[checkState(state, id)]
        const summary = check?.summary
          ? t(check.summary.key, check.summary.params)
          : ''
        const items = (check?.items ?? [])
          .map(
            (item) =>
              `<tr style="--tone:${TONE_COLORS[STATE_META[item.status].tone]}"><td><i class="dot"></i></td><td>${escapeHtml(t(item.name))}</td><td>${escapeHtml(item.expected || '–')}</td><td>${escapeHtml(item.actual || '–')}</td></tr>`
          )
          .join('')
        const conditions = items
          ? `<details><summary>${escapeHtml(t('Conditions'))} (${check?.items?.length})</summary><table><tr><th></th><th></th><th>${escapeHtml(t('Expected'))}</th><th>${escapeHtml(t('Actual'))}</th></tr>${items}</table></details>`
          : ''
        const evidence = check?.evidence
          ? `<details><summary>JSON</summary><pre>${escapeHtml(JSON.stringify(check.evidence, null, 2))}</pre></details>`
          : ''
        return `<li style="--tone:${TONE_COLORS[meta.tone]}"><div class="row"><i class="dot"></i><strong>${escapeHtml(t(labelKey))}</strong><em>${escapeHtml(t(meta.labelKey))}</em></div><p>${escapeHtml(summary)}</p>${conditions}${evidence}</li>`
      })
      .join('')
    const score = report.domains?.find((item) => item.id === domain.id)
    const heading = score?.coverage
      ? `${t(domain.labelKey)} · ${t('{{score}} of 100', { score: score.score })}`
      : t(domain.labelKey)
    return rows
      ? `<section class="card"><h2>${escapeHtml(heading)}</h2><ul>${rows}</ul></section>`
      : ''
  }).join('')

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
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; img-src data:">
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
${signatureSection(content.checks, t)}
<div class="grid two">${domains}</div>
${reasoningSection(content.checks, t)}
${pelicanSection(content.checks, t)}
${modelSection(content.models, t)}
</body>
</html>`
}
