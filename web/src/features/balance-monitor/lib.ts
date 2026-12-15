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
import { getStartOfDay } from '@/lib/time'

import type {
  BalanceMonitorRangeParams,
  BalanceMonitorSiteKind,
  BalanceMonitorUnit,
} from './types'

export const balanceMonitorQueryKeys = {
  state: ['balance-monitor', 'state'] as const,
  stateInRange: (range: BalanceMonitorRangeParams) =>
    [
      'balance-monitor',
      'state',
      range.start_timestamp ?? null,
      range.end_timestamp ?? null,
    ] as const,
  channels: ['balance-monitor', 'channels'] as const,
  alertSettings: ['balance-monitor', 'alert-settings'] as const,
  detail: (id: number, range: BalanceMonitorRangeParams) =>
    [
      'balance-monitor',
      'sites',
      id,
      range.start_timestamp ?? null,
      range.end_timestamp ?? null,
    ] as const,
}

/**
 * 选中的时间段换成接口参数，null 是默认的今天 0 点到现在。结束时间不传，由后端取当前
 * 时间，页面一直开着也会跟着走，过了 0 点换到新的一天。
 */
export function balanceMonitorRangeParams(
  range: { start?: Date; end?: Date } | null
): BalanceMonitorRangeParams {
  const start = range ? range.start : getStartOfDay()
  return {
    start_timestamp: start ? Math.floor(start.getTime() / 1000) : undefined,
    end_timestamp: range?.end
      ? Math.floor(range.end.getTime() / 1000)
      : undefined,
  }
}

export const BALANCE_MONITOR_SITE_KINDS: {
  value: BalanceMonitorSiteKind
  label: string
}[] = [
  { value: 'sub2api', label: 'Sub2API' },
  { value: 'newapi', label: 'New API' },
  { value: 'oneapi', label: 'One API' },
  { value: 'generic', label: 'Generic' },
]

export const BALANCE_MONITOR_UNITS: {
  value: BalanceMonitorUnit
  label: string
}[] = [
  { value: 'cny', label: 'CNY' },
  { value: 'usd', label: 'USD' },
]

/**
 * 在上游站点的浏览器控制台里运行的取凭据脚本，供不支持账号密码一键获取的
 * 上游类型使用。兼容 new-api 系把 token 存在
 * `token` / `access_token` 等键、把用户信息存成 JSON 的情况，并同时
 * 复制 cookie（用于 new-api 的 refresh 流程）。
 */
export const BALANCE_MONITOR_CREDENTIAL_SCRIPT = `(() => {
  try {
    const out = { access_token: '', cookie: document.cookie, user_id: 0 };
    const tokenKeys = ['access_token', 'token', 'auth_token', 'jwt'];
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i);
      if (!key) continue;
      const raw = localStorage.getItem(key) || '';
      let value = raw;
      try { value = JSON.parse(raw); } catch (err) { /* plain string */ }
      if (value && typeof value === 'object') {
        for (const k of tokenKeys) {
          if (!out.access_token && typeof value[k] === 'string') out.access_token = value[k];
        }
        if (!out.user_id && (value.id || value.user_id)) out.user_id = value.id || value.user_id;
      } else if (!out.access_token && typeof value === 'string' &&
        tokenKeys.some((k) => key.toLowerCase().includes(k)) &&
        value.length >= 16) {
        out.access_token = value;
      }
    }
    const text = JSON.stringify(out);
    const done = () => alert('已复制凭据，回到「余额监控」页面粘贴即可。');
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(text).then(done, () => prompt('复制下面的内容', text));
    } else {
      prompt('复制下面的内容', text);
    }
  } catch (err) {
    alert('获取凭据失败：' + err);
  }
})()`

export function formatPercent(value: number | null | undefined): string {
  if (value == null || Number.isNaN(value)) return '-'
  return `${(value * 100).toFixed(1)}%`
}

/** 说明时间段里有多少小时有可用采样，hours 是时间段的总长度。 */
export function formatCoveredHours(
  covered: number,
  hours: number,
  t: (key: string, options?: Record<string, unknown>) => string
): string {
  const total = Number(hours.toFixed(1))
  if (covered >= hours * 0.95) {
    return t('{{hours}}h covered', { hours: total })
  }
  return t('{{covered}}h of {{hours}}h covered', {
    covered: covered.toFixed(1),
    hours: total,
  })
}

export function balanceMonitorKindLabel(kind: BalanceMonitorSiteKind): string {
  switch (kind) {
    case 'sub2api':
      return 'Sub2API'
    case 'newapi':
      return 'New API'
    case 'oneapi':
      return 'One API'
    default:
      return 'Generic'
  }
}

/** 后端窗口不可用的原因标识映射为可翻译文案。 */
export function balanceMonitorWindowReason(
  reason: string | undefined,
  t: (key: string) => string
): string {
  switch (reason) {
    case 'no_channels':
      return t('Bind site channels to calculate revenue')
    case 'not_enough_samples':
      return t('Not enough samples yet')
    case 'stale_sample':
      return t('The latest sample is stale, check the sampling task')
    case 'latest_sample_failed':
      return t(
        'The latest sample failed; revenue resumes once sampling recovers'
      )
    case 'insufficient_coverage':
      return t('Less than 30 minutes of usable samples')
    case 'load_failed':
      return t('Failed to load usage data')
    default:
      return t('Waiting for samples')
  }
}
