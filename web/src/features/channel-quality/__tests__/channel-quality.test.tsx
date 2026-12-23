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
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { render, screen, waitFor, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'
import { handleServerError } from '@/lib/handle-server-error'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { ChannelQuality } from '..'
import { DEFAULT_OPTIONS } from '../lib/presets'
import type { QualityCheck, QualityEvent, QualityReport } from '../types'

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  getRouteApi: () => ({ useSearch: () => ({ channel: 7 }) }),
}))
vi.mock('@/lib/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/api')>()),
  getFreshAuthHeaders: async () => ({ Authorization: 'Bearer test' }),
}))
vi.mock('@/lib/handle-server-error', () => ({ handleServerError: vi.fn() }))

const originalAuth = useAuthStore.getState().auth
const fetchMock = vi.fn<typeof fetch>()

const injection: QualityCheck = {
  id: 'injection',
  domain: 'authenticity',
  weight: 10,
  status: 'fail',
  summary: { key: 'Hidden prompt found' },
  items: [
    {
      name: 'Tokens of a one-word request',
      status: 'fail',
      expected: '≤ 12',
      actual: '1184',
    },
  ],
  evidence: [
    {
      label: 'one-word prompt',
      request: { model: 'claude-opus-5-5' },
      status: 200,
      latency_ms: 321,
      // Multi-byte text, to be cut in the middle of a character below.
      response: { text: '隐藏提示词' },
    },
  ],
}

const report: QualityReport = {
  model: 'claude-opus-5-5',
  options: DEFAULT_OPTIONS,
  started_at: 1,
  finished_at: 2,
  level: 'risky',
  score: 41,
  coverage: 73,
  deductions: [],
  verdicts: {
    injection: 'fail',
    signature: 'pass',
    authenticity: 'fail',
    intelligence: 'pass',
  },
  stats: {
    requests: 14,
    failed: 0,
    throttled: 0,
    input_tokens: 10,
    output_tokens: 5,
    avg_ttft_ms: 800,
    p95_latency_ms: 1200,
    tokens_per_second: 60,
  },
}

/** An event stream the test writes to, cut into chunks of a few bytes. */
function openStream() {
  let controller!: ReadableStreamDefaultController<Uint8Array>
  const body = new ReadableStream<Uint8Array>({
    start: (value) => {
      controller = value
    },
  })
  fetchMock.mockImplementationOnce(async (_, init) => {
    init?.signal?.addEventListener('abort', () =>
      controller.error(init.signal?.reason)
    )
    return new Response(body, {
      headers: { 'Content-Type': 'text/event-stream; charset=utf-8' },
    })
  })
  return {
    send: (event: QualityEvent) => {
      const bytes = new TextEncoder().encode(
        `: ping\n\ndata: ${JSON.stringify(event)}\n\n`
      )
      for (let at = 0; at < bytes.length; at += 7) {
        controller.enqueue(bytes.slice(at, at + 7))
      }
    },
    close: () => controller.close(),
  }
}

function renderPage() {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <ChannelQuality />
    </QueryClientProvider>
  )
  return userEvent.setup()
}

async function start(user: ReturnType<typeof userEvent.setup>) {
  const button = await screen.findByRole('button', { name: 'Start test' })
  await waitFor(() => expect(button).toBeEnabled())
  await user.click(button)
}

beforeEach(() => {
  localStorage.clear()
  vi.stubGlobal('fetch', fetchMock)
  useAuthStore.setState({
    auth: {
      ...originalAuth,
      user: { id: 1, username: 'root', role: ROLE.SUPER_ADMIN },
    },
  })
  vi.spyOn(api, 'get').mockResolvedValue({
    data: {
      success: true,
      data: {
        items: [
          {
            id: 7,
            name: 'Main',
            type: 14,
            models: 'claude-haiku-5-5,claude-opus-5-5',
          },
        ],
        total: 1,
      },
    },
  })
})

afterEach(() => {
  useAuthStore.setState({ auth: originalAuth })
  fetchMock.mockReset()
  vi.mocked(handleServerError).mockReset()
  vi.unstubAllGlobals()
  vi.restoreAllMocks()
})

