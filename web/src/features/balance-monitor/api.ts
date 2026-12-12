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
import { api } from '@/lib/api'
import { requireServerSuccess } from '@/lib/server-error-message'

import type {
  BalanceMonitorAlertSettings,
  BalanceMonitorAlertSettingsPayload,
  BalanceMonitorChannelOption,
  BalanceMonitorLoginPayload,
  BalanceMonitorLoginResult,
  BalanceMonitorRangeParams,
  BalanceMonitorRefreshResult,
  BalanceMonitorSite,
  BalanceMonitorSiteAlertPayload,
  BalanceMonitorSiteDetail,
  BalanceMonitorSitePayload,
  BalanceMonitorState,
} from './types'

type ServerResponse<T> = {
  success: boolean
  message: string
  data: T
}

export async function getBalanceMonitorState(
  range: BalanceMonitorRangeParams
): Promise<BalanceMonitorState> {
  const res = await api.get<ServerResponse<BalanceMonitorState>>(
    '/api/balance-monitor/',
    { params: range }
  )
  return requireServerSuccess(res.data).data
}

export async function getBalanceMonitorSiteDetail(
  id: number,
  range: BalanceMonitorRangeParams
): Promise<BalanceMonitorSiteDetail> {
  const res = await api.get<ServerResponse<BalanceMonitorSiteDetail>>(
    `/api/balance-monitor/sites/${id}`,
    { params: range }
  )
  return requireServerSuccess(res.data).data
}

export async function listBalanceMonitorChannels(): Promise<
  BalanceMonitorChannelOption[]
> {
  const res = await api.get<ServerResponse<BalanceMonitorChannelOption[]>>(
    '/api/balance-monitor/channels'
  )
  return requireServerSuccess(res.data).data ?? []
}

export async function createBalanceMonitorSite(
  payload: BalanceMonitorSitePayload
): Promise<BalanceMonitorSite> {
  const res = await api.post<ServerResponse<BalanceMonitorSite>>(
    '/api/balance-monitor/sites',
    payload
  )
  return requireServerSuccess(res.data).data
}

export async function updateBalanceMonitorSite(
  id: number,
  payload: BalanceMonitorSitePayload
): Promise<BalanceMonitorSite> {
  const res = await api.put<ServerResponse<BalanceMonitorSite>>(
    `/api/balance-monitor/sites/${id}`,
    payload
  )
  return requireServerSuccess(res.data).data
}

export async function updateBalanceMonitorSiteAlert(
  id: number,
  payload: BalanceMonitorSiteAlertPayload
): Promise<BalanceMonitorSite> {
  const res = await api.put<ServerResponse<BalanceMonitorSite>>(
    `/api/balance-monitor/sites/${id}/alert`,
    payload
  )
  return requireServerSuccess(res.data).data
}

export async function getBalanceMonitorAlertSettings(): Promise<BalanceMonitorAlertSettings> {
  const res = await api.get<ServerResponse<BalanceMonitorAlertSettings>>(
    '/api/balance-monitor/alert-settings'
  )
  return requireServerSuccess(res.data).data
}

export async function updateBalanceMonitorAlertSettings(
  payload: BalanceMonitorAlertSettingsPayload
): Promise<BalanceMonitorAlertSettings> {
  const res = await api.put<ServerResponse<BalanceMonitorAlertSettings>>(
    '/api/balance-monitor/alert-settings',
    payload
  )
  return requireServerSuccess(res.data).data
}

export async function testBalanceMonitorAlert(): Promise<void> {
  const res = await api.post<ServerResponse<null>>(
    '/api/balance-monitor/alert-test'
  )
  requireServerSuccess(res.data)
}

export async function loginBalanceMonitorSite(
  payload: BalanceMonitorLoginPayload
): Promise<BalanceMonitorLoginResult> {
  const res = await api.post<ServerResponse<BalanceMonitorLoginResult>>(
    '/api/balance-monitor/login',
    payload
  )
  return requireServerSuccess(res.data).data
}

export async function deleteBalanceMonitorSite(id: number): Promise<void> {
  const res = await api.delete<ServerResponse<{ id: number }>>(
    `/api/balance-monitor/sites/${id}`
  )
  requireServerSuccess(res.data)
}

export async function refreshBalanceMonitor(
  siteId?: number
): Promise<BalanceMonitorRefreshResult> {
  const res = await api.post<ServerResponse<BalanceMonitorRefreshResult>>(
    '/api/balance-monitor/refresh',
    siteId ? { site_id: siteId } : {}
  )
  return requireServerSuccess(res.data).data
}
