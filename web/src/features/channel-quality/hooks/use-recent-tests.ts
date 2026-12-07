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
import { useCallback, useState } from 'react'

import type { Level, QualityReport, QualityTarget } from '../types'

export interface RecentTest {
  at: number
  name: string
  model: string
  channelId?: number
  level: Level
  score: number
}

const STORAGE_KEY = 'channel-quality-recent'
const MAX_RECENT = 12

function readRecent(): RecentTest[] {
  try {
    const stored: unknown = JSON.parse(
      localStorage.getItem(STORAGE_KEY) ?? '[]'
    )
    return Array.isArray(stored) ? (stored as RecentTest[]) : []
  } catch {
    return []
  }
}

/** The latest verdicts on this device. Keys and raw evidence are not kept. */
export function useRecentTests() {
  const [recent, setRecent] = useState(readRecent)

  const save = useCallback((next: RecentTest[]) => {
    localStorage.setItem(STORAGE_KEY, JSON.stringify(next))
    setRecent(next)
  }, [])

  const add = useCallback(
    (target: QualityTarget, report: QualityReport) => {
      const entry: RecentTest = {
        at: report.finished_at,
        name: target.name,
        model: report.model,
        channelId: target.kind === 'channel' ? target.channelId : undefined,
        level: report.level,
        score: report.score,
      }
      save([entry, ...readRecent()].slice(0, MAX_RECENT))
    },
    [save]
  )

  const clear = useCallback(() => save([]), [save])

  return { recent, add, clear }
}
