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
import i18next from 'i18next'
import { describe, expect, test } from 'vitest'

import {
  reportFileName,
  reportHtml,
  reportJson,
  type ReportOptions,
} from '../lib/report-export'

const HOST = 'relay.example.com'

function options(anonymous: boolean): ReportOptions {
  const report: ReportOptions['report'] = {
    model: 'claude/opus 5',
    full: true,
    started_at: Date.UTC(2026, 11, 7, 1),
    finished_at: Date.UTC(2026, 11, 7, 2),
    level: 'risky',
    score: 40,
    coverage: 90,
    deductions: [{ id: 'shell', points: 8 }],
    verdicts: {
      injection: 'fail',
      signature: 'pass',
      authenticity: 'skip',
      intelligence: 'unknown',
    },
    stats: {
      requests: 2,
      failed: 1,
      throttled: 0,
      input_tokens: 10,
      output_tokens: 5,
      avg_ttft_ms: 800,
      p95_latency_ms: 1200,
      tokens_per_second: 60,
    },
    models: [
      {
        model: 'm1',
        available: false,
        latency_ms: 5,
        error: `${HOST} is down`,
      },
    ],
  }
  return {
    report,
    anonymous,
    t: i18next.t,
    language: 'en',
    state: {
      phase: 'done',
      subject: { name: '#1 <script>alert(1)</script>', model: report.model },
      running: [],
      report,
      checks: {
        shell: {
          id: 'shell',
          domain: 'authenticity',
          weight: 8,
          status: 'fail',
          summary: {
            key: 'The model runs inside {{shell}}',
            params: { shell: '<img src=x onerror=alert(2)>' },
          },
          evidence: [
            {
              label: 'context question',
              request: {},
              status: 200,
              latency_ms: 5,
              response: `<b>${HOST}</b>`,
            },
          ],
        },
        stream: {
          id: 'stream',
          domain: 'protocol',
          weight: 5,
          status: 'unknown',
          summary: {
            key: 'Request failed - {{error}}',
            params: { error: `${HOST} refused` },
          },
        },
      },
    },
  }
}

describe('HTML report', () => {
  const page = () =>
    new DOMParser().parseFromString(reportHtml(options(false)), 'text/html')

  test('never contains markup that came from the upstream or a channel name', () => {
    expect(page().querySelectorAll('script, img, pre b')).toHaveLength(0)
    const text = page().body.textContent
    expect(text).toContain('#1 <script>alert(1)</script>')
    expect(text).toContain('onerror=alert(2)')
    expect(text).toContain(`<b>${HOST}</b>`)
  })

  test('forbids scripts and outside requests', () => {
    const policy = page().querySelector(
      'meta[http-equiv="Content-Security-Policy"]'
    )
    expect(policy?.getAttribute('content')).toContain("default-src 'none'")
  })
})

describe('anonymous report', () => {
  test.each([
    ['HTML', reportHtml],
    ['JSON', reportJson],
  ])('%s keeps the verdict but nothing that names the channel', (_, render) => {
    expect(render(options(false))).toContain(HOST)

    const shared = render(options(true))
    expect(shared).not.toContain(HOST)
    expect(shared).not.toContain('alert(1)')
    expect(shared).toContain('Anonymous channel')
    expect(shared).toContain('m1')
  })
})

test('the file name is safe on every file system', () => {
  expect(reportFileName(options(false), 'json')).toBe(
    'claude-quality-claude-opus-5-2026-12-07.json'
  )
})
