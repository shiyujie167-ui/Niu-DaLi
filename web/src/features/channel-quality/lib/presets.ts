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
import { type LucideIcon, Microscope, ShieldCheck, Zap } from 'lucide-react'

import type { QualityOptions, QualitySwitches } from '../types'

export type PresetId = 'standard' | 'deep' | 'iq'

const STANDARD: QualitySwitches = {
  fingerprint: true,
  audit: true,
  strict: false,
  security: false,
  compaction: false,
  cache: true,
  media: true,
  iq: true,
  every_pelican: false,
  all_models: true,
}

export const PRESETS: {
  id: PresetId
  titleKey: string
  descriptionKey: string
  icon: LucideIcon
  switches: QualitySwitches
}[] = [
  {
    id: 'standard',
    titleKey: 'Standard authenticity test',
    descriptionKey:
      'Zero and micro injection, fresh, reused and bad signatures, tools, cache, images and PDF, billing, and reasoning in 6 dimensions',
    icon: ShieldCheck,
    switches: STANDARD,
  },
  {
    id: 'deep',
    titleKey: 'Deep protocol audit',
    descriptionKey:
      'Adds the matrix of 15 betas, broken images, 1472-token image billing, thinking binding in error mode, and 3-turn degradation and injection attacks',
    icon: Microscope,
    switches: { ...STANDARD, strict: true, security: true },
  },
  {
    id: 'iq',
    titleKey: 'Quick intelligence test',
    descriptionKey:
      'Only the 6-dimension reasoning test and the pelican drawing, to spot a weakened or smaller model with few tokens',
    icon: Zap,
    switches: {
      fingerprint: false,
      audit: false,
      strict: false,
      security: false,
      compaction: false,
      cache: false,
      media: false,
      iq: true,
      every_pelican: false,
      all_models: false,
    },
  },
]

export const DEFAULT_OPTIONS: QualityOptions = {
  ...STANDARD,
  effort: 'medium',
  profile: 'relay',
  concurrency: 4,
}

export const MAX_CONCURRENCY = 8

/** The preset these switches are, or null for the user's own mix. */
export function matchPreset(options: QualityOptions): PresetId | null {
  const match = PRESETS.find((preset) =>
    Object.entries(preset.switches).every(
      ([name, on]) => options[name as keyof QualitySwitches] === on
    )
  )
  return match?.id ?? null
}

export const SWITCHES: {
  name: keyof QualitySwitches
  labelKey: string
  hintKey: string
}[] = [
  {
    name: 'fingerprint',
    labelKey: 'Fingerprints and hidden shells',
    hintKey:
      'Zero injection, clean shell, fresh, reused and bad signatures, signature fields, timestamps, conversation binding',
  },
  {
    name: 'audit',
    labelKey: 'Protocol and billing audit',
    hintKey:
      '6 checks: streaming, parameters, token counts, usage, tools and long context',
  },
  {
    name: 'strict',
    labelKey: 'Strict protocol acceptance',
    hintKey:
      'Invalid requests, version fingerprint, 15 betas, broken images, image billing and agent features',
  },
  {
    name: 'security',
    labelKey: 'Security and degradation',
    hintKey:
      '3-turn trajectory, orders hidden in tool results and disguised orders',
  },
  {
    name: 'cache',
    labelKey: '5-minute and 1-hour cache',
    hintKey: 'What is written, read and billed',
  },
  {
    name: 'media',
    labelKey: 'Images and PDF',
    hintKey: 'Digits in an image, text and drawing of a PDF',
  },
  {
    name: 'iq',
    labelKey: '6-dimension reasoning and pelican drawing',
    hintKey: '12 questions with new numbers every time',
  },
  {
    name: 'all_models',
    labelKey: 'Test all available models',
    hintKey: 'Real name, hidden prompt, signature and reasoning of each one',
  },
  {
    name: 'every_pelican',
    labelKey: 'Pelican drawing from every model',
    hintKey: 'Otherwise one model of each family draws',
  },
  {
    name: 'compaction',
    labelKey: 'Server-side compaction',
    hintKey: 'compact-2026-01-12, uses more than 50,000 tokens',
  },
]
