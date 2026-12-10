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
import { createFileRoute, redirect } from '@tanstack/react-router'
import z from 'zod'

import { AuthenticatedLayout } from '@/components/layout'
import { ChannelQuality } from '@/features/channel-quality'
import { ClaudeCheck } from '@/features/channel-quality/claude-check'
import { bootstrapAuthentication } from '@/lib/auth-session'
import { getModuleAccessForGuard } from '@/lib/nav-modules'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

const channelQualitySearchSchema = z.object({
  channel: z.number().optional().catch(undefined),
})

type Auth = ReturnType<typeof useAuthStore.getState>['auth']

/** Whether the visitor is a signed-in admin, who tests saved channels here. */
function testsChannels(auth: Auth): boolean {
  return !!auth.user && !!auth.accessToken && auth.user.role >= ROLE.ADMIN
}

/**
 * Admins test their channels here. Everyone else, signed in or not, gets the
 * public test of an address of their own, when an admin has opened it.
 */
export const Route = createFileRoute('/channel-quality/')({
  beforeLoad: async ({ context, location }) => {
    // A visitor without a session is not sent to refresh one.
    await bootstrapAuthentication()
    if (testsChannels(useAuthStore.getState().auth)) {
      return
    }
    const signedIn = !!useAuthStore.getState().auth.user
    const access = await getModuleAccessForGuard(
      context.queryClient,
      'claudeCheck'
    )
    if (!access.enabled && signedIn) {
      throw redirect({ to: '/403' })
    }
    if (!access.enabled || (access.requireAuth && !signedIn)) {
      throw redirect({ to: '/sign-in', search: { redirect: location.href } })
    }
  },
  validateSearch: channelQualitySearchSchema,
  component: ChannelQualityPage,
})

function ChannelQualityPage() {
  const admin = useAuthStore((state) => testsChannels(state.auth))
  if (!admin) {
    return <ClaudeCheck />
  }
  return (
    <AuthenticatedLayout>
      <ChannelQuality />
    </AuthenticatedLayout>
  )
}
