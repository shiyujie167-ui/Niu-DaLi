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
import { motion, useReducedMotion } from 'motion/react'
import { useTranslation } from 'react-i18next'

import { type Dimension, radarPoint } from '../lib/radar'

const CENTER = { x: 160, y: 125 }
const RADIUS = 84
const RINGS = [1 / 3, 2 / 3, 1]

function polygon(radii: number[]): string {
  return radii
    .map((radius, axis) => {
      const point = radarPoint(axis, radii.length, radius, CENTER)
      return `${point.x},${point.y}`
    })
    .join(' ')
}

function anchorOf(x: number): 'start' | 'middle' | 'end' {
  if (Math.abs(x - CENTER.x) < 10) return 'middle'
  return x > CENTER.x ? 'start' : 'end'
}

/** The share of right answers in each dimension, in the --tone color. */
export function IQRadar(props: { dimensions: Dimension[] }) {
  const { t } = useTranslation()
  const reduced = useReducedMotion()
  const radii = props.dimensions.map(
    (dimension) => Math.max(dimension.share ?? 0, 0.04) * RADIUS
  )
  const label = props.dimensions
    .map(
      (dimension) =>
        `${t(dimension.name)} ${Math.round((dimension.share ?? 0) * 100)}%`
    )
    .join(', ')
  return (
    <svg
      viewBox='0 0 320 250'
      role='img'
      aria-label={label}
      className='mx-auto w-full max-w-sm'
    >
      {RINGS.map((ring) => (
        <polygon
          key={ring}
          points={polygon(radii.map(() => ring * RADIUS))}
          fill='none'
          className='stroke-border'
        />
      ))}
      {props.dimensions.map((dimension, axis) => {
        const end = radarPoint(axis, radii.length, RADIUS, CENTER)
        const text = radarPoint(axis, radii.length, RADIUS + 16, CENTER)
        return (
          <g key={dimension.name}>
            <line
              x1={CENTER.x}
              y1={CENTER.y}
              x2={end.x}
              y2={end.y}
              className='stroke-border'
            />
            <text
              x={text.x}
              y={text.y}
              textAnchor={anchorOf(text.x)}
              dominantBaseline='middle'
              className='fill-foreground text-[12px]'
            >
              {t(dimension.name)}
            </text>
          </g>
        )
      })}
      {/* Grows out of the middle, which is also the middle of the picture. */}
      <motion.g
        initial={reduced ? false : { scale: 0, opacity: 0 }}
        animate={{ scale: 1, opacity: 1 }}
        transition={{ type: 'spring', damping: 14, stiffness: 90, delay: 0.2 }}
        style={{ transformBox: 'view-box', transformOrigin: '50% 50%' }}
      >
        <polygon
          points={polygon(radii)}
          fill='color-mix(in oklab, var(--tone) 22%, transparent)'
          stroke='var(--tone)'
          strokeWidth='2'
          strokeLinejoin='round'
        />
        {radii.map((radius, axis) => {
          const point = radarPoint(axis, radii.length, radius, CENTER)
          return (
            <circle
              key={props.dimensions[axis].name}
              cx={point.x}
              cy={point.y}
              r='4'
              fill='var(--tone)'
              className='stroke-card'
              strokeWidth='2'
            />
          )
        })}
      </motion.g>
    </svg>
  )
}
