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
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { api } from '@/lib/api'
import { STATUS_QUERY_KEY } from '@/lib/status-query'
import { useAuthStore } from '@/stores/auth-store'

import { UsdPricingNotice } from '../components/UsdPricingNotice'

let client: QueryClient
afterEach(() => {
  cleanup()
  client.clear()
  vi.restoreAllMocks()
  useAuthStore.getState().auth.reset()
})

async function renderNotice() {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(STATUS_QUERY_KEY, { usd_billing_enabled: true })
  const router = createRouter({
    routeTree: createRootRoute({
      component: () => (
        <>
          <h1>Pricing</h1>
          <UsdPricingNotice />
        </>
      ),
    }),
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  await router.load()
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  await screen.findByRole('heading', { name: 'Pricing' })
}

it('a public pricing visitor never triggers a private account query', async () => {
  const get = vi
    .spyOn(api, 'get')
    .mockResolvedValue({ data: { success: true, data: {} } })
  await renderNotice()
  expect(get).not.toHaveBeenCalledWith('/api/user/self', expect.anything())
  expect(screen.queryByRole('alert')).toBeNull()
})

it.each([true, false])(
  'indicates when standard prices are inapplicable (enrolled=%s)',
  async (enrolled) => {
    useAuthStore
      .getState()
      .auth.setUser({ id: 2, username: 'pricing-user', role: 1 })
    vi.spyOn(api, 'get').mockResolvedValue({
      data: { success: true, data: { id: 2, usd_billing: enrolled } },
    })
    await renderNotice()
    await waitFor(() => expect(client.isFetching()).toBe(0))
    if (enrolled) {
      expect(await screen.findByRole('alert')).toHaveTextContent('do not apply')
      expect(screen.getByRole('link', { name: 'USD wallet' })).toHaveAttribute(
        'href',
        '/wallet'
      )
    } else {
      expect(screen.queryByRole('alert')).toBeNull()
    }
  }
)
