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

import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from '@/components/ui/card'

import { svgImageUrl } from '../lib/svg'
import type { Pelican, QualityCheck } from '../types'
import { AnimatedNumber, Rise } from './motion-primitives'

/** The drawings, which show a smaller model at a glance. */
export function PelicanPanel(props: { check: QualityCheck | undefined }) {
  const { t } = useTranslation()
  const reduced = useReducedMotion()
  const pelicans = (props.check?.metrics?.pelicans ?? []) as Pelican[]
  if (pelicans.length === 0) return null
  return (
    <Rise delay={0.08}>
      <Card className='h-full'>
        <CardHeader>
          <CardTitle>{t('Pelican drawing')}</CardTitle>
          <CardDescription>
            {t(
              'A pelican on a bicycle. Strong models draw a whole scene, small ones a few shapes.'
            )}
          </CardDescription>
        </CardHeader>
        <CardContent className='grid gap-3 sm:grid-cols-[repeat(auto-fit,minmax(13rem,1fr))]'>
          {pelicans.map((pelican, index) => (
            <motion.figure
              key={pelican.model}
              initial={
                reduced
                  ? false
                  : { opacity: 0, scale: 0.85, filter: 'blur(12px)' }
              }
              animate={{
                opacity: 1,
                scale: 1,
                filter: 'blur(0px)',
                transitionEnd: { filter: 'none' },
              }}
              transition={{ duration: 0.7, delay: 0.2 + index * 0.15 }}
              whileHover={reduced ? undefined : { y: -4 }}
              className='overflow-hidden rounded-lg border'
            >
              {pelican.svg ? (
                <img
                  src={svgImageUrl(pelican.svg)}
                  alt={t('Pelican drawing')}
                  className='aspect-4/3 w-full bg-white object-contain'
                />
              ) : (
                <p className='bg-muted/50 text-muted-foreground flex aspect-4/3 items-center justify-center overflow-hidden p-4 text-center text-xs break-words'>
                  {pelican.error || t('No drawing')}
                </p>
              )}
              <figcaption className='flex items-center justify-between gap-2 border-t px-3 py-2 text-xs'>
                <span className='truncate font-mono'>{pelican.model}</span>
                <span className='font-semibold tabular-nums'>
                  <AnimatedNumber value={pelican.score} /> / 100
                </span>
              </figcaption>
            </motion.figure>
          ))}
        </CardContent>
      </Card>
    </Rise>
  )
}
