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
export type CheckStatus = 'pass' | 'warn' | 'fail' | 'unknown' | 'skip'

/** A check's result, or where it is before it has one. */
export type CheckState = CheckStatus | 'pending' | 'running'

export type DomainId =
  | 'protocol'
  | 'authenticity'
  | 'signature'
  | 'billing'
  | 'tooling'
  | 'intelligence'

export type CheckId =
  | 'connect'
  | 'stream'
  | 'models'
  | 'injection'
  | 'shell'
  | 'origin'
  | 'sig_fresh'
  | 'sig_verify'
  | 'sig_binding'
  | 'tokenizer'
  | 'cache'
  | 'usage'
  | 'tools'
  | 'system'
  | 'params'
  | 'iq'
  | 'context'
  | 'perf'

export type Level =
  | 'genuine'
  | 'doubtful'
  | 'risky'
  | 'insufficient'
  | 'unreachable'

/** Text written by the backend: an English locale key and its values. */
export interface BackendMessage {
  key: string
  params?: Record<string, unknown>
}

export interface Exchange {
  label: string
  request: unknown
  status: number
  headers?: Record<string, string>
  events?: string[]
  response?: unknown
  error?: string
  ttft_ms?: number
  latency_ms: number
}

export interface QualityCheck {
  id: CheckId
  domain: DomainId
  weight: number
  status: CheckStatus
  summary?: BackendMessage
  metrics?: Record<string, unknown>
  evidence?: Exchange[]
}

export interface IQItem {
  name: string
  expected: string
  stated: string
  correct: boolean
  answered: boolean
}

export interface ModelResult {
  model: string
  available: boolean
  returned?: string
  latency_ms: number
  error?: string
}

export interface QualityReport {
  model: string
  full: boolean
  started_at: number
  finished_at: number
  level: Level
  score: number
  coverage: number
  deductions: { id: CheckId; points: number }[]
  verdicts: {
    injection: CheckStatus
    signature: CheckStatus
    authenticity: CheckStatus
    intelligence: CheckStatus
  }
  stats: {
    requests: number
    failed: number
    throttled: number
    input_tokens: number
    output_tokens: number
    avg_ttft_ms: number
    p95_latency_ms: number
    tokens_per_second: number
  }
  models?: ModelResult[]
}

export type QualityEvent =
  | { type: 'start' }
  | { type: 'running'; id: CheckId }
  | { type: 'check'; check: QualityCheck }
  | { type: 'done'; report: QualityReport }

export type QualityTarget = { name: string; model: string; full: boolean } & (
  | { kind: 'channel'; channelId: number }
  | { kind: 'custom'; baseUrl: string; key: string }
)

export type QualityPhase = 'idle' | 'running' | 'done' | 'stopped'

export interface QualityState {
  phase: QualityPhase
  /** What is tested. Never holds the key. */
  subject: { name: string; model: string; channelId?: number } | null
  running: CheckId[]
  checks: Partial<Record<CheckId, QualityCheck>>
  report: QualityReport | null
}
