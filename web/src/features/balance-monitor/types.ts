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
import { z } from 'zod'

export type BalanceMonitorSiteKind = 'sub2api' | 'newapi' | 'oneapi' | 'generic'

export type BalanceMonitorUnit = 'cny' | 'usd'

export interface BalanceMonitorSnapshot {
  ts: number
  ok: boolean
  balance: number
  currency: string
  latency_ms: number
  error?: string
}

export interface BalanceMonitorChannel {
  channel_id: number
  name: string
  type: number
  status: number
  quota: number
  requests: number
  revenue_cny: number
  /** 美元客户付的部分，已折进 revenue_cny */
  revenue_usd: number
}

/** 毛利统计的时间段，起止都是秒级时间戳；不传的一端由后端补上（默认截至现在的 24 小时）。 */
export interface BalanceMonitorRangeParams {
  start_timestamp?: number
  end_timestamp?: number
}

export interface BalanceMonitorWindow {
  start: number
  end: number
  hours: number
  available: boolean
  reason?: string
  revenue_cny: number
  /** 美元客户付的部分，已折进 revenue_cny */
  revenue_usd: number
  cost_cny: number
  profit_cny: number
  topup_cny: number
  margin: number
  covered_hours: number
  full: boolean
  requests: number
  samples: number
  channels?: BalanceMonitorChannel[]
}

export interface BalanceMonitorSite {
  id: number
  name: string
  base_url: string
  kind: BalanceMonitorSiteKind
  unit: BalanceMonitorUnit
  /** 在这个上游充 1 美元余额实际付的人民币，0 表示按站内汇率算 */
  cny_per_usd: number
  remark?: string
  enabled: boolean
  user_id: number
  has_token: boolean
  has_cookie: boolean
  /** 保存的 Sub2API 登录令牌的过期时间（秒），凭据不是登录令牌时为 0 */
  credential_expires_at: number
  alert_threshold: number
  alert_repeat_minutes: number
  alerting: boolean
  channel_ids: number[]
  created_time: number
  updated_time: number
  latest?: BalanceMonitorSnapshot
  window: BalanceMonitorWindow
}

export interface BalanceMonitorTotals {
  balance_cny: number
  revenue_cny: number
  /** 美元客户付的部分，已折进 revenue_cny */
  revenue_usd: number
  cost_cny: number
  profit_cny: number
  topup_cny: number
  sites: number
  online: number
  covered_hours: number
}

export interface BalanceMonitorState {
  currency: string
  exchange_rate: number
  /** 美元收入折人民币的固定价 */
  cny_per_billed_usd: number
  quota_per_unit: number
  sample_interval: number
  updated_at: number
  start_timestamp: number
  end_timestamp: number
  totals: BalanceMonitorTotals
  sites: BalanceMonitorSite[]
}

export interface BalanceMonitorSiteDetail {
  site: BalanceMonitorSite
  history: BalanceMonitorSnapshot[]
  start_timestamp: number
  end_timestamp: number
  currency: string
  exchange_rate: number
  quota_per_unit: number
  sample_interval: number
}

export interface BalanceMonitorChannelOption {
  id: number
  name: string
  type: number
  status: number
  group: string
}

export interface BalanceMonitorSitePayload {
  name: string
  base_url: string
  kind: BalanceMonitorSiteKind
  unit: BalanceMonitorUnit
  /** 不传时保留已保存的充值价 */
  cny_per_usd?: number
  access_token?: string
  cookie?: string
  user_id?: number
  channel_ids: number[]
  enabled: boolean
  remark?: string
  clear_credentials?: boolean
}

export interface BalanceMonitorSiteAlertPayload {
  alert_threshold: number
  alert_repeat_minutes: number
}

export interface BalanceMonitorAlertSettings {
  webhook_set: boolean
  webhook_masked: string
  secret_set: boolean
}

export interface BalanceMonitorAlertSettingsPayload {
  webhook?: string
  secret?: string
  clear?: boolean
}

export interface BalanceMonitorRefreshResult {
  site_id?: number
  snapshot?: BalanceMonitorSnapshot
  total?: number
  succeeded?: number
  failed?: number
  cleaned?: number
}

export const balanceMonitorSiteFormSchema = z.object({
  name: z
    .string()
    .trim()
    .min(1, 'Please enter a name')
    .max(64, 'Name must be at most 64 characters'),
  base_url: z
    .string()
    .trim()
    .min(1, 'Please enter the upstream URL')
    .refine((value) => {
      try {
        const url = new URL(value)
        return url.protocol === 'http:' || url.protocol === 'https:'
      } catch {
        return false
      }
    }, 'Please enter a valid http(s) URL'),
  kind: z.enum(['sub2api', 'newapi', 'oneapi', 'generic']),
  unit: z.enum(['cny', 'usd']),
  cny_per_usd: z.string().refine((value) => {
    const price = Number(value)
    return Number.isFinite(price) && price >= 0 && price <= 1000
  }, 'Enter a price between 0 and 1000'),
  credential: z.string(),
  user_id: z.number().int().min(0),
  remark: z.string().max(255),
  enabled: z.boolean(),
})

export type BalanceMonitorSiteFormValues = z.infer<
  typeof balanceMonitorSiteFormSchema
>

export type BalanceMonitorLoginPayload = {
  base_url: string
  kind: BalanceMonitorSiteKind
  username: string
  password: string
}

export type BalanceMonitorLoginResult = {
  access_token: string
  user_id: number
}