test('tests the linked channel, shows results as they arrive and keeps the verdict', async () => {
  const stream = openStream()
  const user = renderPage()
  await start(user)

  const [url, init] = fetchMock.mock.calls[0]
  expect(url).toBe('/api/channel/quality/channel')
  expect(JSON.parse(String(init?.body))).toEqual({
    channel_id: 7,
    models: ['claude-opus-5-5'],
    options: DEFAULT_OPTIONS,
    official_key: '',
    official_base_url: '',
  })
  // Any other Accept would let the gateway's gzip hold the events back.
  expect(new Headers(init?.headers).get('Accept')).toBe('text/event-stream')

  stream.send({
    type: 'start',
    model: 'claude-opus-5-5',
    checks: [{ id: 'injection' }, { id: 'sig_fresh' }],
  })
  stream.send({ type: 'running', id: 'injection' })
  stream.send({ type: 'check', check: injection })
  const results = await screen.findAllByText('Hidden prompt found')
  expect(screen.getByRole('button', { name: 'Stop' })).toBeVisible()
  expect(
    screen.queryByRole('button', { name: 'Download report' })
  ).not.toBeInTheDocument()

  await user.click(results[0])
  const sheet = await screen.findByRole('dialog')
  expect(within(sheet).getByText('Tokens of a one-word request')).toBeVisible()
  expect(within(sheet).getByText('≤ 12')).toBeVisible()
  expect(within(sheet).getByText('1184')).toBeVisible()
  expect(within(sheet).getByText('one-word prompt')).toBeVisible()
  expect(within(sheet).getByText(/隐藏提示词/)).toBeVisible()
  await user.keyboard('{Escape}')

  stream.send({ type: 'done', report })
  stream.close()
  expect(await screen.findByText('High risk, not recommended')).toBeVisible()
  expect(
    await screen.findByRole('button', { name: 'Download report' })
  ).toBeVisible()
  expect(
    JSON.parse(localStorage.getItem('channel-quality-recent') ?? '[]')
  ).toEqual([
    expect.objectContaining({ name: '#7 Main', level: 'risky', score: 41 }),
  ])
  expect(handleServerError).not.toHaveBeenCalled()
})

test('after a test each domain that gave answers shows its own score', async () => {
  const stream = openStream()
  const user = renderPage()
  await start(user)

  stream.send({
    type: 'start',
    model: 'claude-opus-5-5',
    checks: [{ id: 'injection' }, { id: 'sig_fresh' }],
  })
  stream.send({
    type: 'done',
    report: {
      ...report,
      domains: [
        { id: 'authenticity', score: 57, coverage: 100 },
        { id: 'signature', score: 0, coverage: 0 },
      ],
    },
  })
  stream.close()

  expect(await screen.findByText('57 of 100')).toBeInTheDocument()
  expect(screen.queryByText('0 of 100')).not.toBeInTheDocument()
})

test('Stop ends the request, keeps what is known and reports no error', async () => {
  const stream = openStream()
  const user = renderPage()
  await start(user)
  stream.send({ type: 'check', check: injection })
  await screen.findAllByText('Hidden prompt found')

  const stop = screen.getByRole('button', { name: 'Stop' })
  await user.click(stop)

  expect(fetchMock.mock.calls[0][1]?.signal?.aborted).toBe(true)
  expect(await screen.findByText('The test was stopped')).toBeVisible()
  // Browsers submit the form when the clicked element becomes its submit
  // button, which would start the test again. jsdom does not.
  expect(screen.getByRole('button', { name: 'Start test' })).not.toBe(stop)
  expect(fetchMock).toHaveBeenCalledOnce()
  expect(screen.getAllByText('Hidden prompt found')[0]).toBeVisible()
  expect(handleServerError).not.toHaveBeenCalled()
})

test.each([
  {
    name: 'the server refuses the test',
    reply: () =>
      fetchMock.mockResolvedValueOnce(
        Response.json({ success: false, message: 'No enabled channel key' })
      ),
    message: 'No enabled channel key',
  },
  {
    name: 'the connection ends before the verdict',
    reply: () => {
      const stream = openStream()
      stream.send({ type: 'check', check: injection })
      stream.close()
    },
    message: '',
  },
])('a failed test is reported when $name', async ({ reply, message }) => {
  reply()
  const user = renderPage()
  await start(user)

  await waitFor(() => expect(handleServerError).toHaveBeenCalledOnce())
  const error = vi.mocked(handleServerError).mock.calls[0][0] as Error
  expect(error.message).toContain(message)
  expect(
    await screen.findByRole('button', { name: 'Start test' })
  ).toBeEnabled()
  expect(localStorage.getItem('channel-quality-recent')).toBeNull()
})

