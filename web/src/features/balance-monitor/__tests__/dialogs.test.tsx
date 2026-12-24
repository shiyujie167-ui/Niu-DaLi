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
import {
  cleanup,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { BalanceMonitor } from '..'
import type { BalanceMonitorSite, BalanceMonitorState } from '../types'

// The balance trend chart is outside these dialog checks.
vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))
vi.mock('@visactor/vchart', () => ({
  ThemeManager: { setCurrentTheme: vi.fn() },
}))

const site: BalanceMonitorSite = {
  id: 3,
  name: 'Upstream A',
  base_url: 'https://upstream-a.example.com',
  kind: 'newapi',
  unit: 'cny',
  cny_per_usd: 0,
  enabled: true,
  user_id: 1,
  has_token: true,
  has_cookie: false,
  credential_expires_at: 0,
  alert_threshold: 0,
  alert_repeat_minutes: 0,
  alerting: false,
  channel_ids: [],
  created_time: 1_700_000_000,
  updated_time: 1_700_000_000,
  window: {
    start: 1_699_913_600,
    end: 1_700_000_000,
    hours: 24,
    available: false,
    reason: 'no_channels',
    revenue_cny: 0,
    revenue_usd: 0,
    cost_cny: 0,
    profit_cny: 0,
    topup_cny: 0,
    margin: 0,
    covered_hours: 0,
    full: false,
    requests: 0,
    samples: 0,
  },
}

function stateWith(sites: BalanceMonitorSite[]): BalanceMonitorState {
  return {
    currency: 'CNY',
    exchange_rate: 7.3,
    cny_per_billed_usd: 6.65,
    quota_per_unit: 500_000,
    sample_interval: 300,
    updated_at: 1_700_000_000,
    start_timestamp: 1_699_913_600,
    end_timestamp: 1_700_000_000,
    totals: {
      balance_cny: 0,
      revenue_cny: 0,
      revenue_usd: 0,
      cost_cny: 0,
      profit_cny: 0,
      topup_cny: 0,
      sites: sites.length,
      online: 0,
      covered_hours: 0,
    },
    sites,
  }
}

function renderMonitor(state: BalanceMonitorState) {
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, message: '', data: state },
  })
  render(
    <QueryClientProvider
      client={
        new QueryClient({ defaultOptions: { queries: { retry: false } } })
      }
    >
      <BalanceMonitor />
    </QueryClientProvider>
  )
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

test('clicking Add upstream on an empty monitor opens the add upstream dialog', async () => {
  renderMonitor(stateWith([]))
  const [addButton] = await screen.findAllByRole('button', {
    name: 'Add upstream',
  })

  await userEvent.click(addButton)

  expect(
    await screen.findByRole('dialog', { name: 'Add upstream' })
  ).toBeVisible()
})

test('clicking Delete on an upstream card asks for confirmation naming the upstream', async () => {
  renderMonitor(stateWith([site]))

  await userEvent.click(await screen.findByRole('button', { name: 'Delete' }))

  const confirm = await screen.findByRole('alertdialog', {
    name: 'Delete upstream',
  })
  expect(confirm).toHaveTextContent('Upstream A')
})

test('editing an upstream shows the type and unit by name, not by stored value', async () => {
  renderMonitor(stateWith([site]))

  await userEvent.click(await screen.findByRole('button', { name: 'Edit' }))

  const dialog = await screen.findByRole('dialog', { name: 'Edit upstream' })
  const [kindSelect, unitSelect] = within(dialog).getAllByRole('combobox')
  expect(kindSelect).toHaveTextContent('New API')
  expect(unitSelect).toHaveTextContent('CNY')
})

test('saving a recharge price for a New API upstream sends it, and clearing it goes back to the site rate', async () => {
  renderMonitor(stateWith([{ ...site, cny_per_usd: 7 }]))
  const put = vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: true, message: '', data: site },
  })
  const price = 'Recharge price (CNY per USD)'

  await userEvent.click(await screen.findByRole('button', { name: 'Edit' }))
  const input = await screen.findByRole('spinbutton', { name: price })
  expect(input).toHaveValue(7)
  expect(input).toHaveAttribute('placeholder', '7.3')
  await userEvent.clear(input)
  await userEvent.type(input, '0.5')
  await userEvent.click(screen.getByRole('button', { name: 'Save' }))
  expect(put).toHaveBeenLastCalledWith(
    '/api/balance-monitor/sites/3',
    expect.objectContaining({ cny_per_usd: 0.5 })
  )

  await userEvent.click(await screen.findByRole('button', { name: 'Edit' }))
  await userEvent.clear(await screen.findByRole('spinbutton', { name: price }))
  await userEvent.click(screen.getByRole('button', { name: 'Save' }))
  expect(put).toHaveBeenLastCalledWith(
    '/api/balance-monitor/sites/3',
    expect.objectContaining({ cny_per_usd: 0 })
  )
})

