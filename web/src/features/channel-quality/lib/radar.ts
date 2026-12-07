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
import type { IQItem } from '../types'

export interface Dimension {
  /** Locale key. */
  name: string
  items: IQItem[]
  /** Share of the answered questions that were right, or null without any. */
  share: number | null
}

/** The questions of each dimension, in the order they were asked. */
export function dimensionsOf(items: IQItem[]): Dimension[] {
  return [...new Set(items.map((item) => item.dimension))].map((name) => {
    const members = items.filter((item) => item.dimension === name)
    const answered = members.filter((item) => item.answered)
    const correct = answered.filter((item) => item.correct)
    return {
      name,
      items: members,
      share: answered.length > 0 ? correct.length / answered.length : null,
    }
  })
}

/** A point on an axis of a radar whose first axis points up. */
export function radarPoint(
  axis: number,
  axes: number,
  radius: number,
  center: { x: number; y: number }
): { x: number; y: number } {
  const angle = (axis / axes) * 2 * Math.PI - Math.PI / 2
  return {
    x: center.x + radius * Math.cos(angle),
    y: center.y + radius * Math.sin(angle),
  }
}
