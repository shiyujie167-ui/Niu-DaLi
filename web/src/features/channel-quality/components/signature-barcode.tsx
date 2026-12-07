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

/**
 * A picture of a signature's digest. Two signatures look alike only when they
 * are the same one.
 */
export function SignatureBarcode(props: { digest: string }) {
  const reduced = useReducedMotion()
  const hue = Number.parseInt(props.digest.slice(0, 3), 16) % 360
  return (
    <span
      role='img'
      aria-label={props.digest}
      className='flex h-7 items-end gap-0.5'
    >
      {[...props.digest].map((digit, index) => (
        <motion.span
          // oxlint-disable-next-line react/no-array-index-key -- The digits have no identity but their place.
          key={index}
          initial={reduced ? false : { scaleY: 0 }}
          animate={{ scaleY: 1 }}
          transition={{ delay: index * 0.035, duration: 0.35 }}
          className='w-1 origin-bottom rounded-xs'
          style={{
            height: `${30 + (Number.parseInt(digit, 16) / 15) * 70}%`,
            backgroundColor: `oklch(0.65 0.16 ${hue + Number.parseInt(digit, 16) * 5})`,
          }}
        />
      ))}
    </span>
  )
}
