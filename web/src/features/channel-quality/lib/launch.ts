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
import type { Channel } from '@/features/channels/types'

import type { QualityTarget } from '../types'

export interface LaunchForm {
  kind: QualityTarget['kind']
  channelId: string
  baseUrl: string
  key: string
  model: string
  full: boolean
}

// AWS Bedrock and Vertex AI do not serve the Anthropic Messages API directly.
const UNSUPPORTED_CHANNEL_TYPES = new Set([33, 41])

export function isTestable(channel: Pick<Channel, 'type'>): boolean {
  return !UNSUPPORTED_CHANNEL_TYPES.has(channel.type)
}

export function claudeModels(models: string): string[] {
  return models
    .split(',')
    .map((name) => name.trim())
    .filter((name) => name.toLowerCase().includes('claude'))
}

/** Relays weaken or swap the expensive models first, so Opus is the default. */
export function preferredModel(models: string[]): string {
  for (const family of ['opus', 'sonnet', 'fable', 'haiku']) {
    const matches = models.filter((name) => name.includes(family)).sort()
    const latest = matches.at(-1)
    if (latest) return latest
  }
  return models[0] ?? ''
}

/** The target the form describes, or null while it is incomplete. */
export function buildTarget(
  form: LaunchForm,
  channel: Pick<Channel, 'id' | 'name'> | undefined
): QualityTarget | null {
  const model = form.model.trim()
  if (!model) return null
  if (form.kind === 'channel') {
    if (!channel) return null
    return {
      kind: 'channel',
      channelId: channel.id,
      name: `#${channel.id} ${channel.name}`,
      model,
      full: form.full,
    }
  }
  const baseUrl = form.baseUrl.trim()
  const key = form.key.trim()
  if (!key || !URL.canParse(baseUrl)) return null
  return {
    kind: 'custom',
    baseUrl,
    key,
    name: new URL(baseUrl).host,
    model,
    full: form.full,
  }
}
