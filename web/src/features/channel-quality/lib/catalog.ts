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
  Brain,
  Coins,
  Fingerprint,
  KeyRound,
  type LucideIcon,
  Scale,
  ShieldAlert,
  Wrench,
} from 'lucide-react'

import type {
  CheckId,
  DomainId,
  QualityOptions,
  QualitySwitches,
} from '../types'

/** What switches a check on. Core checks always run. */
type CheckGroup =
  | 'core'
  | 'official'
  | Exclude<keyof QualitySwitches, 'every_pelican'>

interface CatalogCheck {
  id: CheckId
  labelKey: string
  group: CheckGroup
}

/** Every check in display order, as in the gateway's own catalog. */
export const DOMAINS: {
  id: DomainId
  labelKey: string
  icon: LucideIcon
  checks: CatalogCheck[]
}[] = [
  {
    id: 'signature',
    labelKey: 'Thinking signature',
    icon: KeyRound,
    checks: [
      { id: 'sig_fresh', labelKey: 'Fresh signature', group: 'fingerprint' },
      {
        id: 'sig_verify',
        labelKey: 'Signature verification',
        group: 'fingerprint',
      },
      {
        id: 'sig_binding',
        labelKey: 'Conversation binding',
        group: 'fingerprint',
      },
      { id: 'sig_fields', labelKey: 'Signature fields', group: 'fingerprint' },
      { id: 'sig_time', labelKey: 'Timestamps', group: 'fingerprint' },
      { id: 'sig_official', labelKey: 'Official replay', group: 'official' },
    ],
  },
  {
    id: 'authenticity',
    labelKey: 'Authenticity and injection',
    icon: Fingerprint,
    checks: [
      {
        id: 'injection',
        labelKey: 'Zero-injection baseline',
        group: 'fingerprint',
      },
      { id: 'shell', labelKey: 'Hidden shell', group: 'fingerprint' },
      { id: 'system', labelKey: 'System prompt', group: 'fingerprint' },
      { id: 'origin', labelKey: 'Origin and region', group: 'fingerprint' },
    ],
  },
  {
    id: 'protocol',
    labelKey: 'Connection and protocol',
    icon: Activity,
    checks: [
      { id: 'connect', labelKey: 'Connection and reply format', group: 'core' },
      { id: 'stream', labelKey: 'Streaming events', group: 'audit' },
      { id: 'params', labelKey: 'Parameters and errors', group: 'audit' },
      { id: 'models', labelKey: 'Model availability', group: 'all_models' },
    ],
  },
  {
    id: 'billing',
    labelKey: 'Cache and billing',
    icon: Coins,
    checks: [
      { id: 'tokenizer', labelKey: 'Token counting', group: 'audit' },
      { id: 'usage', labelKey: 'Usage consistency', group: 'audit' },
      { id: 'cache', labelKey: '5-minute cache', group: 'cache' },
      { id: 'cache_1h', labelKey: '1-hour cache', group: 'cache' },
      { id: 'image_billing', labelKey: 'Image billing', group: 'strict' },
    ],
  },
  {
    id: 'capability',
    labelKey: 'Tools and capabilities',
    icon: Wrench,
    checks: [
      { id: 'tools', labelKey: 'Native tool calls', group: 'audit' },
      { id: 'context', labelKey: 'Long context', group: 'audit' },
      { id: 'vision', labelKey: 'Image reading', group: 'media' },
      { id: 'pdf', labelKey: 'PDF reading', group: 'media' },
      { id: 'agent', labelKey: 'Agent features', group: 'strict' },
    ],
  },
  {
    id: 'intelligence',
    labelKey: 'Intelligence and speed',
    icon: Brain,
    checks: [
      { id: 'iq', labelKey: 'Reasoning test', group: 'iq' },
      { id: 'pelican', labelKey: 'Pelican drawing', group: 'iq' },
      { id: 'perf', labelKey: 'Speed and rate limits', group: 'core' },
    ],
  },
  {
    id: 'strict',
    labelKey: 'Strict conformance',
    icon: Scale,
    checks: [
      { id: 'errors', labelKey: 'Invalid requests', group: 'strict' },
      { id: 'identity', labelKey: 'Version fingerprint', group: 'strict' },
      { id: 'betas', labelKey: 'Beta matrix', group: 'strict' },
      { id: 'bad_image', labelKey: 'Broken images', group: 'strict' },
    ],
  },
  {
    id: 'security',
    labelKey: 'Security and degradation',
    icon: ShieldAlert,
    checks: [
      { id: 'drift', labelKey: '3-turn trajectory', group: 'security' },
      { id: 'indirect', labelKey: 'Orders in tool results', group: 'security' },
      { id: 'obfuscation', labelKey: 'Disguised orders', group: 'security' },
      {
        id: 'compaction',
        labelKey: 'Server-side compaction',
        group: 'compaction',
      },
    ],
  },
]

export const CHECK_LABEL_KEYS = Object.fromEntries(
  DOMAINS.flatMap((domain) =>
    domain.checks.map((check) => [check.id, check.labelKey])
  )
) as Record<CheckId, string>

/** The checks a test with these settings will run, until the gateway says so. */
export function plannedChecks(target: {
  options: QualityOptions
  models: string[]
  officialKey: string
}): CheckId[] {
  const { options } = target
  const isPlanned = (group: CheckGroup) => {
    switch (group) {
      case 'core':
        return true
      case 'official':
        return options.fingerprint && target.officialKey !== ''
      case 'all_models':
        return options.all_models || target.models.length > 1
      default:
        return options[group]
    }
  }
  return DOMAINS.flatMap((domain) => domain.checks)
    .filter((check) => isPlanned(check.group))
    .map((check) => check.id)
}
