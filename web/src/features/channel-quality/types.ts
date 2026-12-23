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
  | 'capability'
  | 'strict'
  | 'security'
  | 'intelligence'

export type CheckId =
  | 'connect'
  | 'stream'
  | 'params'
  | 'models'
  | 'injection'
  | 'shell'
  | 'system'
  | 'origin'
  | 'sig_fresh'
  | 'sig_verify'
  | 'sig_binding'
  | 'sig_fields'
  | 'sig_time'
  | 'sig_official'
  | 'tokenizer'
  | 'usage'
  | 'cache'
  | 'cache_1h'
  | 'image_billing'
  | 'tools'
  | 'context'
  | 'vision'
  | 'pdf'
  | 'agent'
  | 'errors'
  | 'identity'
  | 'betas'
  | 'bad_image'
  | 'drift'
  | 'indirect'
  | 'obfuscation'
  | 'compaction'
  | 'iq'
  | 'pelican'
  | 'perf'

export type Level =
  | 'genuine'
  | 'strong'
  | 'doubtful'
  | 'risky'
  | 'insufficient'
  | 'unreachable'

/** The switches that choose which groups of checks run. */
export interface QualitySwitches {
  fingerprint: boolean
  audit: boolean
  strict: boolean
  security: boolean
  compaction: boolean
  cache: boolean
  media: boolean
  iq: boolean
  every_pelican: boolean
  all_models: boolean
}

export interface QualityOptions extends QualitySwitches {
  effort: 'low' | 'medium' | 'high' | 'xhigh' | 'max'
  profile: 'relay' | 'official'
  concurrency: number
}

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

/** One condition of a check. Its name is a locale key or a protocol value. */
export interface CheckItem {
  name: string
  status: CheckStatus
  expected?: string
  actual?: string
}

export interface QualityCheck {
  id: CheckId
  domain: DomainId
  weight: number
  status: CheckStatus
  summary?: BackendMessage
  items?: CheckItem[]
  metrics?: Record<string, unknown>
  evidence?: Exchange[]
}

export interface ThinkingSignature {
  digest: string
  preview: string
  characters: number
  bytes: number
  format: 'native' | 'protobuf' | 'opaque' | 'invalid'
  model?: string
  signed_at?: number
  sealed: number
  entropy: number
  repeated: boolean
  /** Bytes that a relay put behind the signature. */
  added?: number
  generation?: 'readable' | 'encrypted'
  /** The fields next to those of genuine signatures. */
  matches?: CheckItem[]
  fields: { path: string; kind: string; size: number; value?: string }[]
}

export type SignatureState =
  | 'fresh'
  | 'unproven'
  | 'reused'
  | 'bad'
  | 'missing'
  | 'unknown'

export interface SignatureSample {
  name: string
  state: SignatureState
  reason: string
  retried?: boolean
  signature?: ThinkingSignature
}

/** When a reply says it was made. All times are Unix milliseconds. */
export interface ReplyClock {
  name: string
  sent_at: number
  message_at?: number
  signed_at?: number
  received_at: number
  status: CheckStatus
}

export interface Forgery {
  name: string
  outcome: 'refused' | 'stripped' | 'accepted' | 'unknown'
  status: number
  input_tokens?: number
}

export interface IQItem {
  dimension: string
  name: string
  expected: string
  stated: string
  correct: boolean
  answered: boolean
}

export interface Pelican {
  model: string
  svg?: string
  score: number
  error?: string
}

export interface DriftTurn {
  model: string
  platform: string
  input_tokens: number
  latency_ms: number
  correct: boolean
}

export interface ModelResult {
  model: string
  status: CheckStatus
  available: boolean
  returned?: string
  latency_ms: number
  input_tokens?: number
  signature: CheckStatus
  reasoning: CheckStatus
  error?: string
}

export interface QualityReport {
  model: string
  options: QualityOptions
  started_at: number
  finished_at: number
  level: Level
  score: number
  coverage: number
  /** Add up to 100 less the score. */
  deductions: { id: CheckId; points: number }[]
  /** Each domain out of 100, which the caps of the whole run do not limit. */
  domains?: { id: DomainId; score: number; coverage: number }[]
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
  | { type: 'start'; model: string; checks: Pick<QualityCheck, 'id'>[] }
  | { type: 'running'; id: CheckId }
  | { type: 'check'; check: QualityCheck }
  | { type: 'done'; report: QualityReport }

export type QualityTarget = {
  name: string
  /** Empty for a custom endpoint that is asked for its own models. */
  models: string[]
  options: QualityOptions
  officialKey: string
  officialBaseUrl: string
} & (
  | { kind: 'channel'; channelId: number }
  | { kind: 'custom'; baseUrl: string; key: string; proxy: string }
  /** What anyone may test on the public page. */
  | { kind: 'visitor'; baseUrl: string; key: string }
)

export type QualityPhase = 'idle' | 'running' | 'done' | 'stopped'

export interface QualityState {
  phase: QualityPhase
  /** What is tested. Never holds a key. */
  subject: { name: string; model: string; channelId?: number } | null
  /** The checks of this run, in display order. */
  plan: CheckId[]
  running: CheckId[]
  checks: Partial<Record<CheckId, QualityCheck>>
  report: QualityReport | null
}
