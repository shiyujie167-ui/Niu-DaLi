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
import { AnimatePresence, motion, useReducedMotion } from 'motion/react'
import { useTranslation } from 'react-i18next'

import { MOTION_TRANSITION } from '@/lib/motion'

import { CHECK_LABEL_KEYS } from '../lib/catalog'
import type { CheckId } from '../types'
import { StateIcon } from './check-state'

/** The checks under way, which come and go as the test proceeds. */
export function RunningTicker(props: { running: CheckId[] }) {
  const { t } = useTranslation()
  const reduced = useReducedMotion()
  return (
    <ul
      aria-label={t('Running')}
      // As high as two or three full rows, so that nothing below jumps.
      className='mt-4 flex h-19.5 flex-wrap content-start gap-1.5 overflow-hidden sm:h-12.5'
    >
      <AnimatePresence mode='popLayout' initial={false}>
        {props.running.map((id) => (
          <motion.li
            key={id}
            layout={!reduced}
            initial={reduced ? false : { opacity: 0, scale: 0.7 }}
            animate={{ opacity: 1, scale: 1 }}
            exit={reduced ? undefined : { opacity: 0, scale: 0.7 }}
            transition={MOTION_TRANSITION.spring}
            className='bg-background/70 flex items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-xs'
          >
            <StateIcon state='running' className='[&>svg]:size-3' />
            {t(CHECK_LABEL_KEYS[id])}
          </motion.li>
        ))}
      </AnimatePresence>
    </ul>
  )
}
