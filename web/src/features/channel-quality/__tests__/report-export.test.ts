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

import { DEFAULT_OPTIONS } from '../lib/presets'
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
    options: DEFAULT_OPTIONS,
    started_at: Date.UTC(2026, 11, 7, 1),
    finished_at: Date.UTC(2026, 11, 7, 2),
    level: 'risky',
    score: 40,
    coverage: 90,
    deductions: [{ id: 'shell', points: 8 }],
    domains: [
      { id: 'authenticity', score: 57, coverage: 100 },
      { id: 'protocol', score: 0, coverage: 0 },
    ],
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
        status: 'fail',
        available: false,
        latency_ms: 5,
        signature: 'unknown',
        reasoning: 'unknown',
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
      plan: ['shell', 'stream', 'sig_fresh', 'pelican'],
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
          items: [
            {
              name: 'Event order',
              status: 'unknown',
              expected: 'message_start',
              actual: `connect https://${HOST}:8443/v1 (203.0.113.9)`,
            },
          ],
          metrics: { headers: { via: HOST } },
        },
        sig_fresh: {
          id: 'sig_fresh',
          domain: 'signature',
          weight: 10,
          status: 'fail',
          metrics: {
            samples: [
              {
                name: 'First request',
                state: 'reused',
                reason: 'Different requests returned the same signature',
              },
            ],
          },
        },
        pelican: {
          id: 'pelican',
          domain: 'intelligence',
          weight: 2,
          status: 'warn',
          metrics: {
            pelicans: [
              {
                model: 'claude-opus-5-5',
                score: 100,
                svg: '<svg><script>alert(3)</script><circle r="9"/></svg>',
              },
              { model: 'm2', score: 0, error: `${HOST} timed out` },
            ],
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
    expect(page().querySelectorAll('script, svg, pre b')).toHaveLength(0)
    const text = page().body.textContent
    expect(text).toContain('#1 <script>alert(1)</script>')
    expect(text).toContain('onerror=alert(2)')
    expect(text).toContain(`<b>${HOST}</b>`)
  })

  test('shows what the model drew as an image, where scripts cannot run', () => {
    const sources = [...page().querySelectorAll('img')].map((image) =>
      image.getAttribute('src')
    )
    expect(sources).toEqual([
      expect.stringMatching(/^data:image\/svg\+xml;charset=utf-8,%3Csvg/),
    ])
  })

  test('forbids scripts and outside requests', () => {
    const policy = page().querySelector(
      'meta[http-equiv="Content-Security-Policy"]'
    )
    expect(policy?.getAttribute('content')).toBe(
      "default-src 'none'; style-src 'unsafe-inline'; img-src data:"
    )
  })

  test('heads a domain with its score only when its checks gave answers', () => {
    const headings = [...page().querySelectorAll('h2')].map(
      (heading) => heading.textContent
    )
    expect(headings).toContain('Authenticity and injection · 57 of 100')
    expect(headings).toContain('Connection and protocol')
  })

  test('states what each signature and condition proved to be', () => {
    const text = page().body.textContent
    expect(text).toContain('Reused signature')
    expect(text).toContain('Different requests returned the same signature')
    expect(text).toContain('Event order')
    expect(text).toContain('message_start')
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
    expect(shared).not.toContain('203.0.113.9')
    expect(shared).not.toContain('alert(1)')
    expect(shared).toContain('Event order')
    expect(shared).toContain('claude-opus-5-5')
    expect(shared).toContain('Anonymous channel')
    expect(shared).toContain('m1')
  })
})

test('the file name is safe on every file system', () => {
  expect(reportFileName(options(false), 'json')).toBe(
    'claude-quality-claude-opus-5-2026-12-07.json'
  )
})
