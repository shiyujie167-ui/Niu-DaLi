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
  AlertTriangle,
  Brain,
  CheckCircle2,
  Circle,
  CircleHelp,
  CircleMinus,
  Fingerprint,
  KeyRound,
  Loader2,
  type LucideIcon,
  ShieldCheck,
  XCircle,
} from 'lucide-react'

import type {
  CheckState,
  CheckStatus,
  Forgery,
  Level,
  SignatureState,
} from './types'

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
  strong: {
    tone: 'success',
    labelKey: 'Passed, authenticity not tested',
    titleKey: 'No weakness found in what was tested',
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

/** The field whose value is a time, by its name in the gateway. */
export const SIGNING_TIME_FIELD = 'f21: signing time'

/** What a signed turn proved to be. */
export const SIGNATURE_META: Record<
  SignatureState,
  { tone: Tone; labelKey: string }
> = {
  fresh: { tone: 'success', labelKey: 'Freshly signed' },
  unproven: { tone: 'warning', labelKey: 'Unproven signature' },
  reused: { tone: 'danger', labelKey: 'Reused signature' },
  bad: { tone: 'danger', labelKey: 'Bad signature' },
  missing: { tone: 'danger', labelKey: 'No signature' },
  unknown: { tone: 'neutral', labelKey: 'Undetermined' },
}

/** What the upstream did with a bad signature. Refusing it is right. */
export const FORGERY_META: Record<
  Forgery['outcome'],
  { tone: Tone; labelKey: string }
> = {
  refused: { tone: 'success', labelKey: 'Refused as it should be' },
  stripped: { tone: 'warning', labelKey: 'Silently stripped' },
  accepted: { tone: 'danger', labelKey: 'Let through' },
  unknown: { tone: 'neutral', labelKey: 'Undetermined' },
}

export const VERDICTS: {
  id: 'injection' | 'signature' | 'authenticity' | 'intelligence'
  labelKey: string
  icon: LucideIcon
  values: Record<CheckStatus, string>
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
      skip: 'Not tested',
    },
  },
  {
    id: 'signature',
    labelKey: 'Signature',
    icon: KeyRound,
    values: {
      pass: 'Verified',
      warn: 'Doubtful',
      fail: 'Invalid signature',
      unknown: 'Undetermined',
      skip: 'Not tested',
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
      skip: 'Not tested',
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
      skip: 'Not tested',
    },
  },
]
