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
import {
  Activity,
  AlertTriangle,
  Brain,
  CheckCircle2,
  Circle,
  CircleHelp,
  CircleMinus,
  Coins,
  Fingerprint,
  KeyRound,
  Loader2,
  type LucideIcon,
  ShieldCheck,
  Wrench,
  XCircle,
} from 'lucide-react'

import type { CheckId, CheckState, CheckStatus, DomainId, Level } from './types'

export type Tone = 'success' | 'warning' | 'danger' | 'info' | 'neutral'

/**
 * Verdict colors. They are fixed because most theme presets replace the success
 * and warning tokens with chart colors, where a pass no longer looks like one.
 */
export const TONE_STYLES: Record<
  Tone,
  { variable: string; text: string; soft: string; solid: string }
> = {
  success: {
    variable: '[--tone:var(--color-emerald-500)]',
    text: 'text-emerald-600 dark:text-emerald-400',
    soft: 'bg-emerald-500/12 text-emerald-700 dark:text-emerald-300',
    solid: 'bg-emerald-500',
  },
  warning: {
    variable: '[--tone:var(--color-amber-500)]',
    text: 'text-amber-600 dark:text-amber-400',
    soft: 'bg-amber-500/15 text-amber-700 dark:text-amber-300',
    solid: 'bg-amber-500',
  },
  danger: {
    variable: '[--tone:var(--color-red-500)]',
    text: 'text-red-600 dark:text-red-400',
    soft: 'bg-red-500/12 text-red-700 dark:text-red-300',
    solid: 'bg-red-500',
  },
  info: {
    variable: '[--tone:var(--color-sky-500)]',
    text: 'text-sky-600 dark:text-sky-400',
    soft: 'bg-sky-500/12 text-sky-700 dark:text-sky-300',
    solid: 'bg-sky-500',
  },
  neutral: {
    variable: '[--tone:var(--primary)]',
    text: 'text-muted-foreground',
    soft: 'bg-muted text-muted-foreground',
    solid: 'bg-muted-foreground/60',
  },
}

export const STATE_META: Record<
  CheckState,
  { tone: Tone; icon: LucideIcon; labelKey: string }
> = {
  pass: { tone: 'success', icon: CheckCircle2, labelKey: 'Passed' },
  warn: { tone: 'warning', icon: AlertTriangle, labelKey: 'Warning' },
  fail: { tone: 'danger', icon: XCircle, labelKey: 'Failed' },
  unknown: { tone: 'neutral', icon: CircleHelp, labelKey: 'Inconclusive' },
  skip: { tone: 'neutral', icon: CircleMinus, labelKey: 'Not tested' },
  running: { tone: 'info', icon: Loader2, labelKey: 'Running' },
  pending: { tone: 'neutral', icon: Circle, labelKey: 'Waiting' },
}

export const LEVEL_META: Record<
  Level,
  { tone: Tone; labelKey: string; titleKey: string }
> = {
  genuine: {
    tone: 'success',
    labelKey: 'Level 1 · Genuine',
    titleKey: 'Genuine Claude, safe to use',
  },
  doubtful: {
    tone: 'warning',
    labelKey: 'Level 2 · Doubtful',
    titleKey: 'Usable, with doubts',
  },
  risky: {
    tone: 'danger',
    labelKey: 'Level 3 · High risk',
    titleKey: 'High risk, not recommended',
  },
  insufficient: {
    tone: 'neutral',
    labelKey: 'Not enough evidence',
    titleKey: 'Too few conclusive checks for a verdict',
  },
  unreachable: {
    tone: 'danger',
    labelKey: 'Not usable',
    titleKey: 'The channel rejected or dropped the test request',
  },
}

export const DOMAINS: {
  id: DomainId
  labelKey: string
  icon: LucideIcon
  checks: { id: CheckId; labelKey: string }[]
}[] = [
  {
    id: 'protocol',
    labelKey: 'Connection and protocol',
    icon: Activity,
    checks: [
      { id: 'connect', labelKey: 'Connection and reply format' },
      { id: 'stream', labelKey: 'Streaming events' },
      { id: 'models', labelKey: 'Model availability' },
    ],
  },
  {
    id: 'authenticity',
    labelKey: 'Authenticity and injection',
    icon: Fingerprint,
    checks: [
      { id: 'injection', labelKey: 'Zero-injection baseline' },
      { id: 'shell', labelKey: 'Hidden shell' },
      { id: 'origin', labelKey: 'Origin and region' },
    ],
  },
  {
    id: 'signature',
    labelKey: 'Thinking signature',
    icon: KeyRound,
    checks: [
      { id: 'sig_fresh', labelKey: 'Fresh signature' },
      { id: 'sig_verify', labelKey: 'Signature verification' },
      { id: 'sig_binding', labelKey: 'Conversation binding' },
    ],
  },
  {
    id: 'billing',
    labelKey: 'Cache and billing',
    icon: Coins,
    checks: [
      { id: 'tokenizer', labelKey: 'Token counting' },
      { id: 'cache', labelKey: 'Prompt cache' },
      { id: 'usage', labelKey: 'Usage consistency' },
    ],
  },
  {
    id: 'tooling',
    labelKey: 'Tools and passthrough',
    icon: Wrench,
    checks: [
      { id: 'tools', labelKey: 'Native tool calls' },
      { id: 'system', labelKey: 'System prompt' },
      { id: 'params', labelKey: 'Parameters and errors' },
    ],
  },
  {
    id: 'intelligence',
    labelKey: 'Intelligence and speed',
    icon: Brain,
    checks: [
      { id: 'iq', labelKey: 'Reasoning test' },
      { id: 'context', labelKey: 'Long context' },
      { id: 'perf', labelKey: 'Speed and rate limits' },
    ],
  },
]

export const ALL_CHECKS = DOMAINS.flatMap((domain) => domain.checks)

export const CHECK_LABEL_KEYS = Object.fromEntries(
  ALL_CHECKS.map((check) => [check.id, check.labelKey])
) as Record<CheckId, string>

/** The checks shown as fingerprint tiles. */
export const FINGERPRINTS: CheckId[] = [
  'injection',
  'sig_fresh',
  'sig_verify',
  'shell',
  'cache',
  'tools',
  'tokenizer',
  'origin',
]

export const VERDICTS: {
  id: 'injection' | 'signature' | 'authenticity' | 'intelligence'
  labelKey: string
  icon: LucideIcon
  values: Record<Exclude<CheckStatus, 'skip'>, string>
}[] = [
  {
    id: 'authenticity',
    labelKey: 'Authenticity',
    icon: ShieldCheck,
    values: {
      pass: 'Genuine Claude',
      warn: 'Doubtful',
      fail: 'Not genuine',
      unknown: 'Undetermined',
    },
  },
  {
    id: 'signature',
    labelKey: 'Signature',
    icon: KeyRound,
    values: {
      pass: 'Verified',
      warn: 'Not verified',
      fail: 'Invalid signature',
      unknown: 'Undetermined',
    },
  },
  {
    id: 'injection',
    labelKey: 'Injection',
    icon: Fingerprint,
    values: {
      pass: 'No injection',
      warn: 'Possible injection',
      fail: 'Injected',
      unknown: 'Undetermined',
    },
  },
  {
    id: 'intelligence',
    labelKey: 'Intelligence',
    icon: Brain,
    values: {
      pass: 'Full strength',
      warn: 'Slightly weak',
      fail: 'Weakened',
      unknown: 'Undetermined',
    },
  },
]
