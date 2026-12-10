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
import { QueryClient } from '@tanstack/react-query'
import { render, screen } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest'

import { ROLE } from '@/lib/roles'
import { STATUS_QUERY_KEY } from '@/lib/status-query'
import { Route } from '@/routes/channel-quality'
import { Route as ClaudeCheckRoute } from '@/routes/claude-check'
import { useAuthStore, type AuthBundle } from '@/stores/auth-store'

vi.mock('@/features/channel-quality/claude-check', () => ({
  ClaudeCheck: () => <p>public test</p>,
}))
vi.mock('@/features/channel-quality', () => ({
  ChannelQuality: () => <p>channel console</p>,
}))
vi.mock('@/components/layout', () => ({
  AuthenticatedLayout: (props: { children: ReactNode }) => (
    <div aria-label='console layout'>{props.children}</div>
  ),
}))

const now = Math.floor(Date.now() / 1000)

function signIn(role: number) {
  const bundle: AuthBundle = {
    access_token: 'access',
    token_type: 'Bearer',
    access_expires_at: now + 3600,
    user: { id: 1, username: 'someone', role } as AuthBundle['user'],
    session: {
      sid: 'sid',
      current: true,
      login_method: 'password',
      ip: '',
      user_agent: '',
      created_at: now,
      last_active_at: now,
      expires_at: now + 3600,
    },
  }
  useAuthStore.getState().auth.setBundle(bundle)
}

/** Runs the guard of /channel-quality with the public test set as given. */
function openPage(claudeCheck: { enabled: boolean; requireAuth: boolean }) {
  const queryClient = new QueryClient()
  queryClient.setQueryData(STATUS_QUERY_KEY, {
    HeaderNavModules: JSON.stringify({ claudeCheck }),
  })
  const beforeLoad = Route.options.beforeLoad as unknown as (match: {
    context: { queryClient: QueryClient }
    location: { href: string }
  }) => Promise<void>
  return beforeLoad({
    context: { queryClient },
    location: { href: '/channel-quality' },
  })
}

beforeEach(() => {
  useAuthStore.getState().auth.reset('complete')
})

afterEach(() => {
  useAuthStore.getState().auth.reset('complete')
})

describe('who may open /channel-quality', () => {
  test('a visitor who is not signed in opens the public test without signing in', async () => {
    await expect(
      openPage({ enabled: true, requireAuth: false })
    ).resolves.toBeUndefined()
  })

  test('a visitor is sent to sign in while the public test is closed', async () => {
    await expect(
      openPage({ enabled: false, requireAuth: false })
    ).rejects.toMatchObject({
      options: { to: '/sign-in', search: { redirect: '/channel-quality' } },
    })
  })

  test('a visitor is sent to sign in when the public test asks for it', async () => {
    await expect(
      openPage({ enabled: true, requireAuth: true })
    ).rejects.toMatchObject({ options: { to: '/sign-in' } })
  })

  test('a signed-in user who is not an admin is turned away while the public test is closed', async () => {
    signIn(ROLE.USER)
    await expect(
      openPage({ enabled: false, requireAuth: false })
    ).rejects.toMatchObject({ options: { to: '/403' } })
  })

  test('an admin opens the page while the public test is closed', async () => {
    signIn(ROLE.ADMIN)
    await expect(
      openPage({ enabled: false, requireAuth: false })
    ).resolves.toBeUndefined()
  })

  test('a link to the old address leads to /channel-quality', () => {
    const beforeLoad = ClaudeCheckRoute.options
      .beforeLoad as unknown as () => void
    expect(() => beforeLoad()).toThrow(
      expect.objectContaining({
        options: expect.objectContaining({ to: '/channel-quality' }),
      })
    )
  })
})

describe('what /channel-quality shows', () => {
  const Page = Route.options.component as () => ReactNode

  test('a visitor sees the public test, outside the console', () => {
    render(<Page />)
    expect(screen.getByText('public test')).toBeInTheDocument()
    expect(screen.queryByLabelText('console layout')).not.toBeInTheDocument()
  })

  test('a signed-in user who is not an admin sees the public test', () => {
    signIn(ROLE.USER)
    render(<Page />)
    expect(screen.getByText('public test')).toBeInTheDocument()
  })

  test('an admin sees the channel test inside the console', () => {
    signIn(ROLE.ADMIN)
    render(<Page />)
    expect(screen.getByLabelText('console layout')).toHaveTextContent(
      'channel console'
    )
  })
})
