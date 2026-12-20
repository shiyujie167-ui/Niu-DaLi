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
import { useQuery } from '@tanstack/react-query'

import type { UserWalletData } from '@/features/wallet/types'
import { api, getSelf } from '@/lib/api'
import {
  createServerError,
  requireServerSuccess,
} from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import type { Credit } from './lib/forms'

export type UsdOwner = UserWalletData & {
  usd_billing?: boolean
  usd_balance?: string
}

export function useWalletOwner(enabled: boolean) {
  const id = useAuthStore((s) => s.auth.user?.id)
  return useQuery({
    queryKey: ['wallet', 'owner', id],
    queryFn: async (): Promise<UsdOwner> => {
      const result = requireServerSuccess(await getSelf())
      if (!result?.success || !result.data || result.data.id !== id) {
        throw createServerError(result)
      }
      return result.data
    },
    enabled,
    gcTime: 0,
    refetchOnWindowFocus: false,
  })
}

// USD amounts come as exact decimal strings. The generic currency helpers
// apply site-specific conversion/rounding, neither of which is valid here.
export type UsdEntry = {
  id: number
  kind: 'credit' | 'reserve' | 'settle' | 'refund'
  reference: string
  model: string
  group: string
  rate_bps: number
  amount: string
  list_usd?: string
  delta: string
  balance: string
  created_at: number
  price_version: string
}

export type UsdAccount = {
  enabled: boolean
  version: number
  balance: string
  held?: string
  rates: Record<string, number>
  groups: string[]
  price_version: string
  models: string[]
  entries: UsdEntry[]
  has_more: boolean
}

export type UsdUpdate =
  | { version: number; rates: Record<string, number> }
  | Credit

export async function loadAccount(
  target: number | 'self',
  offset: number
): Promise<UsdAccount> {
  const response = await api.get(`/api/user/${target}/usd`, {
    params: { offset, limit: 30 },
    disableDuplicate: true,
  })
  const result = requireServerSuccess(response.data)
  if (result?.success !== true || !result.data) throw createServerError(result)
  const account: UsdAccount = result.data
  return {
    ...account,
    groups: account.groups ?? [],
    rates: account.rates ?? {},
    entries: account.entries ?? [],
  }
}

export async function updateAccount(
  id: number,
  update: UsdUpdate
): Promise<void> {
  const url = `/api/user/${id}/usd`
  const response =
    'receipt' in update
      ? await api.post(`${url}/credit`, update, { skipAuthRefresh: true })
      : await api.put(url, update, { skipAuthRefresh: true })
  if (response.data?.success !== true) throw createServerError(response.data)
}
