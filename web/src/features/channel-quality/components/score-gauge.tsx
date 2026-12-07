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

import { cn } from '@/lib/utils'

import { AnimatedNumber } from './motion-primitives'

const TICKS = Array.from({ length: 60 }, (_, index) => index)
const PULSES = [0, 1.2]

/** A ring in the --tone color of the enclosing element. */
export function ScoreGauge(props: {
  /** Share of the ring that is filled, 0 to 100. */
  value: number
  /** The number in the middle, or null for none. */
  label: number | null
  caption: string
  scanning: boolean
}) {
  const reduced = useReducedMotion()
  const scanning = props.scanning && !reduced
  return (
    <div className='relative size-44 shrink-0'>
      {scanning && (
        <>
          {PULSES.map((delay) => (
            <motion.div
              key={delay}
              aria-hidden='true'
              className='absolute inset-2 rounded-full border border-(--tone)'
              initial={{ scale: 0.9, opacity: 0.5 }}
              animate={{ scale: 1.2, opacity: 0 }}
              transition={{
                duration: 2.4,
                delay,
                repeat: Infinity,
                ease: 'easeOut',
              }}
            />
          ))}
          <motion.div
            aria-hidden='true'
            className='absolute inset-6 rounded-full bg-[conic-gradient(transparent_55%,color-mix(in_oklab,var(--tone)_50%,transparent))]'
            animate={{ rotate: 360 }}
            transition={{ duration: 2.2, repeat: Infinity, ease: 'linear' }}
          />
        </>
      )}
      {/* A wave when the score is in. */}
      {!reduced && !props.scanning && props.value > 0 && (
        <motion.div
          aria-hidden='true'
          className='absolute inset-4 rounded-full border-2 border-(--tone)'
          initial={{ scale: 0.9, opacity: 0.8 }}
          animate={{ scale: 1.35, opacity: 0 }}
          transition={{ duration: 1.1, delay: 0.5, ease: 'easeOut' }}
        />
      )}
      <svg
        viewBox='0 0 200 200'
        aria-hidden='true'
        className='relative -rotate-90'
      >
        {TICKS.map((tick) => (
          <line
            key={tick}
            x1='186'
            x2='193'
            y1='100'
            y2='100'
            strokeWidth='2'
            strokeLinecap='round'
            transform={`rotate(${tick * 6} 100 100)`}
            stroke={
              tick / TICKS.length < props.value / 100
                ? 'var(--tone)'
                : 'var(--border)'
            }
            className='transition-[stroke] duration-500'
          />
        ))}
        <circle
          cx='100'
          cy='100'
          r='76'
          fill='none'
          strokeWidth='11'
          className='stroke-muted'
        />
        <motion.circle
          cx='100'
          cy='100'
          r='76'
          fill='none'
          strokeWidth='11'
          strokeLinecap='round'
          stroke='var(--tone)'
          initial={false}
          animate={{
            pathLength: props.value / 100,
            // A round cap would still paint a dot at zero.
            opacity: props.value > 0 ? 1 : 0,
          }}
          transition={
            reduced ? { duration: 0 } : { duration: 0.9, ease: 'easeOut' }
          }
          className='drop-shadow-[0_0_6px_color-mix(in_oklab,var(--tone)_55%,transparent)]'
        />
      </svg>
      <div className='absolute inset-0 flex flex-col items-center justify-center'>
        <span
          className={cn(
            'text-5xl font-semibold tracking-tight tabular-nums',
            props.label == null && 'text-muted-foreground'
          )}
        >
          {props.label == null ? '–' : <AnimatedNumber value={props.label} />}
        </span>
        <span className='text-muted-foreground mt-0.5 text-xs'>
          {props.caption}
        </span>
      </div>
    </div>
  )
}
