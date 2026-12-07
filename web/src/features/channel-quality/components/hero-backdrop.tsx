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

const GLOWS = [
  { className: '-top-24 -left-16 size-80', x: 90, y: 40, duration: 13 },
  { className: '-right-10 -bottom-32 size-96', x: -110, y: -50, duration: 17 },
  { className: 'top-4 left-1/2 size-56', x: 70, y: -30, duration: 11 },
]

/** Drifting light in the --tone color, with a sweep while a test runs. */
export function HeroBackdrop(props: { active: boolean }) {
  const reduced = useReducedMotion()
  return (
    <div
      aria-hidden='true'
      className='pointer-events-none absolute inset-0 overflow-hidden'
    >
      <div className='absolute inset-0 bg-[radial-gradient(90%_120%_at_100%_0%,color-mix(in_oklab,var(--tone)_14%,transparent),transparent_65%)]' />
      <div className='absolute inset-0 bg-[linear-gradient(to_right,color-mix(in_oklab,var(--tone)_16%,transparent)_1px,transparent_1px),linear-gradient(to_bottom,color-mix(in_oklab,var(--tone)_16%,transparent)_1px,transparent_1px)] [mask-image:radial-gradient(70%_100%_at_85%_40%,black,transparent)] bg-size-[28px_28px]' />
      {!reduced &&
        GLOWS.map((glow) => (
          <motion.div
            key={glow.className}
            className={`absolute rounded-full bg-[radial-gradient(closest-side,color-mix(in_oklab,var(--tone)_18%,transparent),transparent)] ${glow.className}`}
            animate={{ x: glow.x, y: glow.y, scale: 1.15 }}
            transition={{
              duration: props.active ? glow.duration / 3 : glow.duration,
              repeat: Infinity,
              repeatType: 'mirror',
              ease: 'easeInOut',
            }}
          />
        ))}
      {!reduced && props.active && (
        <motion.div
          className='absolute inset-y-0 left-0 w-1/3 bg-linear-to-r from-transparent via-[color-mix(in_oklab,var(--tone)_16%,transparent)] to-transparent'
          initial={{ x: '-100%' }}
          animate={{ x: '300%' }}
          transition={{ duration: 2.8, repeat: Infinity, ease: 'linear' }}
        />
      )}
      <div className='absolute inset-x-0 top-0 h-0.5 bg-(--tone)' />
    </div>
  )
}
