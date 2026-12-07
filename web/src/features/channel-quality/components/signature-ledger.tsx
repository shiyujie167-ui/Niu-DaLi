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

import { MOTION_TRANSITION } from '@/lib/motion'
import { cn } from '@/lib/utils'

import { FORGERY_META, SIGNATURE_META, TONE_STYLES } from '../constants'
import type { Forgery, SignatureSample } from '../types'
import { TonePill } from './check-state'
import { Rise } from './motion-primitives'
import { SignatureBarcode } from './signature-barcode'
import { SignatureFacts } from './signature-facts'

/** Every signature the channel issued, and what it proved to be. */
export function SignatureLedger(props: { samples: SignatureSample[] }) {
  const { t } = useTranslation()
  return (
    <ul aria-label={t('Signatures issued')} className='flex flex-col gap-2'>
      {props.samples.map((sample, index) => {
        const meta = SIGNATURE_META[sample.state]
        return (
          <li
            // oxlint-disable-next-line react/no-array-index-key -- Samples can share a name, and their order never changes.
            key={index}
          >
            <Rise
              delay={index * 0.08}
              className='bg-muted/40 flex flex-wrap items-center gap-x-4 gap-y-2 rounded-lg border px-3 py-2.5'
            >
              {sample.signature && (
                <SignatureBarcode digest={sample.signature.digest} />
              )}
              <span className='min-w-48 flex-1'>
                <span className='block font-medium'>
                  {index + 1}. {t(sample.name)}
                </span>
                {sample.signature && (
                  <SignatureFacts signature={sample.signature} />
                )}
                <span
                  className={cn(
                    'mt-0.5 block text-xs',
                    TONE_STYLES[meta.tone].text
                  )}
                >
                  {t(sample.reason)}
                </span>
              </span>
              <TonePill tone={meta.tone} label={t(meta.labelKey)} />
            </Rise>
          </li>
        )
      })}
    </ul>
  )
}

/** What the upstream did with each bad signature. */
export function ForgeryGrid(props: { forgeries: Forgery[] }) {
  const { t } = useTranslation()
  const reduced = useReducedMotion()
  return (
    <ul
      aria-label={t('Bad signatures sent')}
      className='grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-5'
    >
      {props.forgeries.map((forgery, index) => {
        const meta = FORGERY_META[forgery.outcome]
        return (
          <motion.li
            key={forgery.name}
            initial={reduced ? false : { opacity: 0, rotateX: -80 }}
            animate={{ opacity: 1, rotateX: 0 }}
            transition={{ ...MOTION_TRANSITION.slow, delay: index * 0.1 }}
            className={cn(
              'rounded-lg border border-[color-mix(in_oklab,var(--tone)_35%,transparent)] bg-[color-mix(in_oklab,var(--tone)_7%,transparent)] px-3 py-2',
              TONE_STYLES[meta.tone].variable
            )}
          >
            <span className='block truncate text-xs font-medium'>
              {t(forgery.name)}
            </span>
            <span
              className={cn(
                'mt-1 block text-xs font-semibold',
                TONE_STYLES[meta.tone].text
              )}
            >
              {t(meta.labelKey)}
            </span>
            <span className='text-muted-foreground block font-mono text-xs'>
              HTTP {forgery.status || '–'}
            </span>
          </motion.li>
        )
      })}
    </ul>
  )
}