test('a custom endpoint is tested with its own key, which is not stored', async () => {
  const stream = openStream()
  const user = renderPage()
  await user.click(await screen.findByRole('tab', { name: 'Custom endpoint' }))
  await user.click(
    screen.getByRole('radio', { name: /Quick intelligence test/ })
  )
  await user.type(
    screen.getByLabelText('Base URL'),
    'https://relay.example.com'
  )
  await user.type(screen.getByLabelText('API Key'), 'sk-private')
  await start(user)

  const [url, init] = fetchMock.mock.calls[0]
  expect(url).toBe('/api/channel/quality/custom')
  expect(JSON.parse(String(init?.body))).toEqual({
    base_url: 'https://relay.example.com',
    key: 'sk-private',
    proxy: '',
    models: [],
    options: {
      ...DEFAULT_OPTIONS,
      fingerprint: false,
      audit: false,
      cache: false,
      media: false,
      all_models: false,
    },
    official_key: '',
    official_base_url: '',
  })

  stream.send({ type: 'done', report })
  stream.close()
  await screen.findByText('High risk, not recommended')
  expect(JSON.stringify(localStorage)).not.toContain('sk-private')
})

test('a key field is never taken for a login and filled in', async () => {
  const user = renderPage()
  await user.click(await screen.findByRole('tab', { name: 'Custom endpoint' }))

  // A password input would make the browser offer the console's own login.
  const key = screen.getByLabelText('API Key')
  expect(key).not.toHaveAttribute('type', 'password')
  expect(key).toHaveAttribute('autocomplete', 'off')
  expect(screen.getByLabelText('Base URL')).toHaveAttribute(
    'autocomplete',
    'off'
  )
})

test('the settings decide which checks run', async () => {
  openStream()
  const user = renderPage()
  await user.click(
    await screen.findByRole('radio', { name: /Deep protocol audit/ })
  )
  expect(screen.getByRole('button', { name: /Beta matrix/ })).toBeVisible()

  await user.click(
    screen.getByRole('button', { name: /Advanced settings and single tests/ })
  )
  await user.click(screen.getByRole('switch', { name: /^Images and PDF/ }))
  await user.selectOptions(screen.getByLabelText('Reasoning effort'), 'max')
  await user.selectOptions(
    screen.getByLabelText('Acceptance profile'),
    'official'
  )
  expect(
    screen.queryByRole('button', { name: /PDF reading/ })
  ).not.toBeInTheDocument()
  await start(user)

  const body = JSON.parse(String(fetchMock.mock.calls[0][1]?.body))
  expect(body.options).toEqual({
    ...DEFAULT_OPTIONS,
    strict: true,
    security: true,
    media: false,
    effort: 'max',
    profile: 'official',
  })
})

test('an admin without the sensitive-write permission cannot test a custom endpoint', async () => {
  useAuthStore.setState({
    auth: {
      ...originalAuth,
      user: { id: 2, username: 'admin', role: ROLE.ADMIN },
    },
  })
  renderPage()

  expect(
    await screen.findByRole('tab', { name: 'Saved channel' })
  ).toBeVisible()
  expect(
    screen.queryByRole('tab', { name: 'Custom endpoint' })
  ).not.toBeInTheDocument()
})

test('pasted signatures are decoded without testing an upstream', async () => {
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      data: [
        {
          digest: 'a1b2c3d4e5f6',
          preview: 'EqQB',
          characters: 8,
          bytes: 6,
          format: 'invalid',
          sealed: 0,
          entropy: 0,
          repeated: true,
          fields: [],
          matches: [
            {
              name: 'f17: fixed value',
              status: 'warn',
              expected: '1',
              actual: '9',
            },
          ],
        },
      ],
    },
  })
  const user = renderPage()
  await user.click(
    await screen.findByRole('button', { name: 'Decode signatures offline' })
  )
  const dialog = await screen.findByRole('dialog')
  await user.type(
    within(dialog).getByLabelText('Reply or signature'),
    'EqQB EqQB'
  )
  await user.click(within(dialog).getByRole('button', { name: 'Decode' }))

  expect(await within(dialog).findByText('Reused signature')).toBeVisible()
  expect(within(dialog).getByText('Bad signature')).toBeVisible()
  expect(within(dialog).getByText('a1b2c3d4e5f6')).toBeVisible()
  expect(
    within(dialog).getByRole('row', { name: 'f17: fixed value 1 Warning9' })
  ).toBeVisible()
  expect(post).toHaveBeenCalledWith('/api/channel/quality/signature', {
    text: 'EqQB EqQB',
  })
  expect(fetchMock).not.toHaveBeenCalled()
})
