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
import { getFreshAuthHeaders } from '@/lib/api'
import { createServerError } from '@/lib/server-error-message'

import type { QualityEvent, QualityTarget } from './types'

/**
 * Test a target and report each event as it arrives. Resolves when the server
 * has sent its verdict; a stream that ends without one is a failed test.
 */
export async function runQualityTest(
  target: QualityTarget,
  options: { signal: AbortSignal; onEvent: (event: QualityEvent) => void }
): Promise<void> {
  const body =
    target.kind === 'channel'
      ? { channel_id: target.channelId, model: target.model, full: target.full }
      : {
          base_url: target.baseUrl,
          key: target.key,
          model: target.model,
          full: target.full,
        }
  const response = await fetch(`/api/channel/quality/${target.kind}`, {
    method: 'POST',
    credentials: 'include',
    headers: {
      ...(await getFreshAuthHeaders()),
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
