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
import { api, getFreshAuthHeaders } from '@/lib/api'
import {
  createServerError,
  requireServerSuccess,
} from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import type { QualityEvent, QualityTarget, ThinkingSignature } from './types'

/**
 * Test a target and report each event as it arrives. Resolves when the server
 * has sent its verdict; a stream that ends without one is a failed test.
 */
export async function runQualityTest(
  target: QualityTarget,
  options: { signal: AbortSignal; onEvent: (event: QualityEvent) => void }
): Promise<void> {
  const settings = {
    models: target.models,
    options: target.options,
    official_key: target.officialKey,
    official_base_url: target.officialBaseUrl,
  }
  let path = `/api/channel/quality/${target.kind}`
  let body: Record<string, unknown>
  if (target.kind === 'channel') {
    body = { channel_id: target.channelId, ...settings }
  } else if (target.kind === 'custom') {
    body = {
      base_url: target.baseUrl,
      key: target.key,
      proxy: target.proxy,
      ...settings,
    }
  } else {
    path = '/api/claude-check'
    body = {
      base_url: target.baseUrl,
      key: target.key,
      models: target.models,
      options: target.options,
    }
  }
  // Visitors of the public page have no session to refresh.
  const isSignedIn = Boolean(useAuthStore.getState().auth.user)
  const response = await fetch(path, {
    method: 'POST',
    credentials: 'include',
    headers: {
      ...(isSignedIn ? await getFreshAuthHeaders() : {}),
      // The gateway's gzip would hold back every event until the test ends.
      Accept: 'text/event-stream',
      'Content-Type': 'application/json',
    },
    body: JSON.stringify(body),
    signal: options.signal,
  })
  const contentType = response.headers.get('content-type') ?? ''
  if (
    !response.ok ||
    !response.body ||
    !contentType.includes('text/event-stream')
  ) {
    const failure: unknown = await response.json().catch(() => null)
    if (!failure && response.status === 429) {
      throw createServerError({
        message_key: 'You started many tests. Try again later',
      })
    }
    throw createServerError(failure ?? { status: response.status })
  }

  const reader = response.body.getReader()
  const decoder = new TextDecoder()
  let buffer = ''
  let finished = false
  for (;;) {
    const { done, value } = await reader.read()
    buffer += done ? decoder.decode() : decoder.decode(value, { stream: true })
    const lines = buffer.split('\n')
    buffer = done ? '' : (lines.pop() ?? '')
    for (const line of lines) {
      if (!line.startsWith('data:')) continue
      const event = JSON.parse(line.slice(5)) as QualityEvent
      if (event.type === 'done') finished = true
      options.onEvent(event)
    }
    if (done) break
  }
  if (!finished) throw createServerError(null)
}

/** Read the signatures in pasted text. Nothing is sent to an upstream. */
export async function decodeSignatures(
  text: string
): Promise<ThinkingSignature[]> {
  const response = await api.post<{ data?: ThinkingSignature[] }>(
    '/api/channel/quality/signature',
    { text }
  )
  return requireServerSuccess(response.data).data ?? []
}
