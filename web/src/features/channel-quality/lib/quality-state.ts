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
import { ALL_CHECKS } from '../constants'
import type {
  CheckId,
  CheckState,
  QualityEvent,
  QualityState,
  QualityTarget,
} from '../types'

export const IDLE_STATE: QualityState = {
  phase: 'idle',
  subject: null,
  running: [],
  checks: {},
  report: null,
}

export type QualityAction =
  | { type: 'begin'; target: QualityTarget }
  | { type: 'event'; event: QualityEvent }
  | { type: 'stop' }

export function qualityReducer(
  state: QualityState,
  action: QualityAction
): QualityState {
  if (action.type === 'begin') {
    const target = action.target
    return {
      ...IDLE_STATE,
      phase: 'running',
      subject: {
        name: target.name,
        model: target.model,
        channelId: target.kind === 'channel' ? target.channelId : undefined,
      },
    }
  }
  if (action.type === 'stop') {
    if (state.phase !== 'running') return state
    return { ...state, phase: 'stopped', running: [] }
  }

  const event = action.event
  switch (event.type) {
    case 'running':
      return { ...state, running: [...state.running, event.id] }
    case 'check':
      return {
        ...state,
        running: state.running.filter((id) => id !== event.check.id),
        checks: { ...state.checks, [event.check.id]: event.check },
      }
    case 'done':
      return { ...state, phase: 'done', running: [], report: event.report }
    default:
      return state
  }
}

export function checkState(state: QualityState, id: CheckId): CheckState {
  const check = state.checks[id]
  if (check) return check.status
  if (state.running.includes(id)) return 'running'
  // Once the test is over, a check without a result will not get one.
  const over = state.phase === 'done' || state.phase === 'stopped'
  return over ? 'skip' : 'pending'
}

/** How many checks have each state, over all checks or the given ones. */
export function countStates(
  state: QualityState,
  ids: CheckId[] = ALL_CHECKS.map((check) => check.id)
): Record<CheckState, number> {
  const counts: Record<CheckState, number> = {
    pass: 0,
    warn: 0,
    fail: 0,
    unknown: 0,
    skip: 0,
    running: 0,
    pending: 0,
  }
  for (const id of ids) counts[checkState(state, id)]++
  return counts
}
