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
import { useCallback, useEffect, useReducer, useRef } from 'react'

import { handleServerError } from '@/lib/handle-server-error'

import { runQualityTest } from '../api'
import { IDLE_STATE, qualityReducer } from '../lib/quality-state'
import type { QualityReport, QualityTarget } from '../types'

export function useQualityTest(
  onFinished: (target: QualityTarget, report: QualityReport) => void
) {
  const [state, dispatch] = useReducer(qualityReducer, IDLE_STATE)
  const controller = useRef<AbortController | null>(null)

  useEffect(() => () => controller.current?.abort(), [])

  const stop = useCallback(() => {
    controller.current?.abort()
    dispatch({ type: 'stop' })
  }, [])

  const start = useCallback(
    async (target: QualityTarget) => {
      controller.current?.abort()
      const current = new AbortController()
      controller.current = current
      dispatch({ type: 'begin', target })
      try {
        await runQualityTest(target, {
          signal: current.signal,
          onEvent: (event) => {
            if (current.signal.aborted) return
            dispatch({ type: 'event', event })
            if (event.type === 'done') onFinished(target, event.report)
          },
        })
      } catch (error) {
        if (current.signal.aborted) return
        dispatch({ type: 'stop' })
        handleServerError(error)
      }
    },
    [onFinished]
  )

  return { state, start, stop }
}
