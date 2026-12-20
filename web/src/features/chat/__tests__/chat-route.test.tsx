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
// @vitest-environment-options {"url":"https://gateway.example.test/"}
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { STATUS_QUERY_KEY, STATUS_STORAGE_KEY } from '@/lib/status-query'
import { Route } from '@/routes/_authenticated/chat/$chatId'
import { useAuthStore } from '@/stores/auth-store'

let client: QueryClient

beforeEach(() => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  useAuthStore.getState().auth.setUser({ id: 11, username: 'fixture', role: 1 })
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  vi.spyOn(window, 'open').mockReturnValue(null)
  vi.spyOn(api, 'get').mockResolvedValue({
    data: { success: true, data: { items: [{ id: 3, status: 1 }] } },
  })
  vi.spyOn(api, 'post').mockResolvedValue({
    data: { success: true, data: { key: 'fixture-only' } },
  })
})

afterEach(() => {
  cleanup()
  client.clear()
  localStorage.removeItem(STATUS_STORAGE_KEY)
  useAuthStore.getState().auth.reset()
  vi.restoreAllMocks()
})

function renderPreset(url?: string) {
  client.setQueryData(STATUS_QUERY_KEY, {
    chats: url ? [{ Example: url }] : undefined,
    server_address: 'https://gateway.example.test',
  })
  const root = createRootRoute()
  const page = createRoute({
    getParentRoute: () => root,
    path: '/chat/$chatId',
    component: Route.options.component,
  })
  const router = createRouter({
    routeTree: root.addChildren([page]),
    history: createMemoryHistory({ initialEntries: ['/chat/0'] }),
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
}

it('isolates a cross-origin chat without fetching an unnecessary key', async () => {
  renderPreset('https://chat.example.test/app')
  const frame = await screen.findByTitle('Chat preset: Example')
  expect(frame).toHaveAttribute('src', 'https://chat.example.test/app')
  expect(frame).toHaveAttribute('allow', 'camera; microphone')
  expect(frame).toHaveAttribute('referrerpolicy', 'no-referrer')
  const permissions = frame.getAttribute('sandbox')?.split(' ')
  expect(permissions).toEqual(
    expect.arrayContaining(['allow-scripts', 'allow-forms'])
  )
  expect(permissions).not.toContain('allow-same-origin')
  expect(permissions).not.toContain('allow-top-navigation')
  expect(permissions).not.toContain('allow-popups-to-escape-sandbox')
  expect(api.get).not.toHaveBeenCalled()
  expect(api.post).not.toHaveBeenCalled()
})

it('keeps the key in the approved embed and opens only its origin on user action', async () => {
  const user = userEvent.setup()
  renderPreset('https://chat.example.test/import?server={address}&key={key}')
  const open = await screen.findByRole('button', { name: 'Open in new tab' })
  expect(screen.getByTitle('Chat preset: Example')).toHaveAttribute(
    'src',
    'https://chat.example.test/import?server=https%3A%2F%2Fgateway.example.test&key=sk-fixture-only'
  )
  expect(window.open).not.toHaveBeenCalled()
  await user.click(open)
  expect(window.open).toHaveBeenCalledWith(
    'https://chat.example.test/',
    '_blank',
    'noopener,noreferrer'
  )
})

it.each([
  'http://chat.example.test/?key={key}',
  'https://gateway.example.test:443/?key={key}',
  'https://trusted.example.test@chat.example.test/?key={key}',
  'https://{key}.example.test/',
  'https://[broken/?key={key}',
])('rejects an unsafe preset before fetching a key: %s', async (url) => {
  renderPreset(url)
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Unable to open chat'
  )
  expect(screen.queryByTitle('Chat preset: Example')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Open in new tab' })).toBeNull()
  expect(api.get).not.toHaveBeenCalled()
  expect(api.post).not.toHaveBeenCalled()
})

it('does not open or embed a preset if its required key is unavailable', async () => {
  vi.mocked(api.get).mockResolvedValueOnce({
    data: { success: true, data: { items: [] } },
  })
  renderPreset('https://chat.example.test/?key={key}')
  expect(await screen.findByRole('alert')).toHaveTextContent(
    'Unable to open chat'
  )
  expect(screen.queryByTitle('Chat preset: Example')).toBeNull()
  expect(window.open).not.toHaveBeenCalled()
  expect(api.post).not.toHaveBeenCalled()
})

it('ignores a locally stored key destination absent from the server configuration', async () => {
  localStorage.setItem(
    STATUS_STORAGE_KEY,
    JSON.stringify({
      chats: [{ Example: 'https://old.example.test/?key={key}' }],
    })
  )
  renderPreset()
  expect(await screen.findByText('Chat preset not found')).toBeVisible()
  expect(api.get).not.toHaveBeenCalled()
  expect(api.post).not.toHaveBeenCalled()
})

it('keeps native clients on the existing sidebar shortcut path', async () => {
  renderPreset('example-client://import?key={key}')
  expect(await screen.findByText('Use sidebar shortcut')).toBeVisible()
  expect(api.get).not.toHaveBeenCalled()
  expect(api.post).not.toHaveBeenCalled()
})

it('never forwards preset paths, query strings or fragments to a top-level page', async () => {
  const user = userEvent.setup()
  renderPreset(
    'https://chat.example.test/private/import?settings=fixture#state'
  )
  await user.click(
    await screen.findByRole('button', { name: 'Open in new tab' })
  )
  expect(window.open).toHaveBeenCalledWith(
    'https://chat.example.test/',
    '_blank',
    'noopener,noreferrer'
  )
  expect(api.get).not.toHaveBeenCalled()
  expect(api.post).not.toHaveBeenCalled()
})