test('a recharge price above the limit is reported and not saved', async () => {
  renderMonitor(stateWith([site]))
  const put = vi.spyOn(api, 'put')

  await userEvent.click(await screen.findByRole('button', { name: 'Edit' }))
  const input = await screen.findByRole('spinbutton', {
    name: 'Recharge price (CNY per USD)',
  })
  await userEvent.type(input, '1001')
  await userEvent.click(screen.getByRole('button', { name: 'Save' }))

  await waitFor(() => expect(input).toHaveAttribute('aria-invalid', 'true'))
  expect(put).not.toHaveBeenCalled()
})

test('a Sub2API upstream asks for the recharge price only when its balance is in USD', async () => {
  renderMonitor(stateWith([{ ...site, kind: 'sub2api' }]))
  const price = { name: 'Recharge price (CNY per USD)' }

  await userEvent.click(await screen.findByRole('button', { name: 'Edit' }))
  const dialog = await screen.findByRole('dialog', { name: 'Edit upstream' })
  expect(within(dialog).queryByRole('spinbutton', price)).toBeNull()
  const [, unitSelect] = within(dialog).getAllByRole('combobox')
  await userEvent.click(unitSelect)
  await userEvent.click(await screen.findByRole('option', { name: 'USD' }))

  expect(await within(dialog).findByRole('spinbutton', price)).toBeVisible()
})

test('getting the credential for a New API upstream signs in once and fills in the access token', async () => {
  renderMonitor(stateWith([]))
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: {
      success: true,
      message: '',
      data: { access_token: 'generated-token', user_id: 7 },
    },
  })
  const [addButton] = await screen.findAllByRole('button', {
    name: 'Add upstream',
  })
  await userEvent.click(addButton)
  const dialog = await screen.findByRole('dialog', { name: 'Add upstream' })

  await userEvent.type(
    within(dialog).getByRole('textbox', { name: /Upstream URL/ }),
    'https://upstream-a.example.com'
  )
  await userEvent.type(
    within(dialog).getByRole('textbox', { name: 'Upstream username' }),
    'ops'
  )
  const password = within(dialog).getByLabelText('Upstream password')
  await userEvent.type(password, 'secret-pass')
  await userEvent.click(
    within(dialog).getByRole('button', { name: 'Get credential' })
  )

  expect(post).toHaveBeenCalledWith('/api/balance-monitor/login', {
    base_url: 'https://upstream-a.example.com',
    kind: 'newapi',
    username: 'ops',
    password: 'secret-pass',
  })
  expect(
    await within(dialog).findByRole('textbox', { name: /Credential/ })
  ).toHaveValue('{"access_token":"generated-token","user_id":7}')
  expect(password).toHaveValue('')
})

test('a Sub2API upstream asks for an API key instead of a sign-in token', async () => {
  renderMonitor(stateWith([{ ...site, kind: 'sub2api', has_token: false }]))

  await userEvent.click(await screen.findByRole('button', { name: 'Edit' }))

  const dialog = await screen.findByRole('dialog', { name: 'Edit upstream' })
  expect(within(dialog).getByText('Paste the API key below')).toBeVisible()
  expect(
    within(dialog).queryByRole('button', { name: 'Copy script' })
  ).toBeNull()
  expect(within(dialog).queryByLabelText('Upstream password')).toBeNull()
})

test('adding a Sub2API upstream with no credential saves it for the bound channels to sample', async () => {
  renderMonitor(stateWith([]))
  const post = vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: true, message: '', data: { ...site, kind: 'sub2api' } },
  })
  const [addButton] = await screen.findAllByRole('button', {
    name: 'Add upstream',
  })
  await userEvent.click(addButton)
  const dialog = await screen.findByRole('dialog', { name: 'Add upstream' })
  await userEvent.type(
    within(dialog).getByRole('textbox', { name: /^Name/ }),
    'socode'
  )
  await userEvent.type(
    within(dialog).getByRole('textbox', { name: /Upstream URL/ }),
    'https://api.socode.cc'
  )
  const [kindSelect] = within(dialog).getAllByRole('combobox')
  await userEvent.click(kindSelect)
  await userEvent.click(await screen.findByRole('option', { name: 'Sub2API' }))

  await userEvent.click(screen.getByRole('button', { name: 'Save' }))

  expect(post).toHaveBeenCalledWith(
    '/api/balance-monitor/sites',
    expect.objectContaining({
      name: 'socode',
      kind: 'sub2api',
      access_token: undefined,
    })
  )
})

