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
import type { PointerEvent } from 'react'
import { useTranslation } from 'react-i18next'

import { Label } from '@/components/ui/label'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { MOTION_TRANSITION } from '@/lib/motion'
import { cn } from '@/lib/utils'

import type { LaunchFormState } from '../hooks/use-launch-form'
import { plannedChecks } from '../lib/catalog'
import { matchPreset, type PresetId, PRESETS } from '../lib/presets'
import { AnimatedNumber } from './motion-primitives'

const ACCENTS: Record<PresetId, string> = {
  standard: '[--tone:var(--color-emerald-500)]',
  deep: '[--tone:var(--color-violet-500)]',
  iq: '[--tone:var(--color-amber-500)]',
}

/** Light follows the pointer, without a render for every move. */
function moveSpotlight(event: PointerEvent<HTMLElement>) {
  const box = event.currentTarget.getBoundingClientRect()
  const style = event.currentTarget.style
  style.setProperty('--x', `${event.clientX - box.left}px`)
  style.setProperty('--y', `${event.clientY - box.top}px`)
}

export function PresetCards(props: {
  launch: LaunchFormState
  disabled: boolean
}) {
  const { t } = useTranslation()
  const reduced = useReducedMotion()
  const { form, updateOptions, target } = props.launch
  const active = matchPreset(form.options)
  return (
    <RadioGroup
      aria-label={t('Test preset')}
      value={active}
      disabled={props.disabled}
      onValueChange={(id) => {
        const preset = PRESETS.find((item) => item.id === id)
        if (preset) updateOptions(preset.switches)
      }}
      className='grid gap-3 md:grid-cols-3'
    >
      {PRESETS.map((preset) => {
        const Icon = preset.icon
        const isActive = preset.id === active
        const checks = plannedChecks({
          options: { ...form.options, ...preset.switches },
          models: target?.models ?? [],
          officialKey: form.officialKey,
        })
        return (
          <motion.div
            key={preset.id}
            whileHover={reduced ? undefined : { y: -3 }}
            whileTap={reduced ? undefined : { scale: 0.985 }}
            transition={MOTION_TRANSITION.spring}
            className={cn('relative', ACCENTS[preset.id])}
          >
            <Label
              onPointerMove={moveSpotlight}
              className='group bg-card relative flex h-full cursor-pointer items-start gap-3 overflow-hidden rounded-xl border p-4 leading-normal font-normal has-data-disabled:cursor-not-allowed has-data-disabled:opacity-60'
            >
              <span
                aria-hidden='true'
                className='absolute inset-0 bg-[radial-gradient(220px_circle_at_var(--x,50%)_var(--y,0%),color-mix(in_oklab,var(--tone)_18%,transparent),transparent)] opacity-0 transition-opacity duration-300 group-hover:opacity-100'
              />
              <span
                aria-hidden='true'
                className='relative flex size-10 shrink-0 items-center justify-center rounded-lg bg-[color-mix(in_oklab,var(--tone)_14%,transparent)] text-(--tone) transition-transform duration-300 group-hover:scale-110 group-hover:-rotate-6 motion-reduce:transform-none'
              >
                <Icon className='size-5' />
              </span>
              <span className='relative min-w-0 flex-1'>
                <span className='flex flex-wrap items-center gap-x-2 gap-y-1 font-semibold'>
                  {t(preset.titleKey)}
                  {preset.id === 'standard' && (
                    <span className='rounded-full bg-[color-mix(in_oklab,var(--tone)_16%,transparent)] px-2 py-0.5 text-xs font-medium'>
                      {t('Recommended')}
                    </span>
                  )}
                </span>
                <span className='text-muted-foreground mt-1 block text-xs leading-relaxed'>
                  {t(preset.descriptionKey)}
                </span>
                <span className='mt-2 block text-xs font-medium tabular-nums'>
                  <AnimatedNumber
                    value={checks.length}
                    format={(value) => t('{{value}} checks', { value })}
                  />
                </span>
              </span>
              <RadioGroupItem value={preset.id} className='mt-0.5' />
            </Label>
            {isActive && (
              <motion.span
                aria-hidden='true'
                layoutId={reduced ? undefined : 'quality-preset'}
                transition={MOTION_TRANSITION.spring}
                className='pointer-events-none absolute inset-0 rounded-xl border-2 border-(--tone) shadow-[0_0_24px_-6px_var(--tone)]'
              />
            )}
          </motion.div>
        )
      })}
    </RadioGroup>
  )
}
