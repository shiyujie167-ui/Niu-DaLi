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
import { render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, expect, test, vi } from 'vitest'

import { handleServerError } from '@/lib/handle-server-error'
import { useAuthStore } from '@/stores/auth-store'

import { ClaudeCheck } from '../claude-check'
import { DEFAULT_OPTIONS } from '../lib/presets'

vi.mock('@/components/layout', () => ({
  PublicLayout: (props: { children: ReactNode }) => props.children,
}))
vi.mock('@/lib/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/api')>()),
  getFreshAuthHeaders: async () => ({ Authorization: 'Bearer session' }),
}))
vi.mock('@/lib/handle-server-error', () => ({ handleServerError: vi.fn() }))

const originalAuth = useAuthStore.getState().auth
const fetchMock = vi.fn<typeof fetch>()

async function startTest() {
  const user = userEvent.setup()
  render(<ClaudeCheck />)
  expect(screen.getByRole('button', { name: 'Start test' })).toBeDisabled()
  await user.type(screen.getByLabelText('API Key'), 'sk-visitor')
  await user.click(screen.getByRole('button', { name: 'Start test' }))
  await waitFor(() => expect(fetchMock).toHaveBeenCalled())
}

beforeEach(() => {
  localStorage.clear()
  vi.stubGlobal('fetch', fetchMock)
  useAuthStore.setState({ auth: { ...originalAuth, user: null } })
  fetchMock.mockResolvedValue(new Response(null, { status: 429 }))
})

afterEach(() => {
  useAuthStore.setState({ auth: originalAuth })
  fetchMock.mockReset()
  vi.mocked(handleServerError).mockReset()
  vi.unstubAllGlobals()
})

test('a visitor only needs a key to test the site the page belongs to', async () => {
  await startTest()

  const [url, init] = fetchMock.mock.calls[0]
  expect(url).toBe('/api/claude-check')
  expect(JSON.parse(String(init?.body))).toEqual({
    base_url: window.location.origin,
    key: 'sk-visitor',
    models: [],
    options: DEFAULT_OPTIONS,
  })
  expect(new Headers(init?.headers).has('Authorization')).toBe(false)
})

test('a signed-in user tests as themselves, for sites that ask for a login', async () => {
  useAuthStore.setState({
    auth: { ...originalAuth, user: { id: 2, username: 'customer', role: 1 } },
  })
  await startTest()

  const headers = new Headers(fetchMock.mock.calls[0][1]?.headers)
  expect(headers.get('Authorization')).toBe('Bearer session')
})

test('a visitor who starts too many tests is told to wait', async () => {
  await startTest()

  await waitFor(() => expect(handleServerError).toHaveBeenCalled())
  expect(vi.mocked(handleServerError).mock.calls[0][0]).toMatchObject({
    message: 'You started many tests. Try again later',
  })
  expect(screen.getByRole('button', { name: 'Start test' })).toBeEnabled()
})

test('the page shows nothing that belongs to the admins of the site', () => {
  localStorage.setItem(
    'channel-quality-recent',
    JSON.stringify([
      {
        at: 1,
        name: '#7 Secret supplier',
        model: 'claude-opus-5-5',
        level: 'genuine',
        score: 100,
      },
    ])
  )
  render(<ClaudeCheck />)

  expect(screen.queryByText('#7 Secret supplier')).not.toBeInTheDocument()
  expect(
    screen.queryByRole('tab', { name: 'Saved channel' })
  ).not.toBeInTheDocument()
  expect(
    screen.queryByRole('button', { name: 'Advanced settings and single tests' })
  ).not.toBeInTheDocument()
})