test('an upstream type without account sign-in offers the console script instead', async () => {
  renderMonitor(stateWith([{ ...site, kind: 'generic', has_token: false }]))

  await userEvent.click(await screen.findByRole('button', { name: 'Edit' }))

  const dialog = await screen.findByRole('dialog', { name: 'Edit upstream' })
  expect(
    within(dialog).getByRole('button', { name: 'Copy script' })
  ).toBeVisible()
  expect(within(dialog).queryByLabelText('Upstream password')).toBeNull()
})

test('saving the Feishu webhook in Alert settings sends it once and offers a test message', async () => {
  renderMonitor(stateWith([]))
  const put = vi.spyOn(api, 'put').mockResolvedValue({
    data: {
      success: true,
      message: '',
      data: {
        webhook_set: true,
        webhook_masked: 'https://open.feishu.cn/open-apis/bot/v2/hook/****abcd',
        secret_set: false,
      },
    },
  })

  await userEvent.click(
    await screen.findByRole('button', { name: 'Alert settings' })
  )
  const dialog = await screen.findByRole('dialog', { name: 'Alert settings' })
  const webhook = within(dialog).getByLabelText('Feishu bot webhook')
  await userEvent.type(
    webhook,
    'https://open.feishu.cn/open-apis/bot/v2/hook/abcd'
  )
  await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }))

  expect(put).toHaveBeenCalledWith('/api/balance-monitor/alert-settings', {
    webhook: 'https://open.feishu.cn/open-apis/bot/v2/hook/abcd',
    secret: '',
  })
  expect(
    await within(dialog).findByRole('button', { name: 'Send test message' })
  ).toBeVisible()
  expect(webhook).toHaveValue('')
})

test('a Sub2API card whose saved sign-in token expired but still samples says the balance comes from the bound channels', async () => {
  renderMonitor(
    stateWith([
      {
        ...site,
        kind: 'sub2api',
        credential_expires_at: 1_700_000_000,
        latest: {
          ts: Math.floor(Date.now() / 1000),
          ok: true,
          balance: 882.22,
          currency: 'CNY',
          latency_ms: 60,
        },
      },
    ])
  )

  expect(
    await screen.findByText(
      'The saved sign-in token expired. The balance is read with the API keys of the bound channels.'
    )
  ).toBeVisible()
})

test('an upstream whose latest sample failed shows the reason instead of blaming the sampling task', async () => {
  renderMonitor(
    stateWith([
      {
        ...site,
        kind: 'sub2api',
        latest: {
          ts: Math.floor(Date.now() / 1000),
          ok: false,
          balance: 0,
          currency: '',
          latency_ms: 60,
          error: '上游拒绝了这个 API Key（HTTP 403：Access denied.）',
        },
        window: { ...site.window, reason: 'latest_sample_failed' },
      },
    ])
  )

  expect(
    await screen.findByText(
      '上游拒绝了这个 API Key（HTTP 403：Access denied.）'
    )
  ).toBeVisible()
  expect(
    screen.getByText(
      'The latest sample failed; revenue resumes once sampling recovers'
    )
  ).toBeVisible()
  expect(
    screen.queryByText('The latest sample is stale, check the sampling task')
  ).toBeNull()
})

test('an upstream below its alert amount shows a Low balance badge', async () => {
  renderMonitor(stateWith([{ ...site, alert_threshold: 100, alerting: true }]))

  expect(await screen.findByText('Low balance')).toBeVisible()
})

test('the bell on an upstream card saves its own alert amount and reminder interval', async () => {
  renderMonitor(stateWith([site]))
  const put = vi.spyOn(api, 'put').mockResolvedValue({
    data: { success: true, message: '', data: site },
  })

  await userEvent.click(
    await screen.findByRole('button', { name: 'Balance alert' })
  )
  const dialog = await screen.findByRole('dialog', { name: 'Balance alert' })
  expect(
    within(dialog).getByRole('combobox', {
      name: 'Remind again while still low',
    })
  ).toHaveTextContent('Every 6 hours')
  await userEvent.type(
    within(dialog).getByLabelText('Alert when balance is below (CNY)'),
    '150.5'
  )
  await userEvent.click(within(dialog).getByRole('button', { name: 'Save' }))

  expect(put).toHaveBeenCalledWith('/api/balance-monitor/sites/3/alert', {
    alert_threshold: 150.5,
    alert_repeat_minutes: 360,
  })
})
