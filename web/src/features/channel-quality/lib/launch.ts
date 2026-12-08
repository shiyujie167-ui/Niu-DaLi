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

import type { QualityOptions, QualityTarget } from '../types'

export interface LaunchForm {
  kind: QualityTarget['kind']
  channelId: string
  baseUrl: string
  key: string
  /** How the report names a custom endpoint. */
  name: string
  /** Separated by commas. Empty for the models the endpoint offers. */
  models: string
  proxy: string
  officialKey: string
  officialBaseUrl: string
  options: QualityOptions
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

/** The model names in text, which may use Chinese commas, spaces or lines. */
export function parseModels(text: string): string[] {
  return [...new Set(text.split(/[\s,，、;；]+/).filter(Boolean))]
}

/** The target the form describes, or null while it is incomplete. */
export function buildTarget(
  form: LaunchForm,
  channel: Pick<Channel, 'id' | 'name' | 'models'> | undefined
): QualityTarget | null {
  const common = {
    models: parseModels(form.models),
    options: form.options,
    officialKey: form.officialKey.trim(),
    officialBaseUrl: form.officialBaseUrl.trim(),
  }
  if (form.kind === 'channel') {
    if (!channel) return null
    if (common.models.length === 0) {
      const model = preferredModel(claudeModels(channel.models))
      if (!model) return null
      common.models = [model]
    }
    return {
      ...common,
      kind: 'channel',
      channelId: channel.id,
      name: `#${channel.id} ${channel.name}`,
    }
  }
  const baseUrl = form.baseUrl.trim()
  const key = form.key.trim()
  if (!key || !URL.canParse(baseUrl)) return null
  if (form.kind === 'visitor') {
    const name = new URL(baseUrl).host
    return { ...common, kind: 'visitor', baseUrl, key, name }
  }
  return {
    ...common,
    kind: 'custom',
    baseUrl,
    key,
    proxy: form.proxy.trim(),
    name: form.name.trim() || new URL(baseUrl).host,
  }
}
