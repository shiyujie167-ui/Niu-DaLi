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
import {
  animate,
  motion,
  useMotionValue,
  useReducedMotion,
  useTransform,
} from 'motion/react'
import { type ReactNode, useEffect } from 'react'

import { MOTION_TRANSITION } from '@/lib/motion'

/** A block that rises into place when it appears. */
export function Rise(props: {
  children: ReactNode
  delay?: number
  className?: string
}) {
  const reduced = useReducedMotion()
  return (
    <motion.div
      initial={reduced ? false : { opacity: 0, y: 14 }}
      animate={{ opacity: 1, y: 0 }}
      transition={{ ...MOTION_TRANSITION.slow, delay: props.delay }}
      className={props.className}
    >
      {props.children}
    </motion.div>
  )
}

/** An inline mark that pops in. Give it a key that changes with its content. */
export function Pop(props: {
  children: ReactNode
  delay?: number
  className?: string
}) {
  const reduced = useReducedMotion()
  return (
    <motion.span
      initial={reduced ? false : { opacity: 0, scale: 0.4 }}
      animate={{ opacity: 1, scale: 1 }}
      transition={{ ...MOTION_TRANSITION.spring, delay: props.delay }}
      className={props.className}
    >
      {props.children}
    </motion.span>
  )
}

/** A number that counts to its value. Screen readers get the value itself. */
export function AnimatedNumber(props: {
  value: number
  format?: (value: number) => string
}) {
  const reduced = useReducedMotion()
  const format = props.format ?? String
  const shown = useMotionValue(reduced ? props.value : 0)
  const text = useTransform(() => format(Math.round(shown.get())))

  useEffect(() => {
    const controls = animate(shown, props.value, {
      duration: reduced ? 0 : 0.9,
      ease: 'easeOut',
    })
    return () => controls.stop()
  }, [props.value, reduced, shown])

  return (
    <>
      <motion.span aria-hidden='true'>{text}</motion.span>
      <span className='sr-only'>{format(props.value)}</span>
    </>
  )
}
